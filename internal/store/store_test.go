package store_test

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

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

func TestReadOutputUTF8Boundaries(t *testing.T) {
	s := open(t)
	sid, _ := store.NewSessionID()
	s.CreateSession(sid)
	s.PrepareTurn(sid, 1)

	// Mix 1-byte ASCII, 2-byte (é), 3-byte (中), and 4-byte (🚀) runes.
	text := "aé中🚀b" + strings.Repeat("é中🚀", 20) + "end"
	if err := store.WriteFileAtomic(s.OutputPath(sid, 1), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}

	// Test every page size from 4 up to 15 so 2-, 3-, and 4-byte runes land across boundaries.
	for pageSize := 4; pageSize <= 15; pageSize++ {
		var got strings.Builder
		var off int64
		for {
			sl, err := s.ReadOutput(sid, 1, off, pageSize)
			if err != nil {
				t.Fatalf("pageSize=%d off=%d: %v", pageSize, off, err)
			}
			if !utf8.ValidString(sl.Content) {
				t.Fatalf("pageSize=%d off=%d: invalid UTF-8 slice %q", pageSize, off, sl.Content)
			}
			if sl.NextOffset <= off && sl.Truncated {
				t.Fatalf("pageSize=%d off=%d: no forward progress", pageSize, off)
			}
			got.WriteString(sl.Content)
			if !sl.Truncated {
				break
			}
			off = sl.NextOffset
		}
		if got.String() != text {
			t.Fatalf("pageSize=%d: reassembled output differs", pageSize)
		}
	}

	// Forward progress when max < rune length (e.g. max=2 on a 4-byte rune).
	s.PrepareTurn(sid, 2)
	emoji := "🚀ok"
	if err := store.WriteFileAtomic(s.OutputPath(sid, 2), []byte(emoji), 0o600); err != nil {
		t.Fatal(err)
	}
	sl, err := s.ReadOutput(sid, 2, 0, 2)
	if err != nil {
		t.Fatal(err)
	}
	if sl.NextOffset != 2 || !sl.Truncated {
		t.Fatalf("max<runeLen should still make forward progress: %+v", sl)
	}

	// Invalid UTF-8 bytes do not hang and reassemble byte-for-byte.
	s.PrepareTurn(sid, 3)
	raw := []byte{0xff, 0xfe, 'a', 0x80, 0x81, 'b', 0xc3, 0x28, 'c'}
	if err := store.WriteFileAtomic(s.OutputPath(sid, 3), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	var reassembled []byte
	var off int64
	for {
		sl, err := s.ReadOutput(sid, 3, off, 3)
		if err != nil {
			t.Fatal(err)
		}
		if sl.NextOffset <= off && sl.Truncated {
			t.Fatalf("invalid UTF-8 made no progress at off=%d", off)
		}
		reassembled = append(reassembled, []byte(sl.Content)...)
		if !sl.Truncated {
			break
		}
		off = sl.NextOffset
	}
	if !bytes.Equal(reassembled, raw) {
		t.Fatalf("invalid UTF-8 reassembly got %x, want %x", reassembled, raw)
	}
}

func newTurnDir(t *testing.T, s *store.Store) string {
	t.Helper()
	sid, err := store.NewSessionID()
	if err != nil {
		t.Fatal(err)
	}
	if err := s.CreateSession(sid); err != nil {
		t.Fatal(err)
	}
	if err := s.PrepareTurn(sid, 1); err != nil {
		t.Fatal(err)
	}
	return sid
}

func TestActivityRoundTripOffsetsAndPartialLines(t *testing.T) {
	s := open(t)
	sid := newTurnDir(t, s)

	acts, off, err := s.ReadActivity(sid, 1, 0)
	if err != nil || len(acts) != 0 || off != 0 {
		t.Fatalf("missing file: %v %d %v", acts, off, err)
	}

	f, err := s.OpenActivityLog(sid, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	write := func(line string) {
		t.Helper()
		if _, err := f.WriteString(line); err != nil {
			t.Fatal(err)
		}
	}
	write(`{"kind":"read","tool":"Read","target":"a.go","at":"2026-01-01T00:00:00Z"}` + "\n")
	write("not json\n")
	write(`{"kind":"edit","tool":"Edit","target":"b.go","failed":true,"at":"2026-01-01T00:00:01Z"}` + "\n")
	write(`{"kind":"command","tool":"Bash"`) // partial

	acts, off1, err := s.ReadActivity(sid, 1, 0)
	if err != nil || len(acts) != 2 || acts[0].Target != "a.go" || !acts[1].Failed {
		t.Fatalf("first read: %+v %v", acts, err)
	}
	// The partial line is not consumed.
	acts, off2, _ := s.ReadActivity(sid, 1, off1)
	if len(acts) != 0 || off2 != off1 {
		t.Fatalf("partial line returned: %+v %d %d", acts, off2, off1)
	}
	write(`,"target":"go test","at":"2026-01-01T00:00:02Z"}` + "\n")
	acts, off3, _ := s.ReadActivity(sid, 1, off2)
	if len(acts) != 1 || acts[0].Target != "go test" || off3 <= off2 {
		t.Fatalf("completed line: %+v %d", acts, off3)
	}
	info, _ := os.Stat(filepath.Join(s.TurnDir(sid, 1), "activity.jsonl"))
	if info.Mode().Perm() != 0o600 || info.Size() != off3 {
		t.Fatalf("mode %v size %d offset %d", info.Mode().Perm(), info.Size(), off3)
	}
}

func TestReadPromptHead(t *testing.T) {
	s := open(t)
	sid := newTurnDir(t, s)
	if got := s.ReadPromptHead(sid, 1, 10); got != "" {
		t.Fatalf("missing prompt = %q", got)
	}
	if err := s.WritePrompt(sid, 1, "héllo world"); err != nil {
		t.Fatal(err)
	}
	if got := s.ReadPromptHead(sid, 1, 100); got != "héllo world" {
		t.Fatalf("full = %q", got)
	}
	// Cutting inside the two-byte rune drops the partial rune.
	if got := s.ReadPromptHead(sid, 1, 2); got != "h" {
		t.Fatalf("capped = %q", got)
	}
}
