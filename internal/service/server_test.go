package service

import (
	"context"
	"errors"
	"testing"

	labv1 "github.com/zbchen0129-crypto/lab-ordering-agent/api/lab/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type pingResult struct{ err error }

func (p pingResult) Ping(context.Context) error { return p.err }

func TestHealthReportsDatabaseReadiness(t *testing.T) {
	for _, tc := range []struct {
		db   Database
		code codes.Code
	}{
		{pingResult{}, codes.OK},
		{pingResult{errors.New("database down")}, codes.Unavailable},
	} {
		s := &Server{DB: tc.db}
		result, err := s.Health(context.Background(), &labv1.HealthRequest{})
		if status.Code(err) != tc.code || (err == nil && result.GetStatus() != "ok") {
			t.Fatalf("health result = %v, err = %v, expected code = %v", result, err, tc.code)
		}
	}
}
