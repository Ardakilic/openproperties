// Package covercheck evaluates an exact unrounded aggregate Go statement
// coverage gate from a Go coverage profile.
package covercheck

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"math/big"
	"os"
	"strings"

	"golang.org/x/tools/cover"
)

// Result holds the computed coverage counts.
type Result struct {
	Covered int
	Total   int
	Percent string
}

// PercentString renders covered/total as a percentage with two decimals,
// rounded down (truncated) so 8999/10000 shows 89.99%.
func PercentString(covered, total int) string {
	if total <= 0 {
		return "0.00"
	}
	// Integer arithmetic: (covered*10000)/total gives hundredths of a percent.
	hundredths := new(big.Int).Mul(big.NewInt(int64(covered)), big.NewInt(10000))
	hundredths.Quo(hundredths, big.NewInt(int64(total)))
	whole := new(big.Int).Quo(hundredths, big.NewInt(100))
	frac := new(big.Int).Mod(hundredths, big.NewInt(100))
	return fmt.Sprintf("%s.%02d", whole.String(), frac.Int64())
}

// CheckProfile parses a coverage profile file and evaluates the minimum
// percentage using exact integer arithmetic.
func CheckProfile(profilePath string, minPercent int) (Result, error) {
	blocks, err := parseBlocks(profilePath)
	if err != nil {
		return Result{}, err
	}
	return Evaluate(blocks, minPercent)
}

// Block is one merged coverage block with its file name.
type Block struct {
	FileName string
	NumStmt  int
	Count    int64
}

// parseBlocks reads the profile, validates its structure and returns merged blocks.
func parseBlocks(profilePath string) ([]Block, error) {
	data, err := os.ReadFile(profilePath)
	if err != nil {
		return nil, fmt.Errorf("read profile %s: %w", profilePath, err)
	}
	return parseBytes(profilePath, data)
}

func parseBytes(name string, data []byte) ([]Block, error) {
	if len(strings.TrimSpace(string(data))) == 0 {
		return nil, fmt.Errorf("profile %s is empty", name)
	}
	lines := strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n")
	foundMode := false
	blockLines := 0
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		if strings.HasPrefix(trimmed, "mode:") {
			trimmed = strings.TrimSpace(strings.TrimPrefix(trimmed, "mode:"))
			if trimmed == "" {
				return nil, fmt.Errorf("profile %s has an empty mode line", name)
			}
			foundMode = true
			continue
		}
		// Validate block shape: "<file>:<start line>.<start col>,<end line>.<end col> <numstmt> <count>"
		if err := validateBlockLine(trimmed); err != nil {
			return nil, fmt.Errorf("profile %s malformed block %q: %w", name, trimmed, err)
		}
		blockLines++
	}
	if !foundMode {
		return nil, fmt.Errorf("profile %s has no mode: line", name)
	}
	if blockLines == 0 {
		return nil, fmt.Errorf("profile %s contains no blocks", name)
	}
	profiles, err := cover.ParseProfilesFromReader(strings.NewReader(string(data)))
	if err != nil {
		return nil, fmt.Errorf("profile %s parse failed: %w", name, err)
	}
	var blocks []Block
	for _, p := range profiles {
		for _, b := range p.Blocks {
			blocks = append(blocks, Block{FileName: p.FileName, NumStmt: b.NumStmt, Count: int64(b.Count)})
		}
	}
	return blocks, nil
}

// validateBlockLine checks that a non-mode line has the expected Go profile shape.
func validateBlockLine(line string) error {
	fields := strings.Fields(line)
	if len(fields) != 3 {
		return errors.New("expected 3 fields")
	}
	rangeSpec := fields[0]
	colon := strings.LastIndex(rangeSpec, ":")
	if colon <= 0 || colon == len(rangeSpec)-1 {
		return errors.New("missing file:range separator")
	}
	rng := rangeSpec[colon+1:]
	comma := strings.Index(rng, ",")
	if comma <= 0 || comma == len(rng)-1 {
		return errors.New("missing range comma")
	}
	start, end := rng[:comma], rng[comma+1:]
	if !isPosPair(start) || !isPosPair(end) {
		return errors.New("invalid range positions")
	}
	if _, err := parseInt(fields[1]); err != nil {
		return fmt.Errorf("invalid statement count: %w", err)
	}
	if _, err := parseInt(fields[2]); err != nil {
		return fmt.Errorf("invalid execution count: %w", err)
	}
	return nil
}

func isPosPair(s string) bool {
	parts := strings.Split(s, ".")
	if len(parts) != 2 {
		return false
	}
	l, err1 := parseInt(parts[0])
	c, err2 := parseInt(parts[1])
	return err1 == nil && err2 == nil && l > 0 && c > 0
}

func parseInt(s string) (int64, error) {
	if s == "" {
		return 0, errors.New("empty number")
	}
	var n int64
	for _, r := range s {
		if r < '0' || r > '9' {
			return 0, fmt.Errorf("invalid number %q", s)
		}
		n = n*10 + int64(r-'0')
	}
	return n, nil
}

// Evaluate sums statement counts and requires total > 0 and
// 100*covered >= min*total using integer arithmetic.
func Evaluate(blocks []Block, minPercent int) (Result, error) {
	total := 0
	covered := 0
	for _, b := range blocks {
		total += b.NumStmt
		if b.Count > 0 {
			covered += b.NumStmt
		}
	}
	res := Result{Covered: covered, Total: total, Percent: PercentString(covered, total)}
	if total <= 0 {
		return res, fmt.Errorf("coverage profile has zero statements (covered=%d total=%d covered=%.2f%%)", covered, total, 0.0)
	}
	// Exact integer comparison avoids rounding.
	lhs := int64(covered) * 100
	rhs := int64(minPercent) * int64(total)
	if lhs < rhs {
		return res, fmt.Errorf("coverage %.2f%% (covered=%d total=%d) is below the required %d%%", float64(covered)*100/float64(total), covered, total, minPercent)
	}
	return res, nil
}

// CheckExpected verifies each expected package appears in the profile.
// A package is present if any profile file name starts with "<importPath>/".
func CheckExpected(profilePath string, expected []string) error {
	profiles, err := cover.ParseProfiles(profilePath)
	if err != nil {
		return fmt.Errorf("parse profile: %w", err)
	}
	files := make([]string, 0, len(profiles))
	for _, p := range profiles {
		files = append(files, p.FileName)
	}
	var missing []string
	for _, pkg := range expected {
		pkg = strings.TrimSpace(pkg)
		if pkg == "" {
			continue
		}
		found := false
		for _, f := range files {
			if strings.HasPrefix(f, pkg+"/") || f == pkg {
				found = true
				break
			}
		}
		if !found {
			missing = append(missing, pkg)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("expected packages missing from coverage profile: %s", strings.Join(missing, ", "))
	}
	return nil
}

// ReadLines reads non-empty trimmed lines from a file.
func ReadLines(path string) ([]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	var out []string
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1024*1024), 1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line != "" {
			out = append(out, line)
		}
	}
	return out, sc.Err()
}

// Run evaluates a coverage profile against expected packages and a minimum,
// writing a human-readable report.
func Run(profilePath, expectedPath string, minPercent int, out io.Writer) error {
	if minPercent <= 0 || minPercent > 100 {
		return fmt.Errorf("invalid minimum coverage %d", minPercent)
	}
	if _, err := parseBlocksChecked(profilePath); err != nil {
		return err
	}
	res, err := CheckProfile(profilePath, minPercent)
	if err != nil {
		_, _ = fmt.Fprintf(out, "covered=%d total=%d percent=%s%%\n", res.Covered, res.Total, res.Percent)
		return err
	}
	if expectedPath != "" {
		expected, err := ReadLines(expectedPath)
		if err != nil {
			return fmt.Errorf("read expected packages %s: %w", expectedPath, err)
		}
		if err := CheckExpected(profilePath, expected); err != nil {
			_, _ = fmt.Fprintf(out, "covered=%d total=%d percent=%s%%\n", res.Covered, res.Total, res.Percent)
			return err
		}
	}
	status := "PASS"
	if res.Total <= 0 || res.Covered*100 < minPercent*res.Total {
		status = "FAIL"
	}
	_, _ = fmt.Fprintf(out, "covered=%d total=%d percent=%s%% min=%d%% result=%s\n", res.Covered, res.Total, res.Percent, minPercent, status)
	return nil
}

// parseBlocksChecked validates the profile structure using the same rules as parseBlocks.
func parseBlocksChecked(profilePath string) ([]Block, error) {
	return parseBlocks(profilePath)
}
