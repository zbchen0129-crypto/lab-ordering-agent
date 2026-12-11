package extract

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

type transport func(*http.Request) (*http.Response, error)

func (f transport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

const valid = `{"patient_id":"fixture-9","draw_date":"2025-05-13","age_years":42,"sex":"female","fasting":"yes","items":["CBC","CBC","LIPID"],"issues":[]}`

func TestOpenAIRequestsStrictJSONSchema(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "synthetic-test-token")
	t.Setenv("OPENAI_MODEL", DefaultModel)
	client := &http.Client{Transport: transport(func(req *http.Request) (*http.Response, error) {
		var request struct {
			Model  string `json:"model"`
			Format struct {
				Type string `json:"type"`
				JSON struct {
					Strict bool `json:"strict"`
				} `json:"json_schema"`
			} `json:"response_format"`
		}
		if err := json.NewDecoder(req.Body).Decode(&request); err != nil {
			t.Fatal(err)
		}
		if request.Model != DefaultModel || request.Format.Type != "json_schema" || !request.Format.JSON.Strict {
			t.Fatalf("unexpected provider request: %+v", request)
		}
		raw, err := json.Marshal(map[string]any{"choices": []any{
			map[string]any{"finish_reason": "stop", "message": map[string]string{"role": "assistant", "content": valid}},
		}})
		if err != nil {
			t.Fatal(err)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(string(raw))), Header: http.Header{}}, nil
	})}
	extractor, err := FromEnvironment(client)
	if err != nil {
		t.Fatal(err)
	}
	result, err := extractor.Extract(context.Background(), "Synthetic lab panel")
	if err != nil || len(result.Panel.Items) != 3 || result.Panel.Items[1] != "CBC" {
		t.Fatalf("extraction = %+v, err = %v", result, err)
	}
}

func TestSchemaRejectsWrongShape(t *testing.T) {
	for _, invalid := range []string{
		`{}`, `[]`, strings.Replace(valid, "LIPID", "UNSUPPORTED", 1),
		strings.Replace(valid, `"age_years":42`, `"age_years":null`, 1),
		strings.Replace(valid, `"issues":[]`, `"issues":[],"ignored":true`, 1),
	} {
		if _, err := Decode([]byte(invalid)); err == nil {
			t.Fatalf("accepted invalid document %q", invalid)
		}
	}
}

func TestMissingToken(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "")
	if _, err := FromEnvironment(nil); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("got %v, want unavailable", err)
	}
}
