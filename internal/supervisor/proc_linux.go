//go:build linux

package supervisor

import (
	"os/exec"
	"syscall"
)

type procHandle struct {
	pgid int
}

func configureCommand(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Setpgid:   true,
		Pdeathsig: syscall.SIGTERM,
	}
}

func attachProcess(cmd *exec.Cmd) (*procHandle, error) {
	return &procHandle{pgid: cmd.Process.Pid}, nil
}

func (h *procHandle) terminate() error {
	if h == nil || h.pgid <= 0 {
		return nil
	}
	return syscall.Kill(-h.pgid, syscall.SIGTERM)
}

func (h *procHandle) kill() error {
	if h == nil || h.pgid <= 0 {
		return nil
	}
	return syscall.Kill(-h.pgid, syscall.SIGKILL)
}

func (h *procHandle) close() {}

func isProcessAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	return syscall.Kill(pid, 0) == nil
}
