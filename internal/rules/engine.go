package rules

import (
	"bytes"
	_ "embed"
	"fmt"
	"regexp"
	"slices"
	"time"

	"github.com/zbchen0129-crypto/lab-ordering-agent/internal/extract"
	"gopkg.in/yaml.v3"
)

//go:embed demo.yaml
var demo []byte

var patientID = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._:-]{0,127}$`)

type Outcome string

const (
	Pass   Outcome = "pass"
	Review Outcome = "review"
	Reject Outcome = "reject"
)

type Reason struct {
	Code   string `json:"code"`
	Detail string `json:"detail"`
}

type Reference struct {
	Item    string `json:"item"`
	Profile string `json:"profile"`
}

type Decision struct {
	Outcome    Outcome     `json:"outcome"`
	Version    string      `json:"version"`
	Reasons    []Reason    `json:"reasons"`
	References []Reference `json:"references"`
}

type referenceRule struct {
	MinAge  int    `yaml:"min_age"`
	MaxAge  int    `yaml:"max_age"`
	Sex     string `yaml:"sex"`
	Profile string `yaml:"profile"`
}

type Engine struct {
	Version           string                     `yaml:"version"`
	RequiredFields    []string                   `yaml:"required_fields"`
	Supported         []string                   `yaml:"supported"`
	DuplicateDecision Outcome                    `yaml:"duplicate_decision"`
	Conflicts         [][]string                 `yaml:"conflicts"`
	FastingRequired   []string                   `yaml:"fasting_required"`
	FastingReview     map[string]string          `yaml:"fasting_review"`
	References        map[string][]referenceRule `yaml:"references"`
}

func Demo() (*Engine, error) { return Load(demo) }

func Load(data []byte) (*Engine, error) {
	var engine Engine
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	if err := decoder.Decode(&engine); err != nil {
		return nil, fmt.Errorf("decode rule policy: %w", err)
	}
	if engine.Version == "" || len(engine.Supported) == 0 ||
		(engine.DuplicateDecision != Review && engine.DuplicateDecision != Reject) {
		return nil, fmt.Errorf("rule policy requires a version, supported tests and duplicate decision")
	}
	for _, required := range []string{"patient_id", "draw_date", "items"} {
		if !slices.Contains(engine.RequiredFields, required) {
			return nil, fmt.Errorf("rule policy is missing required field %s", required)
		}
	}
	for _, conflict := range engine.Conflicts {
		if len(conflict) != 2 || conflict[0] == conflict[1] ||
			!slices.Contains(engine.Supported, conflict[0]) || !slices.Contains(engine.Supported, conflict[1]) {
			return nil, fmt.Errorf("invalid conflict pair %v", conflict)
		}
	}
	for _, item := range engine.FastingRequired {
		if !slices.Contains(engine.Supported, item) {
			return nil, fmt.Errorf("unknown fasting item %s", item)
		}
	}
	if len(engine.FastingRequired) > 0 &&
		(engine.FastingReview["unknown"] == "" || engine.FastingReview["no"] == "") {
		return nil, fmt.Errorf("fasting rules require reviewer guidance for unknown and no")
	}
	for item, profiles := range engine.References {
		if !slices.Contains(engine.Supported, item) || len(profiles) == 0 {
			return nil, fmt.Errorf("invalid reference rule for %s", item)
		}
		for i, profile := range profiles {
			if profile.MinAge < 0 || profile.MaxAge > 130 || profile.MaxAge < profile.MinAge ||
				!slices.Contains([]string{"any", "male", "female"}, profile.Sex) || profile.Profile == "" {
				return nil, fmt.Errorf("invalid reference profile for %s", item)
			}
			for _, other := range profiles[:i] {
				overlap := profile.MinAge <= other.MaxAge && other.MinAge <= profile.MaxAge
				if overlap && (profile.Sex == other.Sex || profile.Sex == "any" || other.Sex == "any") {
					return nil, fmt.Errorf("overlapping reference profiles for %s", item)
				}
			}
		}
	}
	return &engine, nil
}

func (engine *Engine) Decide(panel extract.Panel, previousItems []string) Decision {
	decision := Decision{Outcome: Pass, Version: engine.Version, Reasons: []Reason{}, References: []Reference{}}
	add := func(outcome Outcome, code, detail string) {
		decision.Reasons = append(decision.Reasons, Reason{Code: code, Detail: detail})
		// Ambiguities always get human confirmation, even alongside a blocking rule.
		if outcome == Review || decision.Outcome == Pass {
			decision.Outcome = outcome
		}
	}
	if !patientID.MatchString(panel.PatientID) {
		add(Review, "patient_id", "patient identifier missing or invalid")
	}
	if _, err := time.Parse(time.DateOnly, panel.DrawDate); err != nil {
		add(Review, "draw_date", "draw date missing or invalid")
	}
	if len(panel.Items) == 0 || len(panel.Items) > 50 {
		add(Review, "item_count", "item count outside supported range")
	}
	if panel.AgeYears < -1 || panel.AgeYears > 130 {
		add(Review, "age_invalid", "age falls outside supported demographic range")
	}
	for _, issue := range panel.Issues {
		add(Review, "extraction_ambiguity", issue)
	}
	seen := make(map[string]bool)
	for _, item := range panel.Items {
		if !slices.Contains(engine.Supported, item) {
			add(Review, "unknown_test", item)
			continue
		}
		if seen[item] {
			add(engine.DuplicateDecision, "duplicate_in_panel", item)
			continue
		}
		seen[item] = true
		if slices.Contains(previousItems, item) {
			add(engine.DuplicateDecision, "duplicate_existing_order", item)
		}
		if slices.Contains(engine.FastingRequired, item) && panel.Fasting != "yes" {
			if panel.Fasting == "no" {
				add(Review, "nonfasting_declared", item+": "+engine.FastingReview["no"])
			} else {
				add(Review, "fasting_unconfirmed", item+": "+engine.FastingReview["unknown"])
			}
		}
		if profiles := engine.References[item]; len(profiles) > 0 {
			index := slices.IndexFunc(profiles, func(r referenceRule) bool {
				return panel.AgeYears >= r.MinAge && panel.AgeYears <= r.MaxAge &&
					(r.Sex == "any" || panel.Sex == r.Sex)
			})
			if index < 0 {
				add(Review, "reference_profile", item)
			} else {
				decision.References = append(decision.References, Reference{Item: item, Profile: profiles[index].Profile})
			}
		}
	}
	for _, pair := range engine.Conflicts {
		if seen[pair[0]] && seen[pair[1]] {
			add(Reject, "incompatible_combination", pair[0]+" + "+pair[1])
		}
	}
	return decision
}
