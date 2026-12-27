package main

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

func TestMainExitCodes(t *testing.T) {
	if os.Getenv("MODEL_SYNC_CMD_HELPER") == "1" {
		// Re-run main with the helper arguments. An empty value means no
		// arguments (not one empty argument).
		args := []string{"model-sync"}
		if raw := os.Getenv("MODEL_SYNC_CMD_ARGS"); raw != "" {
			args = append(args, strings.Split(raw, "\x1f")...)
		}
		os.Args = args
		main()
		return
	}
	tests := []struct {
		name         string
		args         string
		want         int
		wantOutput   []string
		forbidOutput []string
	}{
		{name: "version", args: "version", want: 0, wantOutput: []string{"model-sync "}},
		{name: "help", args: "help", want: 0, wantOutput: []string{"Usage: model-sync"}},
		{
			name: "no args", args: "", want: 2,
			wantOutput:   []string{"Usage: model-sync"},
			forbidOutput: []string{"unknown command", "panic:"},
		},
		{
			name: "unknown", args: "bogus", want: 2,
			wantOutput:   []string{"unknown command", "Usage: model-sync"},
			forbidOutput: []string{"panic:"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cmd := exec.Command(os.Args[0], "-test.run=^TestMainExitCodes$")
			cmd.Env = append(os.Environ(), "MODEL_SYNC_CMD_HELPER=1", "MODEL_SYNC_CMD_ARGS="+tc.args)
			out, err := cmd.CombinedOutput()
			got := 0
			if err != nil {
				if ee, ok := err.(*exec.ExitError); ok {
					got = ee.ExitCode()
				} else {
					t.Fatalf("run helper: %v", err)
				}
			}
			if got != tc.want {
				t.Errorf("exit code = %d, want %d (output: %s)", got, tc.want, out)
			}
			text := string(out)
			for _, want := range tc.wantOutput {
				if !strings.Contains(text, want) {
					t.Errorf("output %q does not contain %q", text, want)
				}
			}
			for _, forbid := range tc.forbidOutput {
				if strings.Contains(text, forbid) {
					t.Errorf("output %q must not contain %q", text, forbid)
				}
			}
		})
	}
}
