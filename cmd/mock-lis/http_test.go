package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/pashagolub/pgxmock/v4"
)

func TestLISWriteReplayAndQuery(t *testing.T) {
	pool, err := pgxmock.NewPool()
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	handler := newHandler(pool)
	received := time.Date(2025, 4, 3, 12, 0, 0, 0, time.UTC)
	body := `{"patient_id":"fixture-7","items":["CBC"]}`
	path := "/v1/orders/order-7"
	items := []string{"CBC"}
	lookup := func(values ...any) {
		pool.ExpectQuery("SELECT patient_id").WithArgs("order-7").
			WillReturnRows(pgxmock.NewRows([]string{"patient_id", "items", "received_at"}).AddRow(values...))
	}
	noNewRow := func() {
		pool.ExpectQuery("INSERT INTO").WithArgs("order-7", "fixture-7", items).
			WillReturnError(pgx.ErrNoRows)
	}

	pool.ExpectQuery("INSERT INTO").WithArgs("order-7", "fixture-7", items).
		WillReturnRows(pgxmock.NewRows([]string{"received_at"}).AddRow(received))
	created := httptest.NewRecorder()
	handler.ServeHTTP(created, httptest.NewRequest(http.MethodPut, path, strings.NewReader(body)))
	if created.Code != http.StatusCreated {
		t.Fatal(created.Code, created.Body.String())
	}
	for _, tc := range []struct {
		name, method string
		setup        func()
		status       int
	}{
		{"replay", http.MethodPut, func() {
			noNewRow()
			lookup("fixture-7", items, received)
		}, http.StatusOK},
		{"conflict", http.MethodPut, func() {
			noNewRow()
			lookup("fixture-8", items, received)
		}, http.StatusConflict},
		{"read", http.MethodGet, func() { lookup("fixture-7", items, received) }, http.StatusOK},
		{"missing", http.MethodGet, func() {
			pool.ExpectQuery("SELECT patient_id").WithArgs("order-7").WillReturnError(pgx.ErrNoRows)
		}, http.StatusNotFound},
		{"database failure", http.MethodPut, func() {
			pool.ExpectQuery("INSERT INTO").WithArgs("order-7", "fixture-7", items).
				WillReturnError(errors.New("synthetic database error"))
		}, http.StatusServiceUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.setup()
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, httptest.NewRequest(tc.method, path, strings.NewReader(body)))
			if response.Code != tc.status {
				t.Fatalf("status = %d, want %d", response.Code, tc.status)
			}
			if response.Code == http.StatusOK && response.Body.String() != created.Body.String() {
				t.Fatal("receipt changed after creation")
			}
		})
	}
	if err := pool.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestRunRejectsMissingDatabaseSettings(t *testing.T) {
	t.Setenv("MOCK_LIS_DATABASE_URL", "")
	if err := run(false); err == nil {
		t.Fatal("expected an error for missing database configuration")
	}
}

type readinessDB struct {
	database
	err error
}

func (db readinessDB) Ping(context.Context) error { return db.err }

func TestReadinessReportsDatabaseStatus(t *testing.T) {
	for _, tc := range []struct {
		err    error
		status int
	}{
		{nil, http.StatusOK},
		{errors.New("database not ready"), http.StatusServiceUnavailable},
	} {
		response := httptest.NewRecorder()
		newHandler(readinessDB{err: tc.err}).ServeHTTP(
			response, httptest.NewRequest(http.MethodGet, "/healthz", nil),
		)
		if response.Code != tc.status {
			t.Fatalf("health status = %d, want %d", response.Code, tc.status)
		}
	}
}

func TestReadFailuresReturnHTTPStatus(t *testing.T) {
	pool, err := pgxmock.NewPool()
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	handler := newHandler(pool)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/v1/orders/bad%20id", nil))
	if response.Code != http.StatusBadRequest {
		t.Fatal(response.Code)
	}
	pool.ExpectQuery("SELECT patient_id").WithArgs("fixture").WillReturnError(errors.New("synthetic failure"))
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/v1/orders/fixture", nil))
	if response.Code != http.StatusServiceUnavailable {
		t.Fatal(response.Code)
	}
	if err := pool.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestRunRejectsMalformedDatabaseSettings(t *testing.T) {
	t.Setenv("MOCK_LIS_DATABASE_URL", "postgres://%invalid")
	if err := run(false); err == nil {
		t.Fatal("expected database configuration to fail")
	}
}
