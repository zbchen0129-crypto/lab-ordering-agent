package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	labv1 "github.com/zbchen0129-crypto/lab-ordering-agent/api/lab/v1"
	"github.com/zbchen0129-crypto/lab-ordering-agent/internal/store"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/structpb"
)

func (s *Server) SubmitPanel(ctx context.Context, req *labv1.SubmitPanelRequest) (*labv1.PanelStatus, error) {
	tracer := otel.Tracer("lab/workflow")
	ctx, span := tracer.Start(ctx, "panel.submit")
	defer span.End()
	input := strings.TrimSpace(req.GetText())
	if len(input) == 0 || len(input) > 16<<10 {
		return nil, status.Error(codes.InvalidArgument, "panel text must be 1 to 16384 bytes")
	}
	if s.Extractor == nil {
		return nil, status.Error(codes.FailedPrecondition, "configure the OpenAI extractor or enable synthetic fixture mode")
	}
	id, err := s.Workflow.Receive(ctx, input)
	if err != nil {
		return nil, failure("persist input", err)
	}
	span.SetAttributes(attribute.String("lab.panel_id", id))
	extraction, extractionSpan := tracer.Start(ctx, "panel.extract")
	result, extractErr := s.Extractor.Extract(extraction, input)
	extractionSpan.SetAttributes(attribute.String("lab.extractor", result.Model),
		attribute.Float64("lab.llm_ms", float64(result.LLMTime)/float64(time.Millisecond)))
	if extractErr != nil {
		extractionSpan.RecordError(extractErr)
	}
	extractionSpan.End()
	// Preserve an auditable outcome even if the client disconnects during extraction.
	persist, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	validate, validationSpan := tracer.Start(persist, "panel.validate_and_persist")
	err = s.Workflow.Complete(validate, id, result, extractErr)
	validationSpan.End()
	if err != nil {
		return nil, failure("persist extraction and decision", err)
	}
	panel, err := s.Workflow.Status(persist, id)
	if err != nil {
		return nil, failure("query panel", err)
	}
	if panel.OrderID != "" {
		deliver, deliverySpan := tracer.Start(persist, "panel.deliver")
		_, err := s.Workflow.Deliver(deliver, s.LIS, panel.OrderID)
		deliverySpan.End()
		if err != nil {
			slog.WarnContext(ctx, "immediate LIS attempt deferred", "order_id", panel.OrderID)
		}
		if panel, err = s.Workflow.Status(persist, id); err != nil {
			return nil, failure("query delivery status", err)
		}
	}
	span.SetAttributes(attribute.String("lab.state", panel.State))
	slog.DebugContext(ctx, "panel processed", "panel_id", id, "state", panel.State,
		"trace_id", span.SpanContext().TraceID().String())
	return response(panel, result.LLMTime, result.Model)
}

func (s *Server) GetPanel(ctx context.Context, req *labv1.GetPanelRequest) (*labv1.PanelStatus, error) {
	if !validID(req.GetPanelId()) {
		return nil, status.Error(codes.InvalidArgument, "invalid panel id")
	}
	panel, err := s.Workflow.Status(ctx, req.GetPanelId())
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, status.Error(codes.NotFound, "panel not found")
	}
	if err != nil {
		return nil, failure("query panel", err)
	}
	return response(panel, 0, "")
}

func (s *Server) GetOrderAudit(ctx context.Context, req *labv1.GetOrderAuditRequest) (*labv1.OrderAudit, error) {
	id := req.GetOrderId()
	if !validID(id) {
		return nil, status.Error(codes.InvalidArgument, "invalid order id")
	}
	results, err := s.Workflow.Audit(ctx, id)
	if err != nil {
		return nil, failure("query order audit", err)
	}
	if len(results) == 0 {
		return nil, status.Error(codes.NotFound, "order not found")
	}
	output := &labv1.OrderAudit{OrderId: id, Events: make([]*labv1.AuditEvent, 0, len(results))}
	for _, item := range results {
		details, err := protobufJSON(item.Details)
		if err != nil {
			return nil, failure("decode audit event", err)
		}
		output.Events = append(output.Events, &labv1.AuditEvent{
			Kind: item.Kind, Actor: item.Actor, OccurredAt: item.At.UTC().Format(time.RFC3339Nano),
			Details: details,
		})
	}
	return output, nil
}

func response(panel store.Status, elapsed time.Duration, model string) (*labv1.PanelStatus, error) {
	extraction, err := protobufJSON(panel.Extraction)
	if err != nil {
		return nil, failure("decode panel extraction", err)
	}
	decision, err := protobufJSON(panel.Decision)
	if err != nil {
		return nil, failure("decode rule decision", err)
	}
	return &labv1.PanelStatus{
		PanelId: panel.PanelID, State: panel.State, OrderId: panel.OrderID,
		Extraction: extraction, Decision: decision, LlmMs: float64(elapsed) / float64(time.Millisecond),
		Extractor: model,
	}, nil
}

func protobufJSON(raw []byte) (*structpb.Struct, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil, err
	}
	return structpb.NewStruct(obj)
}

func validID(id string) bool {
	_, err := uuid.Parse(id)
	return len(id) == 36 && err == nil
}

func failure(operation string, err error) error {
	slog.Error("lab workflow operation failed", "operation", operation, "error_type", fmt.Sprintf("%T", err))
	return status.Error(codes.Internal, operation+" failed")
}
