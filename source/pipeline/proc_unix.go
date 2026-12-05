//go:build !windows

package pipeline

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
		// Send SIGTERM first to the process group so agents can clean up child shells;
		// Go's WaitDelay escalates to SIGKILL automatically if the process does not exit promptly.
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
	}
}

// watchFastShutdown enforces a bounded shutdown window (<= fastDelay) when ctx is cancelled
// manually (e.g. Pipeline Off, Clear, or Close) rather than via watchdog timeout
// (context.DeadlineExceeded / errIdleStall), preserving the full WaitDelay window for timeouts.
func watchFastShutdown(ctx context.Context, cmd *exec.Cmd, fastDelay time.Duration) func() {
	if ctx == nil || cmd == nil || cmd.Process == nil || ctx.Done() == nil {
		return func() {}
	}
	if fastDelay <= 0 {
		fastDelay = DefaultManualGraceDelay
	}
	// Trigger SIGKILL slightly ahead of fastDelay so process reaping finishes within fastDelay.
	killAfter := fastDelay
	if killAfter > 500*time.Millisecond {
		killAfter -= 200 * time.Millisecond
	} else if killAfter > 40*time.Millisecond {
		killAfter /= 2
	}
	if cmd.WaitDelay > 0 && killAfter >= cmd.WaitDelay {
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
		timer := time.NewTimer(killAfter)
		defer timer.Stop()
		select {
		case <-done:
			return
		case <-timer.C:
		}
		// Escalate to SIGKILL on the process group and process if still alive past killAfter.
		_ = syscall.Kill(-pid, syscall.SIGKILL)
		_ = cmd.Process.Kill()
	}()

	return stop
}
