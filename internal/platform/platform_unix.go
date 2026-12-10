//go:build darwin || linux

// Package platform isolates the operating-system specific mechanisms the
// engine relies on: user directories, detached process creation, process
// group signalling and advisory file locks. A future platform_windows.go
// supplies the same set of functions.
package platform

import (
	"errors"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"syscall"
)

// ConfigDir returns $XDG_CONFIG_HOME/dom or ~/.config/dom.
func ConfigDir() (string, error) {
	return xdgDir("XDG_CONFIG_HOME", ".config")
}

// DataDir returns $XDG_DATA_HOME/dom or ~/.local/share/dom.
func DataDir() (string, error) {
	return xdgDir("XDG_DATA_HOME", filepath.Join(".local", "share"))
}

func xdgDir(env, fallback string) (string, error) {
	if v := os.Getenv(env); v != "" && filepath.IsAbs(v) {
		return filepath.Join(v, "dom"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, fallback, "dom"), nil
}

// DetachRunner makes cmd start in its own session with no terminal and no
// inherited stdio.
func DetachRunner(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = nil, nil, nil
}

// NewProcessGroup makes cmd the leader of a new process group.
func NewProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

// sendSignal sends sig to pid (a negative pid addresses a process group). A
// target that no longer exists is not an error.
func sendSignal(pid int, sig syscall.Signal) error {
	if err := syscall.Kill(pid, sig); err != nil && !errors.Is(err, syscall.ESRCH) {
		return err
	}
	return nil
}

// SignalGroup sends SIGTERM (or SIGKILL when kill is set) to a process group.
func SignalGroup(pgid int, kill bool) error {
	if pgid <= 0 {
		return nil
	}
	if kill {
		return sendSignal(-pgid, syscall.SIGKILL)
	}
	return sendSignal(-pgid, syscall.SIGTERM)
}

// GroupAlive reports whether any process remains in the group.
func GroupAlive(pgid int) bool {
	if pgid <= 0 {
		return false
	}
	err := syscall.Kill(-pgid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

// SignalCancel asks a runner process to cancel its turn.
func SignalCancel(pid int) error {
	if pid <= 0 {
		return nil
	}
	return sendSignal(pid, syscall.SIGTERM)
}

// NotifyCancel delivers cancellation signals to c and ignores hangups.
func NotifyCancel(c chan<- os.Signal) {
	signal.Ignore(syscall.SIGHUP)
	signal.Notify(c, syscall.SIGTERM, syscall.SIGINT)
}

// TryLock takes a non-blocking exclusive advisory lock on f. It reports
// false, nil when another open file description holds the lock.
func TryLock(f *os.File) (bool, error) {
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		switch {
		case err == nil:
			return true, nil
		case errors.Is(err, syscall.EINTR):
			continue
		case errors.Is(err, syscall.EWOULDBLOCK):
			return false, nil
		default:
			return false, err
		}
	}
}

// PassLocks hands lock files to cmd's child; the child sees them as
// descriptors 3, 4, ... and gets them through InheritedLocks.
func PassLocks(cmd *exec.Cmd, locks ...*os.File) {
	cmd.ExtraFiles = append(cmd.ExtraFiles, locks...)
}

// firstInheritedFd is where os/exec places ExtraFiles.
const firstInheritedFd = 3

// InheritedLocks returns the n lock files passed with PassLocks, marked
// close-on-exec so the provider CLI never inherits them. The caller must keep
// the files referenced for as long as the locks should be held.
func InheritedLocks(n int) []*os.File {
	files := make([]*os.File, 0, n)
	for i := 0; i < n; i++ {
		fd := firstInheritedFd + i
		syscall.CloseOnExec(fd)
		files = append(files, os.NewFile(uintptr(fd), "inherited-lock"))
	}
	return files
}
