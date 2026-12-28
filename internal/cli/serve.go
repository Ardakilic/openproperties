package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os/signal"
	"syscall"

	"github.com/Ardakilic/openproperties/internal/catalog"
	"github.com/Ardakilic/openproperties/internal/config"
	"github.com/Ardakilic/openproperties/internal/owui"
	"github.com/Ardakilic/openproperties/internal/reconcile"
	"github.com/Ardakilic/openproperties/internal/scheduler"
	"github.com/Ardakilic/openproperties/internal/store"
)

func parseLogLevel(level string) slog.Level {
	switch level {
	case "debug":
		return slog.LevelDebug
	case "warn":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}

func newLogger(w io.Writer, level slog.Level, format string) *slog.Logger {
	opts := &slog.HandlerOptions{Level: level}
	if format == "json" {
		return slog.New(slog.NewJSONHandler(w, opts))
	}
	return slog.New(slog.NewTextHandler(w, opts))
}

// engineFromConfig builds the engine and opens the store.
func engineFromConfig(cfg *config.Config, logger *slog.Logger) (*reconcile.Engine, *store.Store, error) {
	client, err := owui.New(cfg.OWUIURL, cfg.Secret)
	if err != nil {
		return nil, nil, err
	}
	st, err := store.Open(cfg.StateDir)
	if err != nil {
		return nil, nil, err
	}
	cat, err := catalog.New(catalog.Options{
		StateDir: cfg.StateDir,
		TTL:      cfg.CatalogTTL.Duration,
	})
	if err != nil {
		_ = st.Close()
		return nil, nil, err
	}
	conns := make(map[string]reconcile.ConnectionConfig, len(cfg.Connections))
	for key, c := range cfg.Connections {
		conns[key] = reconcile.ConnectionConfig{Prefix: c.Prefix, Catalog: c.Catalog, Adapter: c.Adapter, APIType: c.APIType}
	}
	eng := &reconcile.Engine{
		Client:  client,
		Catalog: cat,
		Store:   st,
		Opts: reconcile.EngineOptions{
			Instance:             cfg.Instance,
			Mode:                 string(cfg.Mode),
			Connections:          conns,
			ExtraListConnections: cfg.ExtraListConnections,
			ApplyAllowlist:       cfg.ApplyAllowlist,
			MaxWritesPerRun:      cfg.MaxWritesPerRun,
			NewModelAccessGrants: cfg.NewModelAccessGrants,
			Features: reconcile.Features{
				ReasoningControls:            cfg.Features.ReasoningControls,
				ContextDescriptionIfEmpty:    cfg.Features.ContextDescriptionIfEmpty,
				ContextHelpOnManagedControls: cfg.Features.ContextHelpOnManagedControls,
				RequireNativeContextDisplay:  cfg.Features.RequireNativeContextDisplay,
				ManageVision:                 cfg.Features.ManageVision,
				ManageCompaction:             cfg.Features.ManageCompaction,
				ReplyReserve:                 cfg.ReplyReserve,
				SafetyMargin:                 cfg.SafetyMargin,
				CompactionGlobalCap:          cfg.CompactionGlobalCap,
			},
			Logger: logger,
		},
	}
	return eng, st, nil
}

// runOnceImplementation executes one cycle and returns an exit code.
func runOnceImplementation(cfg *config.Config, stdout, stderr io.Writer, version string) int {
	logger := newLogger(stdout, parseLogLevel(cfg.LogLevel), cfg.LogFormat)
	logger.Info("model-sync run", "version", version, "mode", string(cfg.Mode), "instance", cfg.Instance)
	eng, st, err := engineFromConfig(cfg, logger)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "error:", err)
		return ExitError
	}
	defer func() { _ = st.Close() }()
	ctx := context.Background()
	res := eng.Run(ctx)
	if res.ExitError {
		_, _ = fmt.Fprintln(stderr, "error:", res.ExitReason)
		return ExitError
	}
	if res.ExitPermission {
		_, _ = fmt.Fprintln(stderr, "error: permission denied by Open WebUI")
		return ExitError
	}
	logger.Info("run completed", "summary", res.Summary.String())
	return ExitOK
}

// serveLoopImpl runs the scheduler until SIGINT/SIGTERM.
func serveLoopImpl(cfg *config.Config, stdout, stderr io.Writer, version string) int {
	logger := newLogger(stdout, parseLogLevel(cfg.LogLevel), cfg.LogFormat)
	logger.Info("model-sync serve", "version", version, "mode", string(cfg.Mode), "instance", cfg.Instance,
		"poll_interval", cfg.PollInterval.String())
	eng, st, err := engineFromConfig(cfg, logger)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "error:", err)
		return ExitError
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	sched, err := scheduler.New(scheduler.Options{
		StateDir:     cfg.StateDir,
		PollInterval: cfg.PollInterval.Duration,
		Logger:       logger,
		Cycle: func(ctx context.Context) (string, error) {
			res := eng.Run(ctx)
			if ctx.Err() != nil {
				return "canceled", nil
			}
			if res.ExitError {
				logger.Warn("cycle had errors", "reason", res.ExitReason)
				return "error", errors.New(res.ExitReason)
			}
			if res.ExitPermission {
				logger.Warn("cycle permission denied")
				return "error", errors.New("permission denied")
			}
			if res.Summary.Conflicted > 0 || res.Summary.Failed > 0 {
				return "completed-with-issues", nil
			}
			return "completed", nil
		},
	})
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "error:", err)
		return ExitError
	}
	if err := sched.Run(ctx); err != nil {
		_, _ = fmt.Fprintln(stderr, "error:", err)
		_ = st.Close()
		return ExitError
	}
	logger.Info("model-sync stopped", "runs", sched.Runs(), "coalesced", sched.CoalescedCount())
	if err := st.Close(); err != nil {
		_, _ = fmt.Fprintln(stderr, "error closing store:", err)
		return ExitError
	}
	return ExitOK
}
