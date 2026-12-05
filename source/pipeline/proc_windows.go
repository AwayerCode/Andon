//go:build windows

package pipeline

import (
	"context"
	"os/exec"
	"strconv"
	"time"
)

func normalizeGraceDelay(graceDelay time.Duration) time.Duration {
	if graceDelay <= 0 {
		return DefaultTimeoutGraceDelay
	}
	return graceDelay
}

func configureAgentCmd(cmd *exec.Cmd, graceDelay time.Duration) {
	cmd.WaitDelay = normalizeGraceDelay(graceDelay)
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		_ = exec.Command("taskkill", "/T", "/F", "/PID", strconv.Itoa(cmd.Process.Pid)).Run()
		return cmd.Process.Kill()
	}
}

func watchFastShutdown(_ context.Context, _ *exec.Cmd, _ time.Duration) func() {
	return func() {}
}
