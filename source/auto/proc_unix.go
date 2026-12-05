//go:build !windows

package auto

import (
	"context"
	"errors"
	"os/exec"
	"sync"
	"syscall"
	"time"
)

func normalizeGraceDelay(graceDelay time.Duration) time.Duration {
	if graceDelay <= 0 {
		return DefaultTimeoutGraceDelay
	}
	return graceDelay
}

func configureAgentCmd(cmd *exec.Cmd, graceDelay time.Duration) {
	graceDelay = normalizeGraceDelay(graceDelay)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = graceDelay
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		// Send SIGTERM first so agents can clean up child shells spawned in new process groups;
		// Go's WaitDelay escalates to SIGKILL automatically if the process does not exit promptly.
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
	}
}

// watchFastShutdown enforces a bounded shutdown window (<= fastDelay) when ctx is cancelled
// manually (context.Canceled, e.g. Line OFF or TUI exit) rather than via watchdog timeout
// (context.DeadlineExceeded), preserving the full graceful WaitDelay window for timeouts.
func watchFastShutdown(ctx context.Context, cmd *exec.Cmd, fastDelay time.Duration) func() {
	if ctx == nil || cmd == nil || cmd.Process == nil || ctx.Done() == nil {
		return func() {}
	}
	if fastDelay <= 0 {
		fastDelay = DefaultManualGraceDelay
	}
	if cmd.WaitDelay > 0 && fastDelay >= cmd.WaitDelay {
		return func() {}
	}

	pid := cmd.Process.Pid
	done := make(chan struct{})
	var once sync.Once
	stop := func() {
		once.Do(func() { close(done) })
	}

	go func() {
		select {
		case <-done:
			return
		case <-ctx.Done():
		}
		if errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(context.Cause(ctx), errIdleStall) {
			return
		}
		timer := time.NewTimer(fastDelay)
		defer timer.Stop()
		select {
		case <-done:
			return
		case <-timer.C:
		}
		// Escalate to SIGKILL on the process and its process group if still alive past fastDelay.
		if err := cmd.Process.Kill(); err == nil {
			_ = syscall.Kill(-pid, syscall.SIGKILL)
		}
	}()

	return stop
}
