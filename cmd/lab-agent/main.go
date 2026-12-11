package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/grpc-ecosystem/grpc-gateway/v2/runtime"
	labv1 "github.com/zbchen0129-crypto/lab-ordering-agent/api/lab/v1"
	"github.com/zbchen0129-crypto/lab-ordering-agent/internal/extract"
	"github.com/zbchen0129-crypto/lab-ordering-agent/internal/fixtures"
	"github.com/zbchen0129-crypto/lab-ordering-agent/internal/rules"
	"github.com/zbchen0129-crypto/lab-ordering-agent/internal/service"
	"github.com/zbchen0129-crypto/lab-ordering-agent/internal/store"
	"go.opentelemetry.io/contrib/instrumentation/google.golang.org/grpc/otelgrpc"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/exporters/stdout/stdouttrace"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
)

func main() {
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stderr, nil)))
	health := flag.Bool("healthcheck", false, "check the REST readiness endpoint")
	grpcHealth := flag.String("grpc-healthcheck", "", "check the gRPC readiness endpoint at an address")
	flag.Parse()
	var err error
	switch {
	case *health:
		client := &http.Client{Timeout: 2 * time.Second}
		var result *http.Response
		result, err = client.Get("http://127.0.0.1:3000/v1/health")
		if err == nil {
			result.Body.Close()
			if result.StatusCode != http.StatusOK {
				err = fmt.Errorf("REST health returned %d", result.StatusCode)
			}
		}
	case *grpcHealth != "":
		err = checkGRPC(*grpcHealth)
	default:
		err = run()
	}
	if err != nil {
		slog.Error("lab agent failed", "error", err)
		os.Exit(1)
	}
}

func checkGRPC(address string) error {
	conn, err := grpc.NewClient(address, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return err
	}
	defer conn.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	health, err := labv1.NewLabOrderingClient(conn).Health(ctx, &labv1.HealthRequest{})
	if err == nil {
		fmt.Println(health.GetStatus())
	}
	return err
}

func run() error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	tracing, err := initTracing()
	if err != nil {
		return err
	}
	defer func() {
		shutdown, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = tracing.Shutdown(shutdown)
	}()
	startup, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	db, err := store.Open(startup, os.Getenv("DATABASE_URL"))
	if err != nil {
		return err
	}
	defer db.Close()

	engine, err := loadRules()
	if err != nil {
		return err
	}
	extractor, label, err := loadExtractor()
	if err != nil {
		return err
	}
	svc := &service.Server{
		DB: db, Workflow: store.Workflow{Pool: db, Rules: engine},
		Extractor: extractor, ExtractorLabel: label, LIS: store.LIS{
			BaseURL: os.Getenv("MOCK_LIS_URL"), Client: &http.Client{Timeout: 2 * time.Second},
		},
	}
	go deliver(ctx, svc)

	listener, err := net.Listen("tcp", ":50051")
	if err != nil {
		return err
	}
	defer listener.Close()
	grpcServer := grpc.NewServer(grpc.StatsHandler(otelgrpc.NewServerHandler()))
	defer grpcServer.Stop()
	labv1.RegisterLabOrderingServer(grpcServer, svc)

	conn, err := grpc.NewClient(
		"127.0.0.1:50051", grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithStatsHandler(otelgrpc.NewClientHandler()),
	)
	if err != nil {
		return err
	}
	defer conn.Close()
	gateway := runtime.NewServeMux()
	if err := labv1.RegisterLabOrderingHandler(ctx, gateway, conn); err != nil {
		return err
	}
	mux := http.NewServeMux()
	svc.AttachReviews(mux)
	mux.Handle("/", gateway)
	httpServer := &http.Server{
		Addr: ":3000", Handler: otelhttp.NewHandler(mux, "lab.http"), ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout: 15 * time.Second, WriteTimeout: 45 * time.Second, IdleTimeout: time.Minute,
	}

	failures := make(chan error, 2)
	go func() { failures <- grpcServer.Serve(listener) }()
	go func() { failures <- httpServer.ListenAndServe() }()
	slog.Info("lab agent listening", "http_port", 3000, "grpc_port", 50051)
	select {
	case err := <-failures:
		if !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		return nil
	case <-ctx.Done():
		deadline, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return httpServer.Shutdown(deadline)
	}
}

func loadRules() (*rules.Engine, error) {
	path := os.Getenv("LAB_RULES_FILE")
	if path == "" {
		return rules.Demo()
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return rules.Load(data)
}

func loadExtractor() (extract.Extractor, string, error) {
	switch os.Getenv("LAB_EXTRACTOR") {
	case "fixture":
		return fixtures.Extractor{}, "synthetic-fixture", nil
	case "", "openai":
		model, err := extract.FromEnvironment(nil)
		if errors.Is(err, extract.ErrUnavailable) {
			slog.Info("panel extraction requires configuration")
			return nil, "unconfigured", nil
		}
		if err != nil {
			return nil, "", err
		}
		return model, "openai", nil
	default:
		return nil, "", errors.New("LAB_EXTRACTOR must be openai or fixture")
	}
}

func initTracing() (*sdktrace.TracerProvider, error) {
	options := []sdktrace.TracerProviderOption{sdktrace.WithSampler(sdktrace.NeverSample())}
	if os.Getenv("LAB_TRACE_STDOUT") == "true" {
		exporter, err := stdouttrace.New(stdouttrace.WithWriter(os.Stderr))
		if err != nil {
			return nil, err
		}
		options = []sdktrace.TracerProviderOption{sdktrace.WithBatcher(exporter)}
	}
	provider := sdktrace.NewTracerProvider(options...)
	otel.SetTracerProvider(provider)
	otel.SetTextMapPropagator(propagation.TraceContext{})
	return provider, nil
}

func deliver(ctx context.Context, svc *service.Server) {
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			for ctx.Err() == nil {
				attempt, cancel := context.WithTimeout(ctx, 4*time.Second)
				processed, err := svc.Workflow.Deliver(attempt, svc.LIS, "")
				cancel()
				if err != nil {
					slog.WarnContext(ctx, "LIS delivery worker deferred batch")
				}
				if err != nil || !processed {
					break
				}
			}
		}
	}
}
