package store

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/kshitijskumar/dom/internal/platform"
)

// Lock is an advisory lock held on an open file description.
type Lock struct{ f *os.File }

// File exposes the descriptor so it can be handed to a child process.
func (l *Lock) File() *os.File { return l.f }

// Close drops this handle. The lock itself is released only when every
// descriptor sharing the open file description is closed.
func (l *Lock) Close() error {
	if l == nil || l.f == nil {
		return nil
	}
	err := l.f.Close()
	l.f = nil
	return err
}

// LockHolder identifies the turn holding a cwd write lock.
type LockHolder struct {
	SessionID string `json:"session_id"`
	TurnID    string `json:"turn_id"`
}

func tryLockFile(path string) (*Lock, bool, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, filePerm)
	if err != nil {
		return nil, false, err
	}
	ok, err := platform.TryLock(f)
	if err != nil || !ok {
		f.Close()
		return nil, false, err
	}
	return &Lock{f: f}, true, nil
}

// TryLockSession takes the per-session lock without blocking. The session
// directory must exist (fs.ErrNotExist otherwise).
func (s *Store) TryLockSession(sid string) (*Lock, bool, error) {
	if !ValidSessionID(sid) {
		return nil, false, fs.ErrNotExist
	}
	if _, err := os.Stat(s.SessionDir(sid)); err != nil {
		return nil, false, err
	}
	return tryLockFile(filepath.Join(s.SessionDir(sid), "session.lock"))
}

// TryLockCwd takes the per-cwd write lock without blocking. On conflict the
// recorded holder (possibly empty) is returned.
func (s *Store) TryLockCwd(cwd string) (*Lock, bool, LockHolder, error) {
	d := s.cwdDir(cwd)
	if err := os.MkdirAll(d, dirPerm); err != nil {
		return nil, false, LockHolder{}, err
	}
	l, ok, err := tryLockFile(filepath.Join(d, "write.lock"))
	if err != nil {
		return nil, false, LockHolder{}, err
	}
	if !ok {
		return nil, false, s.ReadHolder(cwd), nil
	}
	return l, true, LockHolder{}, nil
}

// WriteHolder records who holds the cwd lock.
func (s *Store) WriteHolder(cwd string, h LockHolder) error {
	return writeJSON(filepath.Join(s.cwdDir(cwd), "write.lock.json"), h)
}

// ReadHolder returns the recorded holder, empty when unknown.
func (s *Store) ReadHolder(cwd string) LockHolder {
	var h LockHolder
	if err := readJSON(filepath.Join(s.cwdDir(cwd), "write.lock.json"), &h); err != nil && !errors.Is(err, ErrNotFound) {
		return LockHolder{}
	}
	return h
}
