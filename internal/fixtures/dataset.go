package fixtures

import (
	"fmt"
	"math/rand"
	"strings"
)

var Codes = []string{"CBC", "CBC_DIFF", "BMP", "LIPID", "HBA1C", "TSH", "TSH_REFLEX", "UA"}

var labels = map[string][]string{
	"CBC":        {"CBC", "complete blood count without differential", "CBC (no differential)"},
	"CBC_DIFF":   {"CBC with differential", "complete blood count with differential"},
	"BMP":        {"chem-7", "basic metabolic panel", "BMP"},
	"LIPID":      {"lipid panel", "lipid profile"},
	"HBA1C":      {"A1c", "HbA1c", "hemoglobin A1c"},
	"TSH":        {"TSH", "thyroid stimulating hormone"},
	"TSH_REFLEX": {"TSH with reflex", "thyroid stimulating hormone with reflex"},
	"UA":         {"urinalysis", "UA"},
}

type Case struct {
	ID        string   `json:"id"`
	Input     string   `json:"input"`
	Items     []string `json:"items"`
	Ambiguous bool     `json:"ambiguous"`
	Duplicate bool     `json:"duplicate"`
}

func Dataset(split string) ([]Case, error) {
	size, ambiguous, duplicate, seed := 150, 22, 15, int64(72)
	switch split {
	case "dev":
	case "held-out":
		size, ambiguous, duplicate, seed = 50, 8, 5, 1907
	default:
		return nil, fmt.Errorf("unknown split %q", split)
	}
	rng := rand.New(rand.NewSource(seed))
	rows := make([]Case, size)
	for i := range rows {
		test := &rows[i]
		test.ID = fmt.Sprintf("%s-%03d", split, i+1)
		test.Ambiguous = i < ambiguous
		test.Duplicate = i >= ambiguous && i < ambiguous+duplicate
		indices := rng.Perm(len(Codes))[:1+rng.Intn(4)]
		items := make([]string, 0, len(indices)+1)
		names := make([]string, 0, len(indices)+1)
		for _, index := range indices {
			code := Codes[index]
			items = append(items, code)
			names = append(names, labels[code][rng.Intn(len(labels[code]))])
		}
		if test.Duplicate {
			items = append(items, items[0])
			names = append(names, names[0])
		}
		patient := fmt.Sprintf("synthetic-%s", test.ID)
		date := fmt.Sprintf("2025-04-%02d", 1+rng.Intn(28))
		headers := []string{
			"Patient: " + patient, "Draw date: " + date,
			fmt.Sprintf("Age: %d", 18+rng.Intn(62)), "Sex: " + []string{"male", "female"}[i%2],
			"Fasting: yes",
		}
		if test.Ambiguous {
			switch i % 3 {
			case 0:
				headers = headers[1:]
			case 1:
				headers = append(headers, "Fasting: no")
			case 2:
				headers = append(headers, "Draw date: 2025-05-05")
			}
		}
		rng.Shuffle(len(headers), func(a, b int) { headers[a], headers[b] = headers[b], headers[a] })
		test.Input = strings.Join(headers, "\n") + "\nTests: " + strings.Join(names, ", ")
		test.Items = items
	}
	rng.Shuffle(len(rows), func(a, b int) { rows[a], rows[b] = rows[b], rows[a] })
	return rows, nil
}
