//go:build !windows

package auto

import (
	"os/exec"
	"syscall"
	"time"
)

func configureAgentCmd(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = 3 * time.Second
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		// Send SIGTERM first so agents can clean up child shells spawned in new process groups;
		// Go's WaitDelay escalates to SIGKILL automatically if the process does not exit promptly.
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
	}
}
