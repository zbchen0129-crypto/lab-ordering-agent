package fixtures

import (
	"context"
	"reflect"
	"testing"
)

func TestDevelopmentSplit(t *testing.T) {
	dataset, err := Dataset("dev")
	if err != nil {
		t.Fatal(err)
	}
	second, err := Dataset("dev")
	if err != nil || !reflect.DeepEqual(dataset, second) {
		t.Fatal("development split must be reproducible")
	}
	ambiguous, duplicate := 0, 0
	for _, row := range dataset {
		if row.Ambiguous {
			ambiguous++
		}
		if row.Duplicate {
			duplicate++
		}
	}
	if len(dataset) != 150 || ambiguous != 22 || duplicate != 15 {
		t.Fatalf("development split counts: %d %d %d", len(dataset), ambiguous, duplicate)
	}
}

func TestConflictingFixtureIsPreserved(t *testing.T) {
	result, err := (Extractor{}).Extract(context.Background(),
		"Patient: fixture-7\nFasting: yes\nFasting: no\nTests: CBC, CBC")
	if err != nil || result.Panel.Fasting != "unknown" || len(result.Panel.Issues) != 1 ||
		len(result.Panel.Items) != 2 {
		t.Fatalf("fixture extraction = %+v, err = %v", result, err)
	}
}
