package store

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

type LIS struct {
	BaseURL string
	Client  *http.Client
}

type lisOrder struct {
	PatientID string   `json:"patient_id"`
	Items     []string `json:"items"`
}

type delivery struct {
	lisOrder
	OrderID, PanelID string
	Attempts         int
}

func (l LIS) put(ctx context.Context, pending delivery) ([]byte, error) {
	body, err := json.Marshal(pending.lisOrder)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut,
		strings.TrimRight(l.BaseURL, "/")+"/v1/orders/"+pending.OrderID, bytes.NewReader(body))
	if err != nil {
		return nil, errors.New("invalid LIS endpoint")
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := l.Client.Do(req)
	if err != nil {
		return nil, errors.New("LIS request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("LIS returned HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 32<<10))
	if err != nil {
		return nil, errors.New("LIS receipt unreadable")
	}
	var receipt struct {
		lisOrder
		ID         string    `json:"id"`
		ReceivedAt time.Time `json:"received_at"`
	}
	if err := json.Unmarshal(data, &receipt); err != nil || receipt.ID != pending.OrderID ||
		receipt.ReceivedAt.IsZero() || receipt.PatientID != pending.PatientID ||
		!slices.Equal(receipt.Items, pending.Items) {
		return nil, errors.New("LIS receipt does not match the order")
	}
	return data, nil
}

func (w Workflow) Deliver(ctx context.Context, lis LIS, orderID string) (attempted bool, err error) {
	err = pgx.BeginFunc(ctx, w.Pool, func(tx pgx.Tx) error {
		var pending delivery
		err := tx.QueryRow(ctx, `
			SELECT id,panel_id,patient_id,items,delivery_attempts FROM orders
			WHERE state='pending_lis' AND next_delivery_at<=clock_timestamp()
				AND (NULLIF($1,'')::uuid IS NULL OR id=NULLIF($1,'')::uuid)
			ORDER BY next_delivery_at LIMIT 1 FOR UPDATE SKIP LOCKED
		`, orderID).Scan(&pending.OrderID, &pending.PanelID, &pending.PatientID, &pending.Items, &pending.Attempts)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		attempted = true
		receipt, err := lis.put(ctx, pending)
		if err != nil {
			if _, dbErr := tx.Exec(ctx, `
				UPDATE orders SET delivery_attempts=delivery_attempts+1,
					next_delivery_at=clock_timestamp()+make_interval(secs=>$2)
				WHERE id=$1
			`, pending.OrderID, float64(int64(1)<<min(pending.Attempts, 6))); dbErr != nil {
				return dbErr
			}
			return event(ctx, tx, pending.PanelID, "system:lis", "lis_delivery_failed",
				map[string]any{"order_id": pending.OrderID, "attempt": pending.Attempts + 1, "reason": err.Error()})
		}
		if _, err := tx.Exec(ctx, `
			UPDATE orders SET state='ordered',lis_receipt=$2,delivery_attempts=delivery_attempts+1 WHERE id=$1
		`, pending.OrderID, json.RawMessage(receipt)); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "UPDATE panels SET state='ordered',updated_at=clock_timestamp() WHERE id=$1", pending.PanelID); err != nil {
			return err
		}
		return event(ctx, tx, pending.PanelID, "system:lis", "lis_order_written", json.RawMessage(receipt))
	})
	return attempted, err
}
