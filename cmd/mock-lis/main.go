package main

import (
	"context"
	_ "embed"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed schema.sql
var schema string

func main() {
	healthcheck := flag.Bool("healthcheck", false, "check the local Mock LIS HTTP endpoint")
	flag.Parse()
	if err := run(*healthcheck); err != nil {
		slog.Error("mock lis failed", "error", err)
		os.Exit(1)
	}
}

func run(healthcheck bool) error {
	addr := os.Getenv("MOCK_LIS_HTTP_ADDR")
	if addr == "" {
		addr = ":3000"
	}
	if healthcheck {
		client := &http.Client{Timeout: 2 * time.Second}
		response, err := client.Get("http://127.0.0.1" + addr + "/healthz")
		if err != nil {
			return err
		}
		defer response.Body.Close()
		if response.StatusCode != http.StatusOK {
			return fmt.Errorf("health endpoint returned %d", response.StatusCode)
		}
		return nil
	}

	dsn := os.Getenv("MOCK_LIS_DATABASE_URL")
	if dsn == "" {
		return errors.New("MOCK_LIS_DATABASE_URL is required")
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	startup, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	pool, err := pgxpool.New(startup, dsn)
	if err != nil {
		return errors.New("could not configure mock LIS database connection")
	}
	defer pool.Close()
	if _, err := pool.Exec(startup, schema); err != nil {
		return errors.New("could not initialize mock LIS database schema")
	}
	server := &http.Server{
		Addr:              addr,
		Handler:           newHandler(pool),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      10 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	shutdown := make(chan error, 1)
	go func() {
		<-ctx.Done()
		deadline, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		shutdown <- server.Shutdown(deadline)
	}()
	slog.Info("mock lis listening", "address", addr)
	if err := server.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return <-shutdown
}
