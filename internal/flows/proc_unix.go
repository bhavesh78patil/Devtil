//go:build !windows

package flows

import (
	"context"
	"os"
	"os/exec"
	"syscall"
	"time"
)

// runGroup runs a command in a process group of its own, so stopping it also
// stops what it started, and nothing else.
func runGroup(ctx context.Context, cmd *exec.Cmd) error {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = 3 * time.Second
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	group := -cmd.Process.Pid
	done, gone := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(gone)
		select {
		case <-done:
		case <-ctx.Done():
			syscall.Kill(group, syscall.SIGTERM)
			select {
			case <-done:
			case <-time.After(4 * time.Second):
			}
		}
		syscall.Kill(group, syscall.SIGKILL) // also anything left in the background
	}()
	state, err := cmd.Process.Wait()
	close(done)
	<-gone
	// Wait collects the output; the process itself is already accounted for.
	_ = cmd.Wait()
	if err != nil {
		return err
	}
	if !state.Success() {
		return &exec.ExitError{ProcessState: state}
	}
	return nil
}

// lockFile takes a lock that disappears with the process holding it.
func lockFile(p string) (func(), bool) {
	f, err := os.OpenFile(p, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, false
	}
	if syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		f.Close()
		return nil, false
	}
	return func() { f.Close() }, true
}
