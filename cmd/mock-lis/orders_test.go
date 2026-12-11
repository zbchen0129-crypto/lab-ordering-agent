package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestParseOrder(t *testing.T) {
	cases := []struct {
		name string
		id   string
		body string
		ok   bool
	}{
		{"valid", "order-1", `{"patient_id":"fixture-17","items":["718-7","2345-7"]}`, true},
		{"invalid order id", "invalid id", `{"patient_id":"fixture-17","items":["718-7"]}`, false},
		{"empty items", "order-1", `{"patient_id":"fixture-17","items":[]}`, false},
		{"blank code", "order-1", `{"patient_id":"fixture-17","items":[" "]}`, false},
		{"unknown field", "order-1", `{"patient_id":"fixture-17","items":["718-7"],"extra":1}`, false},
		{"trailing JSON", "order-1", `{"patient_id":"fixture-17","items":["718-7"]} {}`, false},
		{"oversized", "order-1", `{"patient_id":"fixture-17","items":["` + strings.Repeat("X", 8192) + `"]}`, false},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPut, "/v1/orders/test", strings.NewReader(tt.body))
			req.SetPathValue("id", tt.id)
			response := httptest.NewRecorder()
			result, ok := parseOrder(response, req)
			if ok != tt.ok {
				t.Fatalf("parse ok = %t, want %t; response %s", ok, tt.ok, response.Body)
			}
			if !ok && response.Code != http.StatusBadRequest {
				t.Fatalf("invalid order returned %d", response.Code)
			}
			if ok && (result.ID != tt.id || len(result.Items) != 2 || result.PatientID != "fixture-17") {
				t.Fatalf("unexpected parsed order: %+v", result)
			}
		})
	}
}
