package scheduler

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

func TestNewValidation(t *testing.T) {
	if _, err := New(Options{Cycle: func(context.Context) (string, error) { return "", nil }, PollInterval: time.Second}); err == nil {
		t.Error("expected state dir error")
	}
	if _, err := New(Options{StateDir: t.TempDir(), PollInterval: 0, Cycle: func(context.Context) (string, error) { return "", nil }}); err == nil {
		t.Error("expected poll interval error")
	}
	if _, err := New(Options{StateDir: t.TempDir(), PollInterval: time.Second}); err == nil {
		t.Error("expected cycle error")
	}
	s, err := New(Options{StateDir: t.TempDir(), PollInterval: time.Second, Cycle: func(context.Context) (string, error) { return "", nil }})
	if err != nil {
		t.Fatal(err)
	}
	if s.Heartbeat().LastRunStatus != "starting" {
		t.Errorf("initial status = %q", s.Heartbeat().LastRunStatus)
	}
}

func TestStartupRunAndTicks(t *testing.T) {
	dir := t.TempDir()
	var runs atomic.Int32
	done := make(chan struct{}, 10)
	s, err := New(Options{
		StateDir:     dir,
		PollInterval: 20 * time.Millisecond,
		Cycle: func(ctx context.Context) (string, error) {
			runs.Add(1)
			select {
			case done <- struct{}{}:
			default:
			}
			return "ok", nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	errCh := make(chan error, 1)
	go func() { errCh <- s.Run(ctx) }()
	// Wait for 3 runs (startup + 2 ticks).
	deadline := time.After(2 * time.Second)
	for runs.Load() < 3 {
		select {
		case <-deadline:
			t.Fatalf("expected 3 runs, got %d", runs.Load())
		case <-time.After(5 * time.Millisecond):
		}
	}
	cancel()
	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("Run returned error: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not stop promptly after cancel")
	}
	// Heartbeat file exists and is fresh.
	hb := readHeartbeat(t, dir)
	if hb.UpdatedAt == 0 {
		t.Error("heartbeat updated_at should be set")
	}
	if hb.LastRunStatus != "ok" {
		t.Errorf("heartbeat status = %q", hb.LastRunStatus)
	}
	if hb.LastRunStartedAt == nil || hb.LastRunFinishedAt == nil {
		t.Errorf("heartbeat run times missing: %+v", hb)
	}
}

func TestSlowCycleCoalesces(t *testing.T) {
	dir := t.TempDir()
	var active atomic.Int32
	var maxActive atomic.Int32
	release := make(chan struct{})
	started := make(chan struct{}, 10)
	var runs atomic.Int32
	s, err := New(Options{
		StateDir:     dir,
		PollInterval: 10 * time.Millisecond,
		Cycle: func(ctx context.Context) (string, error) {
			n := active.Add(1)
			if n > maxActive.Load() {
				maxActive.Store(n)
			}
			runs.Add(1)
			select {
			case started <- struct{}{}:
			default:
			}
			<-release
			active.Add(-1)
			return "ok", nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- s.Run(ctx) }()
	// Wait for startup cycle to start.
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("startup cycle did not start")
	}
	// Trigger while running several times: all must coalesce.
	for i := 0; i < 3; i++ {
		if s.Trigger(ctx) {
			t.Error("Trigger during a running cycle should coalesce")
		}
	}
	// Wait past poll interval: tick must coalesce while cycle is still running.
	time.Sleep(40 * time.Millisecond)
	if s.CoalescedCount() < 3 {
		t.Errorf("coalesced = %d, want >= 3", s.CoalescedCount())
	}
	if maxActive.Load() != 1 {
		t.Errorf("cycles overlapped: maxActive = %d", maxActive.Load())
	}
	if runs.Load() != 1 {
		t.Errorf("expected only one cycle while blocked, got %d", runs.Load())
	}
	close(release)
	// Wait for a second run after release.
	deadline := time.After(2 * time.Second)
	for runs.Load() < 2 {
		select {
		case <-deadline:
			t.Fatalf("expected second run, got %d", runs.Load())
		case <-time.After(5 * time.Millisecond):
		}
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run returned error: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not stop promptly")
	}
}

func TestShutdownPromptBetweenCycles(t *testing.T) {
	dir := t.TempDir()
	s, err := New(Options{
		StateDir:     dir,
		PollInterval: time.Hour,
		Cycle:        func(ctx context.Context) (string, error) { return "ok", nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.Run(ctx) }()
	// Wait for startup cycle to finish via heartbeat.
	deadline := time.After(2 * time.Second)
	for {
		select {
		case <-deadline:
			t.Fatal("startup cycle did not finish")
		default:
		}
		if s.Runs() >= 1 {
			break
		}
		time.Sleep(2 * time.Millisecond)
	}
	start := time.Now()
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run returned error: %v", err)
		}
		if time.Since(start) > 500*time.Millisecond {
			t.Errorf("shutdown took %v", time.Since(start))
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not stop")
	}
}

func TestUpstreamFailureDoesNotBreakHeartbeat(t *testing.T) {
	dir := t.TempDir()
	var calls atomic.Int32
	s, err := New(Options{
		StateDir:     dir,
		PollInterval: time.Hour,
		Cycle: func(ctx context.Context) (string, error) {
			calls.Add(1)
			return "", context.DeadlineExceeded
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- s.Run(ctx) }()
	deadline := time.After(2 * time.Second)
	for calls.Load() < 1 {
		select {
		case <-deadline:
			t.Fatal("cycle did not run")
		case <-time.After(2 * time.Millisecond):
		}
	}
	time.Sleep(20 * time.Millisecond)
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Run returned error: %v", err)
	}
	hb := readHeartbeat(t, dir)
	if hb.LastRunStatus != "error" {
		t.Errorf("heartbeat status = %q", hb.LastRunStatus)
	}
	if hb.UpdatedAt == 0 {
		t.Error("heartbeat should remain written")
	}
	if s.Heartbeat().LastRunStatus != "error" {
		t.Errorf("in-memory status = %q", s.Heartbeat().LastRunStatus)
	}
}

func TestHeartbeatRefreshesWhileIdle(t *testing.T) {
	dir := t.TempDir()
	var nowUnix atomic.Int64
	nowUnix.Store(1_800_000_000)
	s, err := New(Options{
		StateDir:       dir,
		PollInterval:   time.Hour,
		HeartbeatEvery: 10 * time.Millisecond,
		Now:            func() time.Time { return time.Unix(nowUnix.Load(), 0) },
		Cycle:          func(ctx context.Context) (string, error) { return "ok", nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- s.Run(ctx) }()
	deadline := time.After(2 * time.Second)
	for s.Runs() < 1 {
		select {
		case <-deadline:
			t.Fatal("cycle did not run")
		case <-time.After(2 * time.Millisecond):
		}
	}
	nowUnix.Store(1_800_000_060)
	deadline = time.After(2 * time.Second)
	for s.Heartbeat().UpdatedAt != 1_800_000_060 {
		select {
		case <-deadline:
			t.Fatalf("heartbeat not refreshed: %+v", s.Heartbeat())
		case <-time.After(2 * time.Millisecond):
		}
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Run returned error: %v", err)
	}
}

func TestWriteHeartbeatErrorsAndFields(t *testing.T) {
	dir := t.TempDir()
	hb := Heartbeat{UpdatedAt: 123, PollIntervalSeconds: 3600, LastRunStatus: "ok"}
	if err := WriteHeartbeat(dir, hb); err != nil {
		t.Fatalf("WriteHeartbeat: %v", err)
	}
	got := readHeartbeat(t, dir)
	if got.UpdatedAt != 123 || got.PollIntervalSeconds != 3600 || got.LastRunStatus != "ok" {
		t.Errorf("heartbeat = %+v", got)
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if filepath.Ext(e.Name()) != ".json" {
			t.Errorf("unexpected file %s", e.Name())
		}
	}
	// Target path is a file, not a directory -> error.
	badDir := filepath.Join(dir, "file")
	_ = os.WriteFile(badDir, []byte("x"), 0o644)
	if err := WriteHeartbeat(badDir, hb); err == nil {
		t.Error("expected error when state dir is a file")
	}
}

func TestStatusDefaultsWhenCycleReturnsEmpty(t *testing.T) {
	dir := t.TempDir()
	s, err := New(Options{
		StateDir:     dir,
		PollInterval: time.Hour,
		Cycle:        func(ctx context.Context) (string, error) { return "", nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	if !s.Trigger(context.Background()) {
		t.Fatal("Trigger should run")
	}
	if s.Heartbeat().LastRunStatus != "ok" {
		t.Errorf("status = %q", s.Heartbeat().LastRunStatus)
	}
}

func TestCanceledCycleStatus(t *testing.T) {
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	s, err := New(Options{
		StateDir:     dir,
		PollInterval: time.Hour,
		Cycle: func(ctx context.Context) (string, error) {
			cancel()
			return "", ctx.Err()
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	s.Trigger(ctx)
	if s.Heartbeat().LastRunStatus != "canceled" {
		t.Errorf("status = %q", s.Heartbeat().LastRunStatus)
	}
}

func readHeartbeat(t *testing.T, dir string) Heartbeat {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, HeartbeatFile))
	if err != nil {
		t.Fatalf("read heartbeat: %v", err)
	}
	var hb Heartbeat
	if err := json.Unmarshal(b, &hb); err != nil {
		t.Fatalf("decode heartbeat: %v", err)
	}
	return hb
}
