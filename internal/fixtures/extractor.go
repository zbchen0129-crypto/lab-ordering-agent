package fixtures

import (
	"context"
	"strconv"
	"strings"

	"github.com/zbchen0129-crypto/lab-ordering-agent/internal/extract"
)

// Extractor handles the labeled demo records while running the workflow offline.
type Extractor struct{}

func (Extractor) Extract(_ context.Context, text string) (extract.Result, error) {
	panel := extract.Panel{AgeYears: -1, Sex: "unknown", Fasting: "unknown", Items: []string{},
		Issues: []string{}}
	fields := make(map[string]string)
	conflicts := make(map[string]bool)
	for _, line := range strings.Split(text, "\n") {
		label, value, found := strings.Cut(line, ":")
		if !found {
			continue
		}
		label, value = strings.ToLower(strings.TrimSpace(label)), strings.TrimSpace(value)
		if label == "tests" {
			for _, item := range strings.Split(value, ",") {
				code := strings.ToUpper(strings.TrimSpace(item))
				if code != "" {
					panel.Items = append(panel.Items, code)
				}
			}
			continue
		}
		if previous, exists := fields[label]; exists && previous != value {
			if !conflicts[label] {
				panel.Issues = append(panel.Issues, "conflicting "+label)
			}
			conflicts[label] = true
		}
		fields[label] = value
	}
	for label := range conflicts {
		delete(fields, label)
	}
	panel.PatientID, panel.DrawDate = fields["patient"], fields["draw date"]
	if age, err := strconv.Atoi(fields["age"]); err == nil {
		panel.AgeYears = age
	}
	if sex := strings.ToLower(fields["sex"]); sex == "male" || sex == "female" {
		panel.Sex = sex
	}
	if fasting := strings.ToLower(fields["fasting"]); fasting == "yes" || fasting == "no" {
		panel.Fasting = fasting
	}
	return extract.Result{Panel: panel, Model: "synthetic-fixture"}, nil
}
