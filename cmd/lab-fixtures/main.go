package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"

	"github.com/zbchen0129-crypto/lab-ordering-agent/internal/fixtures"
)

func main() {
	split := flag.String("split", "dev", "dataset split")
	final := flag.Bool("final-acceptance", false, "unlock held-out data at final acceptance")
	flag.Parse()
	if *split == "held-out" && !*final {
		fmt.Fprintln(os.Stderr, "held-out data is reserved for final acceptance")
		os.Exit(1)
	}
	rows, err := fixtures.Dataset(*split)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	output := json.NewEncoder(os.Stdout)
	for _, row := range rows {
		if err := output.Encode(row); err != nil {
			fmt.Fprintln(os.Stderr, "write fixtures:", err)
			os.Exit(1)
		}
	}
}
