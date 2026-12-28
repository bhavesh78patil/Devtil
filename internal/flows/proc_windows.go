package flows

import (
	"context"
	"os/exec"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// runGroup runs a command in a job of its own, so stopping it also stops what
// it started, and nothing else. The job ends with Devtil.
func runGroup(ctx context.Context, cmd *exec.Cmd) error {
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	cmd.WaitDelay = 3 * time.Second
	if err := ctx.Err(); err != nil {
		return err
	}
	job, jerr := windows.CreateJobObject(nil, nil)
	if jerr == nil {
		defer windows.CloseHandle(job)
		info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}
		info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
		_, jerr = windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info)))
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	if jerr == nil {
		if h, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(cmd.Process.Pid)); err == nil {
			jerr = windows.AssignProcessToJobObject(job, h)
			windows.CloseHandle(h)
		} else {
			jerr = err
		}
	}
	done := make(chan struct{})
	go func() {
		select {
		case <-done:
		case <-ctx.Done():
			if jerr != nil || windows.TerminateJobObject(job, 1) != nil {
				cmd.Process.Kill()
			}
		}
	}()
	err := cmd.Wait()
	close(done)
	return err
}

// lockFile opens a file nobody else can open until this process ends.
func lockFile(p string) (func(), bool) {
	name, err := windows.UTF16PtrFromString(p)
	if err != nil {
		return nil, false
	}
	h, err := windows.CreateFile(name, windows.GENERIC_WRITE, 0, nil, windows.OPEN_ALWAYS, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return nil, false
	}
	return func() { windows.CloseHandle(h) }, true
}
