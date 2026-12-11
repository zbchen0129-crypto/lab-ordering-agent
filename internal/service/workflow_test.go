package service

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	labv1 "github.com/zbchen0129-crypto/lab-ordering-agent/api/lab/v1"
	"github.com/zbchen0129-crypto/lab-ordering-agent/internal/extract"
	"github.com/zbchen0129-crypto/lab-ordering-agent/internal/fixtures"
	"github.com/zbchen0129-crypto/lab-ordering-agent/internal/store"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const id = "123e4567-e89b-12d3-a456-426614174000"
const sampleExtraction = `{"patient_id":"synthetic-test","draw_date":"2025-04-01","age_years":29,"sex":"male","fasting":"yes","items":["CBC"],"issues":[]}`

type scenario struct {
	panel          store.Status
	statusErr      error
	events         []store.Event
	reviewErr      error
	extraction     extract.Panel
	delivered      string
	reviewerAction string
}

func (s *scenario) Receive(context.Context, string) (string, error) {
	return id, nil
}
func (s *scenario) Complete(_ context.Context, _ string, result extract.Result, _ error) error {
	s.extraction = result.Panel
	return nil
}
func (s *scenario) Status(context.Context, string) (store.Status, error) {
	return s.panel, s.statusErr
}
func (s *scenario) Deliver(_ context.Context, _ store.LIS, orderID string) (bool, error) {
	s.delivered = orderID
	s.panel.State = "ordered"
	return true, nil
}
func (s *scenario) Audit(context.Context, string) ([]store.Event, error) {
	return s.events, nil
}
func (s *scenario) Pending(context.Context) ([]store.Review, error) {
	return []store.Review{{Status: s.panel, Input: "<synthetic>"}}, nil
}
func (s *scenario) Review(_ context.Context, _ string, action, _, _ string, revised *extract.Panel) error {
	s.reviewerAction = action
	if revised != nil {
		s.extraction = *revised
	}
	return s.reviewErr
}

func TestSubmitUsesSameOrderIDForDeliveryAndAudit(t *testing.T) {
	workflow := &scenario{panel: store.Status{
		PanelID: id, State: "pending_lis", OrderID: id,
		Decision: []byte(`{"outcome":"pass"}`), Extraction: []byte(sampleExtraction),
	}}
	s := &Server{Workflow: workflow, Extractor: fixtures.Extractor{}}
	response, err := s.SubmitPanel(context.Background(), &labv1.SubmitPanelRequest{
		Text: "Patient: synthetic-test\nDraw date: 2025-04-01\nTests: CBC",
	})
	if err != nil || response.GetState() != "ordered" || response.GetOrderId() != workflow.delivered ||
		response.GetExtractor() != "synthetic-fixture" || workflow.extraction.PatientID != "synthetic-test" {
		t.Fatalf("response = %v, scenario = %+v, err = %v", response, workflow, err)
	}
	workflow.events = []store.Event{{Kind: "lis_order_written", Actor: "system:lis", At: time.Now(),
		Details: []byte(`{"order_id":"fixture"}`)}}
	audit, err := s.GetOrderAudit(context.Background(), &labv1.GetOrderAuditRequest{OrderId: id})
	if err != nil || len(audit.GetEvents()) != 1 || audit.GetEvents()[0].GetOccurredAt() == "" {
		t.Fatalf("audit = %v, err = %v", audit, err)
	}
}

func TestValidationAndMissingState(t *testing.T) {
	s := &Server{}
	_, err := s.SubmitPanel(context.Background(), &labv1.SubmitPanelRequest{})
	if status.Code(err) != codes.InvalidArgument {
		t.Fatal(err)
	}
	_, err = s.SubmitPanel(context.Background(), &labv1.SubmitPanelRequest{Text: "CBC"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatal(err)
	}
	_, err = s.GetPanel(context.Background(), &labv1.GetPanelRequest{PanelId: "invalid"})
	if status.Code(err) != codes.InvalidArgument {
		t.Fatal(err)
	}
	_, err = s.GetOrderAudit(context.Background(), &labv1.GetOrderAuditRequest{OrderId: "invalid"})
	if status.Code(err) != codes.InvalidArgument {
		t.Fatal(err)
	}
	stub := &scenario{statusErr: pgx.ErrNoRows}
	s.Workflow = stub
	_, err = s.GetPanel(context.Background(), &labv1.GetPanelRequest{PanelId: id})
	if status.Code(err) != codes.NotFound {
		t.Fatal(err)
	}
	_, err = s.GetOrderAudit(context.Background(), &labv1.GetOrderAuditRequest{OrderId: id})
	if status.Code(err) != codes.NotFound {
		t.Fatal(err)
	}
	stub.statusErr = errors.New("database unavailable")
	_, err = s.GetPanel(context.Background(), &labv1.GetPanelRequest{PanelId: id})
	if status.Code(err) != codes.Internal {
		t.Fatal(err)
	}
	stub.statusErr, stub.panel = nil, store.Status{State: "received", PanelID: id}
	panel, err := s.GetPanel(context.Background(), &labv1.GetPanelRequest{PanelId: id})
	if err != nil || panel.GetState() != "received" {
		t.Fatalf("panel = %v, err = %v", panel, err)
	}
	if _, err := response(store.Status{Extraction: []byte("[")}, 0, ""); status.Code(err) != codes.Internal {
		t.Fatal(err)
	}
}

func TestReviewFormBranches(t *testing.T) {
	stub := &scenario{panel: store.Status{PanelID: id, Extraction: []byte(sampleExtraction)}}
	s := &Server{Workflow: stub}
	mux := http.NewServeMux()
	s.AttachReviews(mux)
	page := httptest.NewRecorder()
	mux.ServeHTTP(page, httptest.NewRequest(http.MethodGet, "/review", nil))
	if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), "&lt;synthetic&gt;") {
		t.Fatal(page.Code, page.Body.String())
	}
	for _, tc := range []struct {
		name, origin, action, extraction string
		err                              error
		want                             int
	}{
		{"modify", "", "modify", sampleExtraction, nil, http.StatusSeeOther},
		{"invalid json", "", "modify", "{}", nil, http.StatusBadRequest},
		{"already closed", "", "reject", "", store.ErrReviewClosed, http.StatusConflict},
		{"not found", "", "approve", "", pgx.ErrNoRows, http.StatusNotFound},
		{"invalid form", "", "approve", "", store.ErrInvalidReview, http.StatusBadRequest},
		{"backend error", "", "approve", "", errors.New("failed"), http.StatusInternalServerError},
		{"foreign origin", "http://elsewhere.invalid", "approve", "", nil, http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stub.reviewErr = tc.err
			form := url.Values{"action": {tc.action}, "extraction": {tc.extraction},
				"reviewer": {"fixture"}, "note": {"confirm synthetic request"}}
			req := httptest.NewRequest(http.MethodPost, "/review/"+id, strings.NewReader(form.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.Header.Set("Origin", tc.origin)
			response := httptest.NewRecorder()
			mux.ServeHTTP(response, req)
			if response.Code != tc.want {
				t.Fatalf("got %d want %d: %s", response.Code, tc.want, response.Body)
			}
			if tc.action == "modify" && tc.want == http.StatusSeeOther &&
				(stub.reviewerAction != "modify" || stub.extraction.PatientID != "synthetic-test") {
				t.Fatal("revised fields were not propagated")
			}
		})
	}
}
