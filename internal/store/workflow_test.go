package store

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/pashagolub/pgxmock/v4"
	"github.com/zbchen0129-crypto/lab-ordering-agent/internal/extract"
	"github.com/zbchen0129-crypto/lab-ordering-agent/internal/rules"
)

const panelID, orderID = "fixture-panel", "fixture-order"

func newWorkflow(t *testing.T) (Workflow, pgxmock.PgxPoolIface) {
	t.Helper()
	db, err := pgxmock.NewPool()
	if err != nil {
		t.Fatal(err)
	}
	engine, err := rules.Demo()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.ExpectationsWereMet(); err != nil {
			t.Error(err)
		}
		db.Close()
	})
	return Workflow{Pool: db, Rules: engine}, db
}

func expectEvent(db pgxmock.PgxPoolIface, actor, kind string) {
	db.ExpectExec("INSERT INTO audit_events").WithArgs(panelID, actor, kind, pgxmock.AnyArg()).
		WillReturnResult(pgxmock.NewResult("INSERT", 1))
}

func expectHistory(db pgxmock.PgxPoolIface, panel extract.Panel, items []string) {
	db.ExpectExec("SELECT pg_advisory_xact_lock").WithArgs(panel.PatientID + "|" + panel.DrawDate).
		WillReturnResult(pgxmock.NewResult("SELECT", 1))
	db.ExpectQuery("SELECT ARRAY").WithArgs(panel.PatientID, pgxmock.AnyArg()).
		WillReturnRows(pgxmock.NewRows([]string{"items"}).AddRow(items))
}

func expectOrder(db pgxmock.PgxPoolIface, actor string) {
	db.ExpectQuery("INSERT INTO orders").WithArgs(panelID, pgxmock.AnyArg(), pgxmock.AnyArg(), pgxmock.AnyArg()).
		WillReturnRows(pgxmock.NewRows([]string{"id"}).AddRow(orderID))
	expectEvent(db, actor, "lis_order_queued")
}

func expectPanel(db pgxmock.PgxPoolIface, state string) {
	db.ExpectExec("UPDATE panels SET state=").WithArgs(panelID, state, pgxmock.AnyArg(),
		pgxmock.AnyArg(), pgxmock.AnyArg(), pgxmock.AnyArg()).
		WillReturnResult(pgxmock.NewResult("UPDATE", 1))
}

func validPanel() extract.Panel {
	return extract.Panel{PatientID: "synthetic-7", DrawDate: "2025-01-15",
		Items: []string{"CBC"}, AgeYears: 42, Sex: "female", Fasting: "yes", Issues: []string{}}
}

func TestReceivePersistsInputAndAuditTogether(t *testing.T) {
	w, db := newWorkflow(t)
	db.ExpectBegin()
	db.ExpectQuery("INSERT INTO panels").WithArgs("Synthetic panel").
		WillReturnRows(pgxmock.NewRows([]string{"id"}).AddRow(panelID))
	expectEvent(db, "api", "panel_received")
	db.ExpectCommit()
	db.ExpectRollback().WillReturnError(pgx.ErrTxClosed)
	if id, err := w.Receive(context.Background(), "Synthetic panel"); err != nil || id != panelID {
		t.Fatalf("received id = %q, err = %v", id, err)
	}
}

func TestCompletionOutcomes(t *testing.T) {
	for _, tc := range []struct {
		name, state string
		extractErr  error
		previous    []string
	}{
		{"valid", "pending_lis", nil, nil},
		{"duplicate", "rejected", nil, []string{"CBC"}},
		{"unverified extraction", "review", errors.New("synthetic provider error"), nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, db := newWorkflow(t)
			db.ExpectBegin()
			db.ExpectQuery("SELECT state FROM panels").WithArgs(panelID).
				WillReturnRows(pgxmock.NewRows([]string{"state"}).AddRow("received"))
			expectEvent(db, "extractor", "panel_extracted")
			panel := validPanel()
			if tc.extractErr == nil {
				expectHistory(db, panel, tc.previous)
			}
			expectEvent(db, "system", "rules_evaluated")
			if tc.state == "pending_lis" {
				expectOrder(db, "system:auto")
			}
			if tc.state == "review" {
				db.ExpectExec("INSERT INTO reviews").WithArgs(panelID).
					WillReturnResult(pgxmock.NewResult("INSERT", 1))
				expectEvent(db, "system", "review_queued")
			}
			expectPanel(db, tc.state)
			db.ExpectCommit()
			db.ExpectRollback().WillReturnError(pgx.ErrTxClosed)
			if err := w.Complete(context.Background(), panelID, extract.Result{Panel: panel}, tc.extractErr); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestReviewActionsPersistActorAndRevision(t *testing.T) {
	for _, tc := range []struct{ action, state string }{
		{"approve", "approved"}, {"modify", "modified"}, {"reject", "rejected"},
	} {
		t.Run(tc.action, func(t *testing.T) {
			w, db := newWorkflow(t)
			panel := validPanel()
			original, err := json.Marshal(panel)
			if err != nil {
				t.Fatal(err)
			}
			var edited *extract.Panel
			if tc.action == "modify" {
				modified := panel
				modified.Items = []string{"BMP"}
				edited = &modified
			}
			db.ExpectBegin()
			db.ExpectQuery("SELECT r.state").WithArgs(panelID).
				WillReturnRows(pgxmock.NewRows([]string{"state", "extraction"}).AddRow("pending", original))
			if tc.action == "reject" {
				db.ExpectExec("UPDATE panels SET state='rejected'").WithArgs(panelID).
					WillReturnResult(pgxmock.NewResult("UPDATE", 1))
			} else {
				expectHistory(db, panel, nil)
				expectEvent(db, "test-reviewer", "review_rules_evaluated")
				expectOrder(db, "test-reviewer")
				expectPanel(db, "pending_lis")
			}
			db.ExpectExec("UPDATE reviews").WithArgs(panelID, tc.state,
				"test-reviewer", "synthetic confirmation", pgxmock.AnyArg()).
				WillReturnResult(pgxmock.NewResult("UPDATE", 1))
			expectEvent(db, "test-reviewer", "review_completed")
			db.ExpectCommit()
			db.ExpectRollback().WillReturnError(pgx.ErrTxClosed)
			if err := w.Review(context.Background(), panelID, tc.action, "test-reviewer",
				"synthetic confirmation", edited); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestReviewRechecksBlockingDuplicate(t *testing.T) {
	w, db := newWorkflow(t)
	panel := validPanel()
	db.ExpectBegin()
	db.ExpectQuery("SELECT r.state").WithArgs(panelID).
		WillReturnRows(pgxmock.NewRows([]string{"state", "extraction"}).AddRow("pending", []byte("{}")))
	expectHistory(db, panel, []string{"CBC"})
	db.ExpectRollback()
	db.ExpectRollback().WillReturnError(pgx.ErrTxClosed)
	err := w.Review(context.Background(), panelID, "modify", "reviewer", "still duplicated", &panel)
	if !errors.Is(err, ErrNeedsChanges) {
		t.Fatalf("approval should have been blocked: %v", err)
	}
}

func TestQueueAndAuditViews(t *testing.T) {
	w, db := newWorkflow(t)
	payload := []byte(`{"synthetic":true}`)
	db.ExpectQuery("SELECT p.id,p.state").WithArgs(panelID).
		WillReturnRows(pgxmock.NewRows([]string{"id", "state", "order", "decision", "extraction"}).
			AddRow(panelID, "ordered", orderID, payload, payload))
	db.ExpectQuery("SELECT p.id,p.input_text").
		WillReturnRows(pgxmock.NewRows([]string{"id", "input", "decision", "extraction"}).
			AddRow(panelID, "Synthetic panel", payload, payload))
	db.ExpectQuery("SELECT a.kind").WithArgs(orderID).
		WillReturnRows(pgxmock.NewRows([]string{"kind", "actor", "at", "details"}).
			AddRow("lis_order_written", "system:lis", time.Now(), payload))
	if status, err := w.Status(context.Background(), panelID); err != nil || status.OrderID != orderID {
		t.Fatalf("status = %+v, error = %v", status, err)
	}
	if items, err := w.Pending(context.Background()); err != nil || len(items) != 1 || items[0].PanelID != panelID {
		t.Fatalf("pending = %+v, error = %v", items, err)
	}
	if events, err := w.Audit(context.Background(), orderID); err != nil || len(events) != 1 || events[0].Kind != "lis_order_written" {
		t.Fatalf("events = %+v, error = %v", events, err)
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestDeliveryPersistsReceiptOrSchedulesRetry(t *testing.T) {
	for _, code := range []int{http.StatusCreated, http.StatusServiceUnavailable} {
		t.Run(http.StatusText(code), func(t *testing.T) {
			w, db := newWorkflow(t)
			client := &http.Client{Transport: roundTrip(func(req *http.Request) (*http.Response, error) {
				if req.Method != http.MethodPut || req.URL.Path != "/v1/orders/"+orderID {
					t.Fatalf("unexpected request %s %s", req.Method, req.URL.Path)
				}
				body := `{"id":"fixture-order","patient_id":"synthetic-7","items":["CBC"],"received_at":"2025-01-01T00:00:00Z"}`
				return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(body))}, nil
			})}
			db.ExpectBegin()
			db.ExpectQuery("SELECT id,panel_id").WithArgs(orderID).
				WillReturnRows(pgxmock.NewRows([]string{"id", "panel", "patient", "items", "attempts"}).
					AddRow(orderID, panelID, "synthetic-7", []string{"CBC"}, 2))
			if code == http.StatusCreated {
				db.ExpectExec("UPDATE orders SET state='ordered'").
					WithArgs(orderID, pgxmock.AnyArg()).WillReturnResult(pgxmock.NewResult("UPDATE", 1))
				db.ExpectExec("UPDATE panels SET state='ordered'").
					WithArgs(panelID).WillReturnResult(pgxmock.NewResult("UPDATE", 1))
				expectEvent(db, "system:lis", "lis_order_written")
			} else {
				db.ExpectExec("UPDATE orders SET delivery_attempts").
					WithArgs(orderID, float64(4)).WillReturnResult(pgxmock.NewResult("UPDATE", 1))
				expectEvent(db, "system:lis", "lis_delivery_failed")
			}
			db.ExpectCommit()
			db.ExpectRollback().WillReturnError(pgx.ErrTxClosed)
			if attempted, err := w.Deliver(context.Background(), LIS{BaseURL: "http://fixture", Client: client}, orderID); err != nil || !attempted {
				t.Fatalf("delivery attempted = %t, error = %v", attempted, err)
			}
		})
	}
}

func TestIdleDeliveryAndInvalidDatabaseConfiguration(t *testing.T) {
	w, db := newWorkflow(t)
	db.ExpectBegin()
	db.ExpectQuery("SELECT id,panel_id").WithArgs("").WillReturnError(pgx.ErrNoRows)
	db.ExpectCommit()
	db.ExpectRollback().WillReturnError(pgx.ErrTxClosed)
	if attempted, err := w.Deliver(context.Background(), LIS{}, ""); err != nil || attempted {
		t.Fatalf("idle delivery attempted = %t, err = %v", attempted, err)
	}
	for _, dsn := range []string{"", "postgres://%invalid"} {
		if _, err := Open(context.Background(), dsn); err == nil {
			t.Fatal("accepted invalid database settings")
		}
	}
}
