package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/zbchen0129-crypto/lab-ordering-agent/internal/extract"
	"github.com/zbchen0129-crypto/lab-ordering-agent/internal/rules"
)

var (
	ErrReviewClosed  = errors.New("review is no longer pending")
	ErrInvalidReview = errors.New("invalid review submission")
	ErrNeedsChanges  = errors.New("resolve the remaining rule findings before approval")
)

type Database interface {
	Begin(context.Context) (pgx.Tx, error)
	Query(context.Context, string, ...any) (pgx.Rows, error)
	QueryRow(context.Context, string, ...any) pgx.Row
}

type Workflow struct {
	Pool  Database
	Rules *rules.Engine
}

type Status struct {
	PanelID    string
	State      string
	OrderID    string
	Decision   []byte
	Extraction []byte
}

type Review struct {
	Status
	Input string
}

type Event struct {
	Kind, Actor string
	At          time.Time
	Details     []byte
}

func event(ctx context.Context, tx pgx.Tx, id, actor, kind string, details any) error {
	_, err := tx.Exec(ctx, `
		INSERT INTO audit_events (panel_id, actor, kind, details) VALUES ($1, $2, $3, $4)
	`, id, actor, kind, details)
	return err
}

func (w Workflow) Receive(ctx context.Context, input string) (id string, err error) {
	err = pgx.BeginFunc(ctx, w.Pool, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, "INSERT INTO panels (input_text) VALUES ($1) RETURNING id", input).
			Scan(&id); err != nil {
			return err
		}
		return event(ctx, tx, id, "api", "panel_received", map[string]int{"input_bytes": len(input)})
	})
	return id, err
}

func (w Workflow) Complete(ctx context.Context, id string, result extract.Result, extractErr error) error {
	return pgx.BeginFunc(ctx, w.Pool, func(tx pgx.Tx) error {
		var state string
		if err := tx.QueryRow(ctx, "SELECT state FROM panels WHERE id=$1 FOR UPDATE", id).Scan(&state); err != nil {
			return err
		}
		if state != "received" {
			return fmt.Errorf("panel was already processed")
		}
		if extractErr != nil {
			result.Panel = extract.Panel{AgeYears: -1, Sex: "unknown", Fasting: "unknown",
				Items: []string{}, Issues: []string{"extraction could not be verified"}}
		}
		if err := event(ctx, tx, id, "extractor", "panel_extracted", map[string]any{
			"panel": result.Panel, "model": result.Model, "llm_ms": result.LLMTime.Milliseconds(),
			"extraction_failed": extractErr != nil,
		}); err != nil {
			return err
		}
		decision, err := w.decide(ctx, tx, result.Panel)
		if err != nil {
			return err
		}
		if err := event(ctx, tx, id, "system", "rules_evaluated", decision); err != nil {
			return err
		}
		switch decision.Outcome {
		case rules.Pass:
			if err := queueOrder(ctx, tx, id, "system:auto", result.Panel); err != nil {
				return err
			}
			return setPanel(ctx, tx, id, "pending_lis", result.Panel, decision)
		case rules.Review:
			if _, err := tx.Exec(ctx, "INSERT INTO reviews (panel_id) VALUES ($1)", id); err != nil {
				return err
			}
			if err := event(ctx, tx, id, "system", "review_queued", map[string]any{}); err != nil {
				return err
			}
			return setPanel(ctx, tx, id, "review", result.Panel, decision)
		default:
			return setPanel(ctx, tx, id, "rejected", result.Panel, decision)
		}
	})
}

func (w Workflow) decide(ctx context.Context, tx pgx.Tx, panel extract.Panel) (rules.Decision, error) {
	var history []string
	if date, err := time.Parse(time.DateOnly, panel.DrawDate); err == nil && panel.PatientID != "" {
		// Serializes the prior-order check and insertion for a patient and draw date.
		key := panel.PatientID + "|" + panel.DrawDate
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1::text, 0))", key); err != nil {
			return rules.Decision{}, err
		}
		if err := tx.QueryRow(ctx, `
			SELECT ARRAY(SELECT DISTINCT unnest(items) FROM orders WHERE patient_id=$1 AND draw_date=$2)
		`, panel.PatientID, date).Scan(&history); err != nil {
			return rules.Decision{}, err
		}
	}
	return w.Rules.Decide(panel, history), nil
}

func setPanel(ctx context.Context, tx pgx.Tx, id, state string, panel extract.Panel, decision rules.Decision) error {
	drawDate, err := time.Parse(time.DateOnly, panel.DrawDate)
	var date any
	if err == nil {
		date = drawDate
	}
	_, err = tx.Exec(ctx, `
		UPDATE panels SET state=$2, patient_id=NULLIF($3,''), draw_date=$4,
			extraction=$5, decision=$6, updated_at=clock_timestamp() WHERE id=$1
	`, id, state, panel.PatientID, date, panel, decision)
	return err
}

func queueOrder(ctx context.Context, tx pgx.Tx, panelID, actor string, panel extract.Panel) error {
	date, err := time.Parse(time.DateOnly, panel.DrawDate)
	if err != nil {
		return err
	}
	var orderID string
	if err := tx.QueryRow(ctx, `
		INSERT INTO orders (panel_id, patient_id, draw_date, items)
		VALUES ($1,$2,$3,$4) RETURNING id
	`, panelID, panel.PatientID, date, panel.Items).Scan(&orderID); err != nil {
		return err
	}
	return event(ctx, tx, panelID, actor, "lis_order_queued", map[string]string{"order_id": orderID})
}

func (w Workflow) Review(ctx context.Context, id, action, reviewer, note string, edited *extract.Panel) error {
	reviewer, note = strings.TrimSpace(reviewer), strings.TrimSpace(note)
	if reviewer == "" || len(reviewer) > 100 || note == "" || len(note) > 1000 ||
		(action != "approve" && action != "modify" && action != "reject") ||
		(action == "modify" && edited == nil) {
		return ErrInvalidReview
	}
	return pgx.BeginFunc(ctx, w.Pool, func(tx pgx.Tx) error {
		var current string
		var original []byte
		err := tx.QueryRow(ctx, `
			SELECT r.state,p.extraction FROM reviews r JOIN panels p ON p.id=r.panel_id
			WHERE r.panel_id=$1 FOR UPDATE OF r,p
		`, id).Scan(&current, &original)
		if err != nil {
			return err
		}
		if current != "pending" {
			return ErrReviewClosed
		}
		reviewState := "rejected"
		if action == "reject" {
			if _, err := tx.Exec(ctx, "UPDATE panels SET state='rejected', updated_at=clock_timestamp() WHERE id=$1", id); err != nil {
				return err
			}
		} else {
			var confirmed extract.Panel
			if action == "modify" {
				confirmed = *edited
				reviewState = "modified"
			} else {
				if err := json.Unmarshal(original, &confirmed); err != nil {
					return err
				}
				reviewState = "approved"
			}
			confirmed.Issues = []string{}
			decision, err := w.decide(ctx, tx, confirmed)
			if err != nil {
				return err
			}
			if decision.Outcome != rules.Pass {
				return fmt.Errorf("%w: %s", ErrNeedsChanges, decision.Reasons[0].Code)
			}
			if err := event(ctx, tx, id, reviewer, "review_rules_evaluated", decision); err != nil {
				return err
			}
			if err := queueOrder(ctx, tx, id, reviewer, confirmed); err != nil {
				return err
			}
			if err := setPanel(ctx, tx, id, "pending_lis", confirmed, decision); err != nil {
				return err
			}
			if action == "modify" {
				edited = &confirmed
			}
		}
		if _, err := tx.Exec(ctx, `
			UPDATE reviews SET state=$2,reviewer=$3,reason=$4,revised_extraction=$5,
				completed_at=clock_timestamp() WHERE panel_id=$1
		`, id, reviewState, reviewer, note, edited); err != nil {
			return err
		}
		return event(ctx, tx, id, reviewer, "review_completed", map[string]any{
			"action": action, "note": note, "revised_extraction": edited,
		})
	})
}

func (w Workflow) Status(ctx context.Context, id string) (result Status, err error) {
	err = w.Pool.QueryRow(ctx, `
		SELECT p.id,p.state,COALESCE(o.id::text,''),p.decision,p.extraction FROM panels p
		LEFT JOIN orders o ON o.panel_id=p.id WHERE p.id=$1
	`, id).Scan(&result.PanelID, &result.State, &result.OrderID, &result.Decision, &result.Extraction)
	return result, err
}

func (w Workflow) Pending(ctx context.Context) ([]Review, error) {
	rows, err := w.Pool.Query(ctx, `
		SELECT p.id,p.input_text,p.decision,p.extraction FROM reviews r
		JOIN panels p ON p.id=r.panel_id WHERE r.state='pending'
		ORDER BY r.created_at LIMIT 100
	`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (review Review, err error) {
		err = row.Scan(&review.PanelID, &review.Input, &review.Decision, &review.Extraction)
		return review, err
	})
}

func (w Workflow) Audit(ctx context.Context, orderID string) ([]Event, error) {
	rows, err := w.Pool.Query(ctx, `
		SELECT a.kind,a.actor,a.occurred_at,a.details FROM audit_events a
		JOIN orders o ON o.panel_id=a.panel_id WHERE o.id=$1 ORDER BY a.id
	`, orderID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (event Event, err error) {
		err = row.Scan(&event.Kind, &event.Actor, &event.At, &event.Details)
		return event, err
	})
}
