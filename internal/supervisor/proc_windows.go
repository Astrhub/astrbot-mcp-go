//go:build windows

package supervisor

import (
	"fmt"
	"os/exec"
	"unsafe"

	"golang.org/x/sys/windows"
)

type procHandle struct {
	job windows.Handle
	pid int
}

func configureCommand(cmd *exec.Cmd) {
	cmd.SysProcAttr = &windows.SysProcAttr{
		CreationFlags: windows.CREATE_NEW_PROCESS_GROUP,
	}
}

func attachProcess(cmd *exec.Cmd) (*procHandle, error) {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return &procHandle{pid: cmd.Process.Pid}, nil
	}
	var info windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	_, err = windows.SetInformationJobObject(
		job,
		windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)),
		uint32(unsafe.Sizeof(info)),
	)
	if err != nil {
		windows.CloseHandle(job)
		return &procHandle{pid: cmd.Process.Pid}, nil
	}

	proc, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(cmd.Process.Pid))
	if err != nil {
		windows.CloseHandle(job)
		return nil, fmt.Errorf("open child process for job assignment: %w", err)
	}
	defer windows.CloseHandle(proc)

	if err := windows.AssignProcessToJobObject(job, proc); err != nil {
		windows.CloseHandle(job)
		return &procHandle{pid: cmd.Process.Pid}, nil
	}
	return &procHandle{job: job, pid: cmd.Process.Pid}, nil
}

func (h *procHandle) terminate() error {
	return h.kill()
}

func (h *procHandle) kill() error {
	if h == nil {
		return nil
	}
	if h.job != 0 {
		return windows.TerminateJobObject(h.job, 1)
	}
	if h.pid > 0 {
		proc, err := windows.OpenProcess(windows.PROCESS_TERMINATE, false, uint32(h.pid))
		if err != nil {
			return err
		}
		defer windows.CloseHandle(proc)
		return windows.TerminateProcess(proc, 1)
	}
	return nil
}

func (h *procHandle) close() {
	if h != nil && h.job != 0 {
		windows.CloseHandle(h.job)
		h.job = 0
	}
}

func isProcessAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return false
	}
	defer windows.CloseHandle(h)
	var code uint32
	if err := windows.GetExitCodeProcess(h, &code); err != nil {
		return false
	}
	return code == 259 // STILL_ACTIVE
}
