package covercheck

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// buildProfile writes a coverage profile with the given blocks.
// Each entry is "pkg|numstmt|count"; consecutive ranges are generated uniquely.
func buildProfile(t *testing.T, pkg string, blocks [][2]int) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "coverage.out")
	var b strings.Builder
	b.WriteString("mode: atomic\n")
	line := 1
	for _, blk := range blocks {
		fmt.Fprintf(&b, "example.com/mod/%s/file.go:%d.1,%d.10 %d %d\n", pkg, line, line, blk[0], blk[1])
		line++
	}
	if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// writeProfile writes an exact profile text.
func writeProfile(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "coverage.out")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func writeFile(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "file.txt")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestPercentString(t *testing.T) {
	tests := []struct {
		covered, total int
		want           string
	}{
		{8999, 10000, "89.99"},
		{9000, 10000, "90.00"},
		{9001, 10000, "90.01"},
		{0, 0, "0.00"},
		{260, 300, "86.66"},
		{2, 3, "66.66"},
		{1, 3, "33.33"},
		{100, 100, "100.00"},
	}
	for _, tc := range tests {
		if got := PercentString(tc.covered, tc.total); got != tc.want {
			t.Errorf("PercentString(%d,%d) = %q, want %q", tc.covered, tc.total, got, tc.want)
		}
	}
}

func TestThresholdBoundaries(t *testing.T) {
	tests := []struct {
		name    string
		blocks  [][2]int
		wantErr bool
		wantPct string
	}{
		{"8,999 of 10,000 fails at 89.99", [][2]int{{8999, 1}, {1001, 0}}, true, "89.99"},
		{"9,000 of 10,000 passes", [][2]int{{9000, 1}, {1000, 0}}, false, "90.00"},
		{"9,001 of 10,000 passes", [][2]int{{9001, 1}, {999, 0}}, false, "90.01"},
		{"0 of 0 fails", [][2]int{}, true, "0.00"},
		{"all zero counts fails zero statements", [][2]int{{0, 1}}, true, "0.00"},
		{"exact 90 percent non-round 9 of 10", [][2]int{{9, 1}, {1, 0}}, false, "90.00"},
		{"exact 90 percent non-round 27 of 30", [][2]int{{27, 1}, {3, 0}}, false, "90.00"},
		{"just below non-round 26 of 30", [][2]int{{26, 1}, {4, 0}}, true, "86.66"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var path string
			if tc.name == "0 of 0 fails" {
				path = writeProfile(t, "mode: atomic\nexample.com/mod/pkg/file.go:1.1,1.10 0 1\n")
			} else {
				path = buildProfile(t, "pkg", tc.blocks)
			}
			res, err := CheckProfile(path, 90)
			if tc.wantErr && err == nil {
				t.Fatalf("expected error, got result %+v", res)
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if res.Percent != tc.wantPct {
				t.Errorf("percent = %q, want %q", res.Percent, tc.wantPct)
			}
		})
	}
}

func TestUnequalPackageSizesAggregate(t *testing.T) {
	// Package A: 100 statements, all covered. Package B: 200 statements, 160 covered.
	content := `mode: atomic
example.com/mod/a/a.go:1.1,2.10 100 1
example.com/mod/b/b.go:1.1,2.10 160 1
example.com/mod/b/b.go:3.1,4.10 40 0
`
	path := writeProfile(t, content)
	res, err := CheckProfile(path, 90)
	if err == nil {
		t.Fatal("260/300 = 86.66% must fail the 90% gate")
	}
	if res.Covered != 260 || res.Total != 300 {
		t.Errorf("covered=%d total=%d, want 260/300", res.Covered, res.Total)
	}
	if res.Percent != "86.66" {
		t.Errorf("percent = %q, want 86.66", res.Percent)
	}
	// Average of package percentages would be (100+80)/2 = 90 -> must not pass.
	var out bytes.Buffer
	err = Run(path, "", 90, &out)
	if err == nil {
		t.Fatal("Run must fail for 260/300")
	}
	if !strings.Contains(out.String(), "covered=260 total=300 percent=86.66%") {
		t.Errorf("output = %q", out.String())
	}
}

func TestDuplicateRangesCountedOnce(t *testing.T) {
	// Same range appears twice: 5 statements, count 1 and count 0.
	content := `mode: atomic
example.com/mod/a/a.go:1.1,2.10 5 1
example.com/mod/a/a.go:1.1,2.10 5 0
`
	path := writeProfile(t, content)
	res, err := CheckProfile(path, 90)
	if err != nil {
		t.Fatalf("duplicate range should merge to 5/5: %v", err)
	}
	if res.Covered != 5 || res.Total != 5 {
		t.Errorf("covered=%d total=%d, want 5/5", res.Covered, res.Total)
	}
	// Duplicate with zero counts both zero -> uncovered.
	contentZero := `mode: atomic
example.com/mod/a/a.go:1.1,2.10 5 0
example.com/mod/a/a.go:1.1,2.10 5 0
`
	res, err = CheckProfile(writeProfile(t, contentZero), 90)
	if err == nil {
		t.Fatal("0/5 should fail")
	}
	if res.Covered != 0 || res.Total != 5 {
		t.Errorf("covered=%d total=%d, want 0/5", res.Covered, res.Total)
	}
}

func TestMalformedEmptyMissingProfiles(t *testing.T) {
	tests := []struct {
		name    string
		content string
		missing bool
		wantSub string
	}{
		{"missing file", "", true, "read profile"},
		{"empty file", "", false, "is empty"},
		{"whitespace only", "   \n\n", false, "is empty"},
		{"no mode line", "example.com/mod/a/a.go:1.1,2.10 5 1\n", false, "no mode: line"},
		{"empty mode line", "mode: \n", false, "empty mode line"},
		{"mode only no blocks", "mode: atomic\n", false, "contains no blocks"},
		{"malformed block wrong fields", "mode: atomic\nfoo bar\n", false, "malformed block"},
		{"malformed file range", "mode: atomic\nfoo 5 1\n", false, "malformed block"},
		{"malformed missing comma", "mode: atomic\nexample.com/a.go:1.1 5 1\n", false, "malformed block"},
		{"malformed bad positions", "mode: atomic\nexample.com/a.go:1.x,2.1 5 1\n", false, "malformed block"},
		{"malformed nonnumeric stmt", "mode: atomic\nexample.com/a.go:1.1,2.1 five 1\n", false, "malformed block"},
		{"malformed nonnumeric count", "mode: atomic\nexample.com/a.go:1.1,2.1 5 one\n", false, "malformed block"},
		{"malformed negative", "mode: atomic\nexample.com/a.go:1.1,2.1 -5 1\n", false, "malformed block"},
		{"malformed missing colon", "mode: atomic\nexample.com/a.go 5 1\n", false, "malformed block"},
		{"malformed trailing colon", "mode: atomic\nexample.com/a.go: 5 1\n", false, "malformed block"},
		{"malformed no dot in pos", "mode: atomic\nexample.com/a.go:11,22 5 1\n", false, "malformed block"},
		{"malformed empty number", "mode: atomic\nexample.com/a.go:1.,2.1 5 1\n", false, "malformed block"},
		{"malformed zero line", "mode: atomic\nexample.com/a.go:0.1,2.1 5 1\n", false, "malformed block"},
		{"malformed empty stmt", "mode: atomic\nexample.com/a.go:1.1,2.1  1\n", false, "malformed block"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "missing.out")
			if !tc.missing {
				path = writeProfile(t, tc.content)
			}
			_, err := CheckProfile(path, 90)
			if err == nil {
				t.Fatalf("expected error containing %q", tc.wantSub)
			}
			if !strings.Contains(err.Error(), tc.wantSub) {
				t.Errorf("error %q does not contain %q", err.Error(), tc.wantSub)
			}
		})
	}
}

func TestExpectedPackages(t *testing.T) {
	content := `mode: atomic
example.com/mod/a/a.go:1.1,2.10 90 1
example.com/mod/b/b.go:1.1,2.10 10 1
`
	path := writeProfile(t, content)
	if err := CheckExpected(path, []string{"example.com/mod/a", "example.com/mod/b"}); err != nil {
		t.Errorf("both packages present: %v", err)
	}
	err := CheckExpected(path, []string{"example.com/mod/a", "example.com/mod/c"})
	if err == nil {
		t.Fatal("missing package should fail")
	}
	if !strings.Contains(err.Error(), "example.com/mod/c") {
		t.Errorf("error should name missing package: %v", err)
	}
	if strings.Contains(err.Error(), "example.com/mod/a") {
		t.Errorf("error should not name present package: %v", err)
	}
	// Blank lines ignored.
	if err := CheckExpected(path, []string{"", "  ", "example.com/mod/a"}); err != nil {
		t.Errorf("blank expected lines should be ignored: %v", err)
	}
}

func TestRunSuccessAndOutput(t *testing.T) {
	content := `mode: atomic
example.com/mod/a/a.go:1.1,2.10 90 1
example.com/mod/a/a.go:3.1,4.10 10 0
`
	path := writeProfile(t, content)
	expected := writeFile(t, "example.com/mod/a\n")
	var out bytes.Buffer
	if err := Run(path, expected, 90, &out); err != nil {
		t.Fatalf("Run: %v (output: %s)", err, out.String())
	}
	if !strings.Contains(out.String(), "covered=90 total=100 percent=90.00% min=90% result=PASS") {
		t.Errorf("output = %q", out.String())
	}
}

func TestRunFailures(t *testing.T) {
	good := writeProfile(t, "mode: atomic\nexample.com/mod/a/a.go:1.1,2.10 80 1\nexample.com/mod/a/a.go:3.1,4.10 20 0\n")
	expected := writeFile(t, "example.com/mod/a\n")

	var out bytes.Buffer
	if err := Run(good, expected, 90, &out); err == nil {
		t.Fatal("80% should fail")
	}
	if !strings.Contains(out.String(), "covered=80 total=100 percent=80.00%") {
		t.Errorf("failure output should include counts: %q", out.String())
	}

	// Invalid min values.
	for _, min := range []int{0, -1, 101} {
		if err := Run(good, "", min, &out); err == nil {
			t.Errorf("min %d should be rejected", min)
		}
	}
	// Missing expected packages.
	if err := Run(good, writeFile(t, "example.com/mod/missing\n"), 50, &out); err == nil {
		t.Fatal("missing expected package should fail")
	}
	// Missing expected file.
	if err := Run(good, "/nonexistent/packages.txt", 50, &out); err == nil {
		t.Fatal("missing expected file should fail")
	}
	// Missing profile.
	if err := Run("/nonexistent/coverage.out", "", 90, &out); err == nil {
		t.Fatal("missing profile should fail")
	}
}

func TestReadLines(t *testing.T) {
	path := writeFile(t, "a\n\n  b  \nc\n")
	lines, err := ReadLines(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(lines) != 3 || lines[0] != "a" || lines[1] != "b" || lines[2] != "c" {
		t.Errorf("lines = %v", lines)
	}
	if _, err := ReadLines("/nonexistent"); err == nil {
		t.Error("missing file should error")
	}
}

func TestEvaluateZeroStatementsAndExactMath(t *testing.T) {
	res, err := Evaluate(nil, 90)
	if err == nil {
		t.Fatal("zero statements must fail")
	}
	if res.Total != 0 || res.Covered != 0 {
		t.Errorf("res = %+v", res)
	}
	// Exactly 90 with large non-round numbers: 899100/999000 = 90%.
	res, err = Evaluate([]Block{{FileName: "f", NumStmt: 899100, Count: 1}, {FileName: "f", NumStmt: 99900, Count: 0}}, 90)
	if err != nil {
		t.Fatalf("exact 90%% should pass: %v", err)
	}
	if res.Percent != "90.00" {
		t.Errorf("percent = %q", res.Percent)
	}
	// 899099/999000 fails
	res, err = Evaluate([]Block{{FileName: "f", NumStmt: 899099, Count: 1}, {FileName: "f", NumStmt: 99901, Count: 0}}, 90)
	if err == nil {
		t.Fatal("below 90% must fail")
	}
	if res.Percent != "89.99" {
		t.Errorf("percent = %q", res.Percent)
	}
}

func TestParseBlockLineHelpers(t *testing.T) {
	if err := validateBlockLine("a.go:1.1,1.2 1 1"); err != nil {
		t.Errorf("valid block line failed: %v", err)
	}
	for _, bad := range []string{
		"a.go:1.1,1.2 1", "a.go:1.1,1.2 1 1 1", "a.go:1.1,1.2 x 1",
		"a.go:,1.2 1 1", "a.go:1.1, 1 1",
	} {
		if err := validateBlockLine(bad); err == nil {
			t.Errorf("expected error for %q", bad)
		}
	}
	if _, err := parseInt(""); err == nil {
		t.Error("empty number should fail")
	}
	if n, err := parseInt("123"); err != nil || n != 123 {
		t.Errorf("parseInt = %d %v", n, err)
	}
}
