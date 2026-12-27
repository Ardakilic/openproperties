package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"time"
)

// healthCheck reads only the heartbeat file and returns 0 when fresh.
func healthCheck(stateDir string, now time.Time, stdout, stderr io.Writer) int {
	path := HeartbeatPath(stateDir)
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			_, _ = fmt.Fprintf(stderr, "unhealthy: no heartbeat exists at %s\n", path)
		} else {
			_, _ = fmt.Fprintf(stderr, "unhealthy: cannot read heartbeat %s: %v\n", path, err)
		}
		return ExitError
	}
	var hb Heartbeat
	if err := json.Unmarshal(data, &hb); err != nil {
		_, _ = fmt.Fprintf(stderr, "unhealthy: malformed heartbeat %s: %v\n", path, err)
		return ExitError
	}
	if hb.UpdatedAt <= 0 {
		_, _ = fmt.Fprintf(stderr, "unhealthy: heartbeat has no updated_at\n")
		return ExitError
	}
	age := now.Sub(time.Unix(hb.UpdatedAt, 0))
	if age < 0 {
		age = 0
	}
	if age > DefaultHealthStaleness {
		_, _ = fmt.Fprintf(stderr, "unhealthy: heartbeat is stale (age %s, window %s)\n", age.Round(time.Second), DefaultHealthStaleness)
		return ExitError
	}
	_, _ = fmt.Fprintf(stdout, "healthy: heartbeat age %s, last_run_status=%s\n", age.Round(time.Second), hb.LastRunStatus)
	return ExitOK
}
