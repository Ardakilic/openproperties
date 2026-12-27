package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/Ardakilic/openproperties/internal/covercheck"
)

func main() {
	profile := flag.String("profile", ".artifacts/coverage.out", "path to Go coverage profile")
	expected := flag.String("expected", "", "path to expected packages file")
	min := flag.Int("min", 90, "minimum aggregate statement coverage percentage")
	flag.Parse()

	if err := covercheck.Run(*profile, *expected, *min, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "covercheck:", err)
		os.Exit(1)
	}
}
