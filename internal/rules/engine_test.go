package rules

import (
	"slices"
	"strings"
	"testing"

	"github.com/zbchen0129-crypto/lab-ordering-agent/internal/extract"
)

func normal() extract.Panel {
	return extract.Panel{PatientID: "synthetic-1", DrawDate: "2025-03-15", AgeYears: 52,
		Sex: "female", Fasting: "yes", Items: []string{"CBC"}}
}

func TestTwentyAbnormalPanels(t *testing.T) {
	engine, err := Demo()
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name   string
		edit   func(*extract.Panel)
		prior  []string
		want   Outcome
		reason string
	}{
		{"missing patient", func(p *extract.Panel) { p.PatientID = "" }, nil, Review, "patient_id"},
		{"invalid patient", func(p *extract.Panel) { p.PatientID = "two ids" }, nil, Review, "patient_id"},
		{"missing draw date", func(p *extract.Panel) { p.DrawDate = "" }, nil, Review, "draw_date"},
		{"invalid draw date", func(p *extract.Panel) { p.DrawDate = "2025-02-30" }, nil, Review, "draw_date"},
		{"no items", func(p *extract.Panel) { p.Items = nil }, nil, Review, "item_count"},
		{"unsupported item", func(p *extract.Panel) { p.Items = []string{"UNMAPPED"} }, nil, Review, "unknown_test"},
		{"same test twice", func(p *extract.Panel) { p.Items = []string{"CBC", "CBC"} }, nil, Reject, "duplicate_in_panel"},
		{"same test three times", func(p *extract.Panel) { p.Items = []string{"CBC", "CBC", "CBC"} }, nil, Reject, "duplicate_in_panel"},
		{"existing draw order", func(_ *extract.Panel) {}, []string{"CBC"}, Reject, "duplicate_existing_order"},
		{"existing overlap one item", func(p *extract.Panel) { p.Items = []string{"CBC", "BMP"} }, []string{"BMP"}, Reject, "duplicate_existing_order"},
		{"CBC combination", func(p *extract.Panel) { p.Items = []string{"CBC", "CBC_DIFF"} }, nil, Reject, "incompatible_combination"},
		{"thyroid combination", func(p *extract.Panel) { p.Items = []string{"TSH", "TSH_REFLEX"} }, nil, Reject, "incompatible_combination"},
		{"fasting unknown", func(p *extract.Panel) { p.Items, p.Fasting = []string{"LIPID"}, "unknown" }, nil, Review, "fasting_confirmation"},
		{"fasting no", func(p *extract.Panel) { p.Items, p.Fasting = []string{"LIPID"}, "no" }, nil, Review, "fasting_confirmation"},
		{"unknown reference age", func(p *extract.Panel) { p.Items, p.AgeYears = []string{"TSH"}, -1 }, nil, Review, "reference_profile"},
		{"unknown reference sex", func(p *extract.Panel) { p.Items, p.Sex = []string{"TSH"}, "unknown" }, nil, Review, "reference_profile"},
		{"reflex outside age profile", func(p *extract.Panel) { p.Items, p.AgeYears = []string{"TSH_REFLEX"}, 12 }, nil, Review, "reference_profile"},
		{"unsupported age", func(p *extract.Panel) { p.AgeYears = 155 }, nil, Review, "age_invalid"},
		{"literal ambiguity", func(p *extract.Panel) { p.Issues = []string{"conflicting fasting status"} }, nil, Review, "extraction_ambiguity"},
		{"ambiguity and conflict", func(p *extract.Panel) {
			p.Items, p.Issues = []string{"CBC", "CBC_DIFF"}, []string{"conflicting patient"}
		}, nil, Review, "incompatible_combination"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			panel := normal()
			tt.edit(&panel)
			decision := engine.Decide(panel, tt.prior)
			if decision.Outcome != tt.want || !slices.ContainsFunc(decision.Reasons, func(reason Reason) bool {
				return reason.Code == tt.reason
			}) {
				t.Fatalf("decision = %+v, want %s / %s", decision, tt.want, tt.reason)
			}
		})
	}
}

func TestPassingPanelGetsReferenceProfile(t *testing.T) {
	engine, err := Demo()
	if err != nil {
		t.Fatal(err)
	}
	panel := normal()
	panel.Items = []string{"TSH", "CBC", "LIPID"}
	decision := engine.Decide(panel, []string{"UA"})
	if decision.Outcome != Pass || len(decision.References) != 1 ||
		decision.References[0].Profile != "demo-tsh-adult-female" {
		t.Fatalf("unexpected decision: %+v", decision)
	}
}

func TestRejectsMisspelledAndOverlappingPolicy(t *testing.T) {
	for _, changed := range []string{
		strings.Replace(string(demo), "fasting_required", "fasting_requred", 1),
		strings.Replace(string(demo), "max_age: 17", "max_age: 18", 1),
	} {
		if _, err := Load([]byte(changed)); err == nil {
			t.Fatal("invalid policy loaded")
		}
	}
}
