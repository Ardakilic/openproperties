package tests

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestCoverageGuard(t *testing.T) {
	script := filepath.Join(repoRoot(t), "scripts", "ci", "coverage-guard.sh")
	dir := t.TempDir()
	write := func(name, content string) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}

	tests := []struct {
		name    string
		profile string
		wantErr bool
	}{
		{"empty", write("empty.out", ""), true},
		{"mode-only", write("mode.out", "mode: atomic\n"), true},
		{"zero-statement", write("zero.out", "mode: atomic\nexample.com/mod/a/a.go:3.22,3.32 0 1\n"), true},
		{"missing", filepath.Join(dir, "missing.out"), true},
		{"duplicate-ranges", write("dup.out", "mode: atomic\nexample.com/mod/a/a.go:3.22,3.32 5 1\nexample.com/mod/a/a.go:3.22,3.32 5 0\n"), false},
		{"ninety-percent", write("90.out", "mode: atomic\nexample.com/mod/a/a.go:1.1,2.2 10 10\n"), false},
		{"89.9-percent", write("89.9.out", "mode: atomic\nexample.com/mod/a/a.go:1.1,2.2 10 9\nexample.com/mod/a/b.go:1.1,2.2 1000 899\n"), false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cmd := exec.Command("bash", script, tc.profile)
			out, err := cmd.CombinedOutput()
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected failure, got success: %s", out)
				}
				if !strings.Contains(string(out), tc.profile) {
					t.Errorf("error output should name profile %s, got %s", tc.profile, out)
				}
				return
			}
			if err != nil {
				t.Fatalf("expected success, got %v: %s", err, out)
			}
		})
	}
}
