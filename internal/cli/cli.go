// Package cli implements the model-sync command line interface.
package cli

import (
	"flag"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"time"

	"github.com/Ardakilic/openproperties/internal/config"
)

// Exit codes.
const (
	ExitOK    = 0
	ExitError = 1
	ExitUsage = 2
)

// DefaultHealthStaleness is the heartbeat staleness window.
const DefaultHealthStaleness = 5 * time.Minute

// Run executes the CLI and returns the process exit code.
func Run(args []string, stdout, stderr io.Writer, version string) int {
	if len(args) == 0 {
		printUsage(stderr)
		return ExitUsage
	}
	cmd, rest := args[0], args[1:]
	switch cmd {
	case "serve":
		return runServe(rest, stdout, stderr, version)
	case "run":
		return runOnce(rest, stdout, stderr, version)
	case "health":
		return runHealth(rest, stdout, stderr)
	case "version", "--version", "-version":
		_, _ = fmt.Fprintf(stdout, "model-sync %s\n", version)
		return ExitOK
	case "help", "--help", "-h":
		printUsage(stdout)
		return ExitOK
	default:
		_, _ = fmt.Fprintf(stderr, "unknown command %q\n", cmd)
		printUsage(stderr)
		return ExitUsage
	}
}

func printUsage(w io.Writer) {
	_, _ = fmt.Fprintln(w, "Usage: model-sync <command> [flags]")
	_, _ = fmt.Fprintln(w, "  serve   run the scheduler (startup cycle + poll interval)")
	_, _ = fmt.Fprintln(w, "  run     run one sync cycle and exit")
	_, _ = fmt.Fprintln(w, "  health  check the scheduler heartbeat (local only)")
	_, _ = fmt.Fprintln(w, "  version print version")
}

// LoadConfig parses flags and loads validated configuration.
func LoadConfig(fs *flag.FlagSet, configPath string, env config.Getenv) (*config.Config, error) {
	if fs.NArg() > 0 {
		return nil, fmt.Errorf("unexpected arguments: %s", strings.Join(fs.Args(), " "))
	}
	cfg, err := config.LoadFile(configPath, env)
	if err != nil {
		return nil, err
	}
	if cfg.OWUIURL == "" {
		return nil, fmt.Errorf("OWUI_URL is required")
	}
	if cfg.Secret == "" {
		return nil, fmt.Errorf("OWUI_KEY or OWUI_KEY_FILE is required")
	}
	if err := config.ValidateURL(cfg.OWUIURL); err != nil {
		return nil, err
	}
	return cfg, nil
}

// Heartbeat is the scheduler heartbeat stored in <state_dir>/heartbeat.json.
type Heartbeat struct {
	UpdatedAt           int64  `json:"updated_at"`
	PollIntervalSeconds int    `json:"poll_interval_seconds"`
	LastRunStartedAt    *int64 `json:"last_run_started_at"`
	LastRunFinishedAt   *int64 `json:"last_run_finished_at"`
	LastRunStatus       string `json:"last_run_status"`
}

// HeartbeatPath returns the heartbeat file path.
func HeartbeatPath(stateDir string) string {
	return filepath.Join(stateDir, "heartbeat.json")
}

// runServe runs the scheduler until SIGINT/SIGTERM.
func runServe(args []string, stdout, stderr io.Writer, version string) int {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", config.DefaultConfigPath, "path to config.yaml")
	if err := fs.Parse(args); err != nil {
		return ExitUsage
	}
	cfg, err := LoadConfig(fs, *configPath, config.OSEnv)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "error:", err)
		return ExitUsage
	}
	return serveLoopImpl(cfg, stdout, stderr, version)
}

// runOnce executes one sync cycle and exits.
func runOnce(args []string, stdout, stderr io.Writer, version string) int {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", config.DefaultConfigPath, "path to config.yaml")
	if err := fs.Parse(args); err != nil {
		return ExitUsage
	}
	cfg, err := LoadConfig(fs, *configPath, config.OSEnv)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "error:", err)
		return ExitUsage
	}
	return runOnceImplementation(cfg, stdout, stderr, version)
}

// runHealth checks the heartbeat file only; never touches the network.
func runHealth(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("health", flag.ContinueOnError)
	fs.SetOutput(stderr)
	stateDir := fs.String("state-dir", config.DefaultStateDir, "state directory containing heartbeat.json")
	if err := fs.Parse(args); err != nil {
		return ExitUsage
	}
	if fs.NArg() > 0 {
		_, _ = fmt.Fprintf(stderr, "unexpected arguments: %s\n", strings.Join(fs.Args(), " "))
		return ExitUsage
	}
	return healthCheck(*stateDir, time.Now(), stdout, stderr)
}
