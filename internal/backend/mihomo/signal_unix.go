//go:build !windows

package mihomo

import (
	"os/exec"
	"syscall"
)

// setProcessGroup puts the core in its own process group so a single signal
// reaches anything it spawned.
func setProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

// terminate asks the whole group to stop. Going through the negative PID is
// what keeps orphaned cores from surviving a onehop crash.
func terminate(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return nil
	}
	if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM); err != nil {
		return cmd.Process.Signal(syscall.SIGTERM)
	}
	return nil
}
