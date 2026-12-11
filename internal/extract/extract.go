package extract

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v5"
)

//go:embed panel.schema.json
var schema string

var compiled = jsonschema.MustCompileString("panel.schema.json", schema)

var ErrUnavailable = errors.New("extractor unavailable")

type Panel struct {
	PatientID string   `json:"patient_id"`
	DrawDate  string   `json:"draw_date"`
	AgeYears  int      `json:"age_years"`
	Sex       string   `json:"sex"`
	Fasting   string   `json:"fasting"`
	Items     []string `json:"items"`
	Issues    []string `json:"issues"`
}

type Result struct {
	Panel   Panel
	LLMTime time.Duration
	Model   string
}

type Extractor interface {
	Extract(context.Context, string) (Result, error)
}

func Decode(raw []byte) (Panel, error) {
	var document any
	var result Panel
	if err := json.Unmarshal(raw, &document); err != nil {
		return result, errors.New("extraction is not a JSON object")
	}
	if err := compiled.Validate(document); err != nil {
		return result, errors.New("extraction violates panel JSON schema")
	}
	if err := json.Unmarshal(raw, &result); err != nil {
		return result, fmt.Errorf("decode extracted fields: %w", err)
	}
	return result, nil
}
