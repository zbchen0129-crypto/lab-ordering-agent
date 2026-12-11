package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
)

var identifier = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._:-]{0,127}$`)

type orderInput struct {
	PatientID string   `json:"patient_id"`
	Items     []string `json:"items"`
}

type order struct {
	orderInput
	ID         string    `json:"id"`
	ReceivedAt time.Time `json:"received_at"`
}

type database interface {
	Ping(context.Context) error
	QueryRow(context.Context, string, ...any) pgx.Row
}

type lis struct {
	pool database
}

func newHandler(pool database) http.Handler {
	mux := http.NewServeMux()
	service := lis{pool}
	mux.HandleFunc("GET /healthz", service.health)
	mux.HandleFunc("PUT /v1/orders/{id}", service.put)
	mux.HandleFunc("GET /v1/orders/{id}", service.get)
	return mux
}

func (s lis) health(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	if err := s.pool.Ping(ctx); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "unavailable"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func parseOrder(w http.ResponseWriter, r *http.Request) (order, bool) {
	id := r.PathValue("id")
	if !identifier.MatchString(id) {
		http.Error(w, "invalid order id", http.StatusBadRequest)
		return order{}, false
	}
	var input orderInput
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&input); err != nil {
		http.Error(w, "invalid order JSON", http.StatusBadRequest)
		return order{}, false
	}
	if err := decoder.Decode(new(any)); !errors.Is(err, io.EOF) {
		http.Error(w, "expected a single order JSON document", http.StatusBadRequest)
		return order{}, false
	}
	if !identifier.MatchString(input.PatientID) || len(input.Items) == 0 || len(input.Items) > 50 {
		http.Error(w, "invalid patient id or item count", http.StatusBadRequest)
		return order{}, false
	}
	for _, item := range input.Items {
		if !identifier.MatchString(item) {
			http.Error(w, "invalid item code", http.StatusBadRequest)
			return order{}, false
		}
	}
	return order{ID: id, orderInput: input}, true
}

func (s lis) put(w http.ResponseWriter, r *http.Request) {
	requested, ok := parseOrder(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
	defer cancel()
	err := s.pool.QueryRow(ctx, `
		INSERT INTO mock_lis.orders (id, patient_id, items)
		VALUES ($1, $2, $3) ON CONFLICT (id) DO NOTHING
		RETURNING received_at
	`, requested.ID, requested.PatientID, requested.Items).Scan(&requested.ReceivedAt)
	if err == nil {
		requested.ReceivedAt = requested.ReceivedAt.UTC()
		writeJSON(w, http.StatusCreated, requested)
		return
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		databaseFailure(w, "create")
		return
	}
	existing, err := s.lookup(ctx, requested.ID)
	if err != nil {
		databaseFailure(w, "read replay")
		return
	}
	if existing.PatientID != requested.PatientID || !slices.Equal(existing.Items, requested.Items) {
		http.Error(w, "order id already contains different items or patient", http.StatusConflict)
		return
	}
	writeJSON(w, http.StatusOK, existing)
}

func (s lis) get(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !identifier.MatchString(id) {
		http.Error(w, "invalid order id", http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
	defer cancel()
	existing, err := s.lookup(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		databaseFailure(w, "lookup")
		return
	}
	writeJSON(w, http.StatusOK, existing)
}

func (s lis) lookup(ctx context.Context, id string) (order, error) {
	result := order{ID: id}
	err := s.pool.QueryRow(ctx, `
		SELECT patient_id, items, received_at FROM mock_lis.orders WHERE id = $1
	`, id).Scan(&result.PatientID, &result.Items, &result.ReceivedAt)
	result.ReceivedAt = result.ReceivedAt.UTC()
	return result, err
}

func databaseFailure(w http.ResponseWriter, operation string) {
	slog.Error("mock lis database operation failed", "operation", operation)
	http.Error(w, "database unavailable", http.StatusServiceUnavailable)
}

func writeJSON(w http.ResponseWriter, status int, data any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(data); err != nil {
		slog.Warn("mock lis could not send response", "status", status)
	}
}
