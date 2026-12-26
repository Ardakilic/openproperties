package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestCovercheckMain(t *testing.T) {
	if os.Getenv("COVERCHECK_CMD_HELPER") == "1" {
		args := strings.Split(os.Getenv("COVERCHECK_CMD_ARGS"), "\x1f")
		os.Args = append([]string{"covercheck"}, args...)
		main()
		return
	}
	dir := t.TempDir()
	profile := filepath.Join(dir, "coverage.out")
	if err := os.WriteFile(profile, []byte("mode: atomic\nexample.com/mod/a/a.go:1.1,2.10 5 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name string
		args []string
		want int
	}{
		{"pass", []string{"--profile", profile, "--min", "90"}, 0},
		{"fail threshold", []string{"--profile", profile, "--min", "101"}, 1},
		{"missing profile", []string{"--profile", filepath.Join(dir, "missing.out")}, 1},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cmd := exec.Command(os.Args[0], "-test.run=^TestCovercheckMain$")
			cmd.Env = append(os.Environ(), "COVERCHECK_CMD_HELPER=1", "COVERCHECK_CMD_ARGS="+strings.Join(tc.args, "\x1f"))
			err := cmd.Run()
			got := 0
			if err != nil {
				if ee, ok := err.(*exec.ExitError); ok {
					got = ee.ExitCode()
				} else {
					t.Fatalf("run helper: %v", err)
				}
			}
			if got != tc.want {
				t.Errorf("exit code = %d, want %d", got, tc.want)
			}
		})
	}
}
