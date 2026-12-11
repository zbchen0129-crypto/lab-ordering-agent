package service

import (
	"context"
	"github.com/zbchen0129-crypto/lab-ordering-agent/internal/extract"
	"github.com/zbchen0129-crypto/lab-ordering-agent/internal/store"
	"time"

	labv1 "github.com/zbchen0129-crypto/lab-ordering-agent/api/lab/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type Database interface {
	Ping(context.Context) error
}

type Workflow interface {
	Receive(context.Context, string) (string, error)
	Complete(context.Context, string, extract.Result, error) error
	Status(context.Context, string) (store.Status, error)
	Deliver(context.Context, store.LIS, string) (bool, error)
	Audit(context.Context, string) ([]store.Event, error)
	Pending(context.Context) ([]store.Review, error)
	Review(context.Context, string, string, string, string, *extract.Panel) error
}

type Server struct {
	labv1.UnimplementedLabOrderingServer
	DB             Database
	Workflow       Workflow
	Extractor      extract.Extractor
	ExtractorLabel string
	LIS            store.LIS
}

func (s *Server) Health(ctx context.Context, _ *labv1.HealthRequest) (*labv1.HealthResponse, error) {
	check, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if err := s.DB.Ping(check); err != nil {
		return nil, status.Error(codes.Unavailable, "database unavailable")
	}
	return &labv1.HealthResponse{Status: "ok", Extractor: s.ExtractorLabel}, nil
}
