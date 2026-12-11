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
	"github.com/zbchen0129-crypto/lab-ordering-agent/internal/service"
	"github.com/zbchen0129-crypto/lab-ordering-agent/internal/store"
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
	startup, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	db, err := store.Open(startup, os.Getenv("DATABASE_URL"))
	if err != nil {
		return err
	}
	defer db.Close()

	listener, err := net.Listen("tcp", ":50051")
	if err != nil {
		return err
	}
	defer listener.Close()
	grpcServer := grpc.NewServer()
	defer grpcServer.Stop()
	labv1.RegisterLabOrderingServer(grpcServer, &service.Server{DB: db})

	conn, err := grpc.NewClient(
		"127.0.0.1:50051", grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	if err != nil {
		return err
	}
	defer conn.Close()
	gateway := runtime.NewServeMux()
	if err := labv1.RegisterLabOrderingHandler(ctx, gateway, conn); err != nil {
		return err
	}
	httpServer := &http.Server{
		Addr: ":3000", Handler: gateway, ReadHeaderTimeout: 5 * time.Second,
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
