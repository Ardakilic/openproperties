// Package scheduler owns the timer loop, run coalescing, heartbeat and
// graceful shutdown for the worker.
package scheduler

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"
)

// Heartbeat is the scheduler liveness file.
type Heartbeat struct {
	UpdatedAt           int64  `json:"updated_at"`
	PollIntervalSeconds int    `json:"poll_interval_seconds"`
	LastRunStartedAt    *int64 `json:"last_run_started_at"`
	LastRunFinishedAt   *int64 `json:"last_run_finished_at"`
	LastRunStatus       string `json:"last_run_status"`
}

// HeartbeatFile is the heartbeat file name in the state directory.
const HeartbeatFile = "heartbeat.json"

// HeartbeatInterval is how often the heartbeat is refreshed while alive.
const HeartbeatInterval = 60 * time.Second

// CycleFunc runs one sync cycle and returns a status string and error.
type CycleFunc func(ctx context.Context) (status string, err error)

// Options configures a Scheduler.
type Options struct {
	StateDir     string
	PollInterval time.Duration
	Cycle        CycleFunc
	Logger       *slog.Logger
	Now          func() time.Time
	// HeartbeatEvery overrides the heartbeat refresh interval (tests).
	HeartbeatEvery time.Duration
}

// Scheduler runs cycles at startup and then one PollInterval after each
// completion. Overlapping triggers are coalesced, never run concurrently.
type Scheduler struct {
	opts Options

	mu           sync.Mutex
	hb           Heartbeat
	lastStarted  *int64
	lastFinished *int64
	lastStatus   string

	running   atomic.Bool
	coalesced atomic.Int64
	runs      atomic.Int64
}

// New creates a Scheduler.
func New(opts Options) (*Scheduler, error) {
	if opts.StateDir == "" {
		return nil, fmt.Errorf("scheduler: state dir is required")
	}
	if opts.PollInterval <= 0 {
		return nil, fmt.Errorf("scheduler: poll interval must be positive")
	}
	if opts.Cycle == nil {
		return nil, fmt.Errorf("scheduler: cycle function is required")
	}
	if opts.Logger == nil {
		opts.Logger = slog.New(slog.DiscardHandler)
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.HeartbeatEvery <= 0 {
		opts.HeartbeatEvery = HeartbeatInterval
	}
	return &Scheduler{
		opts:       opts,
		hb:         Heartbeat{PollIntervalSeconds: int(opts.PollInterval.Seconds()), LastRunStatus: "starting"},
		lastStatus: "starting",
	}, nil
}

// WriteHeartbeat writes the heartbeat atomically.
func WriteHeartbeat(stateDir string, hb Heartbeat) error {
	if err := os.MkdirAll(stateDir, 0o755); err != nil {
		return err
	}
	path := filepath.Join(stateDir, HeartbeatFile)
	data, err := json.MarshalIndent(hb, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	tmp, err := os.CreateTemp(stateDir, ".hb-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Chmod(0o644); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}

func (s *Scheduler) writeHeartbeat(now time.Time) {
	s.mu.Lock()
	hb := Heartbeat{
		UpdatedAt:           now.Unix(),
		PollIntervalSeconds: int(s.opts.PollInterval.Seconds()),
		LastRunStartedAt:    s.lastStarted,
		LastRunFinishedAt:   s.lastFinished,
		LastRunStatus:       s.lastStatus,
	}
	s.hb = hb
	s.mu.Unlock()
	if err := WriteHeartbeat(s.opts.StateDir, hb); err != nil {
		s.opts.Logger.Warn("heartbeat write failed", "error", err)
	}
}

// Heartbeat returns the last written heartbeat.
func (s *Scheduler) Heartbeat() Heartbeat {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.hb
}

// CoalescedCount returns how many triggers were coalesced while a cycle ran.
func (s *Scheduler) CoalescedCount() int64 { return s.coalesced.Load() }

// Runs returns how many cycles ran.
func (s *Scheduler) Runs() int64 { return s.runs.Load() }

// Trigger starts a cycle if one is not already running; if one is running the
// trigger is coalesced and counted. Returns true if a cycle was started.
func (s *Scheduler) Trigger(ctx context.Context) bool {
	if !s.running.CompareAndSwap(false, true) {
		s.coalesced.Add(1)
		s.opts.Logger.Info("cycle trigger coalesced", "coalesced", s.coalesced.Load())
		return false
	}
	defer s.running.Store(false)
	s.runCycle(ctx)
	return true
}

// Run executes a cycle immediately and then one cycle per PollInterval after
// each completion, until ctx is canceled. It always returns nil on graceful
// cancellation.
func (s *Scheduler) Run(ctx context.Context) error {
	log := s.opts.Logger
	// Write the heartbeat at startup so health becomes green quickly.
	s.writeHeartbeat(s.opts.Now())

	// Heartbeat refresher while alive (independent of cycle duration).
	hbCtx, hbCancel := context.WithCancel(ctx)
	var hbWG sync.WaitGroup
	hbWG.Add(1)
	go func() {
		defer hbWG.Done()
		ticker := time.NewTicker(s.opts.HeartbeatEvery)
		defer ticker.Stop()
		for {
			select {
			case <-hbCtx.Done():
				return
			case <-ticker.C:
				s.writeHeartbeat(s.opts.Now())
			}
		}
	}()
	defer func() {
		hbCancel()
		hbWG.Wait()
	}()

	if ctx.Err() == nil {
		s.Trigger(ctx)
	}
	timer := time.NewTimer(s.opts.PollInterval)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			log.Info("scheduler stopping", "reason", ctx.Err().Error())
			return nil
		case <-timer.C:
			if ctx.Err() != nil {
				return nil
			}
			s.Trigger(ctx)
			if ctx.Err() != nil {
				log.Info("scheduler stopping after cycle", "reason", ctx.Err().Error())
				return nil
			}
			timer.Reset(s.opts.PollInterval)
		}
	}
}

// runCycle executes one cycle, updating heartbeat and status. Callers must
// hold the running flag via Trigger.
func (s *Scheduler) runCycle(ctx context.Context) {
	start := s.opts.Now()
	startUnix := start.Unix()
	s.mu.Lock()
	s.lastStarted = &startUnix
	s.lastStatus = "running"
	s.mu.Unlock()
	s.writeHeartbeat(start)

	status, err := s.opts.Cycle(ctx)
	end := s.opts.Now()
	endUnix := end.Unix()
	if err != nil {
		status = "error"
	}
	if ctx.Err() != nil && status == "error" {
		status = "canceled"
	}
	if status == "" {
		if err != nil {
			status = "error"
		} else {
			status = "ok"
		}
	}
	s.mu.Lock()
	s.lastFinished = &endUnix
	s.lastStatus = status
	s.mu.Unlock()
	s.runs.Add(1)
	s.writeHeartbeat(end)
	if err != nil {
		s.opts.Logger.Warn("cycle failed", "error", err, "status", status)
	} else {
		s.opts.Logger.Info("cycle finished", "status", status)
	}
}
