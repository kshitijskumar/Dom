package store_test

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kshitijskumar/dom/internal/store"
)

func open(t *testing.T) *store.Store {
	t.Helper()
	s, err := store.Open(filepath.Join(t.TempDir(), "dom"))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestSessionRoundTripAndPermissions(t *testing.T) {
	s := open(t)
	sid, err := store.NewSessionID()
	if err != nil || !store.ValidSessionID(sid) {
		t.Fatalf("id %q %v", sid, err)
	}
	if err := s.CreateSession(sid); err != nil {
		t.Fatal(err)
	}
	in := store.Session{ID: sid, Cwd: "/x", Provider: "fake", CreatedAt: time.Now().UTC().Truncate(time.Second)}
	if err := s.SaveSession(in); err != nil {
		t.Fatal(err)
	}
	out, err := s.LoadSession(sid)
	if err != nil || out.ID != sid || out.Cwd != "/x" {
		t.Fatalf("%+v %v", out, err)
	}
	st, _ := os.Stat(filepath.Join(s.SessionDir(sid), "session.json"))
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("file mode %v", st.Mode())
	}
	st, _ = os.Stat(s.SessionDir(sid))
	if st.Mode().Perm() != 0o700 {
		t.Fatalf("dir mode %v", st.Mode())
	}
	if _, err := s.LoadSession("../../etc"); err != store.ErrNotFound {
		t.Fatalf("unsafe id: %v", err)
	}
}

func TestTurnIDParsing(t *testing.T) {
	sid, _ := store.NewSessionID()
	got, n, err := store.ParseTurnID(store.TurnID(sid, 7))
	if err != nil || got != sid || n != 7 {
		t.Fatalf("%v %v %v", got, n, err)
	}
	for _, bad := range []string{"", "x", sid, sid + "-0", sid + "-x", sid + "-01", sid + "-+1", "../x-1"} {
		if _, _, err := store.ParseTurnID(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestReadOutputPagination(t *testing.T) {
	s := open(t)
	sid, _ := store.NewSessionID()
	s.CreateSession(sid)
	s.PrepareTurn(sid, 1)
	data := bytes.Repeat([]byte("0123456789"), 100) // 1000 bytes
	if err := store.WriteFileAtomic(s.OutputPath(sid, 1), data, 0o600); err != nil {
		t.Fatal(err)
	}
	var got strings.Builder
	var off int64
	for pages := 0; ; pages++ {
		sl, err := s.ReadOutput(sid, 1, off, 300)
		if err != nil {
			t.Fatal(err)
		}
		got.WriteString(sl.Content)
		if sl.TotalBytes != 1000 {
			t.Fatalf("total %d", sl.TotalBytes)
		}
		if !sl.Truncated {
			if sl.NextOffset != 1000 || pages != 3 {
				t.Fatalf("last page: %+v pages=%d", sl, pages)
			}
			break
		}
		off = sl.NextOffset
	}
	if got.String() != string(data) {
		t.Fatal("reassembled output differs")
	}
	sl, _ := s.ReadOutput(sid, 1, 5000, 300)
	if sl.Content != "" || sl.NextOffset != 1000 || sl.Truncated {
		t.Fatalf("past end: %+v", sl)
	}
	if _, err := s.ReadOutput(sid, 1, -1, 10); err == nil {
		t.Fatal("negative offset accepted")
	}
	if _, err := s.ReadOutput("../../x", 1, 0, 10); err != store.ErrNotFound {
		t.Fatalf("unsafe session id: %v", err)
	}
	if _, err := s.ReadOutput(sid, 0, 0, 10); err != store.ErrNotFound {
		t.Fatalf("turn 0: %v", err)
	}
	if _, err := s.ReadOutput(sid, 1, 0, -1); err == nil {
		t.Fatal("negative max accepted")
	}
	if sl, err := s.ReadOutput(sid, 2, 0, 10); err != nil || sl.TotalBytes != 0 {
		t.Fatalf("missing output: %+v %v", sl, err)
	}
}

func TestCwdLockConflictReturnsHolder(t *testing.T) {
	s := open(t)
	l, ok, _, err := s.TryLockCwd("/work")
	if err != nil || !ok {
		t.Fatalf("first lock: %v %v", ok, err)
	}
	if err := s.WriteHolder("/work", store.LockHolder{SessionID: "s", TurnID: "s-1"}); err != nil {
		t.Fatal(err)
	}
	_, ok, h, err := s.TryLockCwd("/work")
	if err != nil || ok || h.SessionID != "s" || h.TurnID != "s-1" {
		t.Fatalf("conflict: ok=%v holder=%+v err=%v", ok, h, err)
	}
	if _, ok, _, _ := s.TryLockCwd("/other"); !ok {
		t.Fatal("different cwd blocked")
	}
	l.Close()
	l2, ok, _, err := s.TryLockCwd("/work")
	if err != nil || !ok {
		t.Fatalf("after release: %v %v", ok, err)
	}
	l2.Close()
}

// TestLockSurvivesParentCloseAndFreesOnChildExit proves the handoff the
// engine relies on: a child holding the inherited descriptor keeps the lock
// after the parent closes its copy, and the OS frees it when the child exits.
func TestLockSurvivesParentCloseAndFreesOnChildExit(t *testing.T) {
	s := open(t)
	sid, _ := store.NewSessionID()
	s.CreateSession(sid)
	lock, ok, err := s.TryLockSession(sid)
	if err != nil || !ok {
		t.Fatalf("%v %v", ok, err)
	}
	child := exec.Command("sleep", "30")
	child.ExtraFiles = []*os.File{lock.File()}
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	lock.Close()
	if l, ok, _ := s.TryLockSession(sid); ok {
		l.Close()
		t.Fatal("lock lost when the parent closed its descriptor")
	}
	child.Process.Kill()
	child.Wait()
	deadline := time.Now().Add(2 * time.Second)
	for {
		l, ok, _ := s.TryLockSession(sid)
		if ok {
			l.Close()
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("lock not released after the child exited")
		}
		time.Sleep(10 * time.Millisecond)
	}
}
