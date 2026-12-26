package main

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

func TestMainExitCodes(t *testing.T) {
	if os.Getenv("MODEL_SYNC_CMD_HELPER") == "1" {
		// Re-run main with the helper arguments.
		args := strings.Split(os.Getenv("MODEL_SYNC_CMD_ARGS"), "\x1f")
		os.Args = append([]string{"model-sync"}, args...)
		main()
		return
	}
	tests := []struct {
		name string
		args string
		want int
	}{
		{"version", "version", 0},
		{"help", "help", 0},
		{"no args", "", 2},
		{"unknown", "bogus", 2},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cmd := exec.Command(os.Args[0], "-test.run=^TestMainExitCodes$")
			cmd.Env = append(os.Environ(), "MODEL_SYNC_CMD_HELPER=1", "MODEL_SYNC_CMD_ARGS="+tc.args)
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
