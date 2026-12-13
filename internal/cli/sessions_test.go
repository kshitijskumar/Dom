package cli_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/kshitijskumar/dom/internal/engine"
	"github.com/kshitijskumar/dom/internal/store"
	"github.com/kshitijskumar/dom/internal/testutil"
	"github.com/kshitijskumar/dom/internal/testutil/fakeprovider"
)

type script = fakeprovider.Script

// sess is a session environment: sessions are created through the engine
// (the fake provider) and inspected by running the domtest binary, which
// dispatches the ops commands exactly like dom.
type sess struct {
	t *testing.T
	e *testutil.Env
}

func newSess(t *testing.T) *sess { return &sess{t: t, e: testutil.NewEnv(t)} }

func (s *sess) domtest(args ...string) result { return s.domtestEnv(nil, args...) }

func (s *sess) domtestEnv(env []string, args ...string) result {
	s.t.Helper()
	cmd := exec.Command(s.e.Domtest, args...)
	cmd.Dir = s.e.Cwd
	cmd.Env = append(os.Environ(), env...)
	var so, se bytes.Buffer
	cmd.Stdout, cmd.Stderr = &so, &se
	err := cmd.Run()
	code := 0
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		code = ee.ExitCode()
	} else if err != nil {
		s.t.Fatal(err)
	}
	return result{so.String(), se.String(), code}
}

func (s *sess) start(cwd string, sc script) engine.StartResult {
	s.t.Helper()
	if cwd == "" {
		cwd = s.e.Cwd
	}
	r, err := s.e.Engine.StartSession(context.Background(), engine.StartRequest{Prompt: sc.JSON(), Cwd: cwd, Model: "fake-fast"})
	if err != nil {
		s.t.Fatal(err)
	}
	return r
}

func (s *sess) wait(sid, tid string) engine.WaitResult {
	s.t.Helper()
	for i := 0; i < 20; i++ {
		w, err := s.e.Engine.WaitTurn(context.Background(), engine.WaitRequest{SessionID: sid, TurnID: tid, WaitSeconds: 5})
		if err != nil {
			s.t.Fatal(err)
		}
		if w.Turn.Status.Terminal() {
			return w
		}
	}
	s.t.Fatal("turn did not finish")
	return engine.WaitResult{}
}

func (s *sess) done(cwd string, sc script) engine.StartResult {
	s.t.Helper()
	r := s.start(cwd, sc)
	s.wait(r.Session.ID, r.Turn.TurnID)
	return r
}

func tmpFile(t *testing.T) string { return filepath.Join(t.TempDir(), "f") }

func waitForFile(t *testing.T, path string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(path); err == nil {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("%s never appeared", path)
}

func TestSessionsListAndFilter(t *testing.T) {
	s := newSess(t)
	cwdB := s.e.Dir("b")
	a := s.done("", script{})
	b := s.done(cwdB, script{Exit: 1})

	r := s.domtest("sessions").expect(t, 0)
	if !strings.HasPrefix(r.out, "SESSION") {
		t.Fatalf("no header:\n%s", r.out)
	}
	if strings.Index(r.out, b.Session.ID) > strings.Index(r.out, a.Session.ID) || strings.Index(r.out, b.Session.ID) < 0 {
		t.Fatalf("not newest first:\n%s", r.out)
	}

	only := func(args ...string) string {
		out := s.domtest(append([]string{"sessions"}, args...)...).expect(t, 0).out
		return out
	}
	if out := only("--cwd", cwdB); !strings.Contains(out, b.Session.ID) || strings.Contains(out, a.Session.ID) {
		t.Fatalf("--cwd:\n%s", out)
	}
	if out := only("--status", "failed"); !strings.Contains(out, b.Session.ID) || strings.Contains(out, a.Session.ID) {
		t.Fatalf("--status:\n%s", out)
	}
	if out := only("--provider", "fake"); !strings.Contains(out, a.Session.ID) {
		t.Fatalf("--provider:\n%s", out)
	}
	if out := only("--provider", "nobody"); strings.Contains(out, a.Session.ID) {
		t.Fatalf("--provider nobody:\n%s", out)
	}

	var rows []struct {
		ID     string `json:"session_id"`
		Latest string `json:"latest_status"`
	}
	if err := json.Unmarshal([]byte(only("--json")), &rows); err != nil || len(rows) != 2 || rows[0].ID != b.Session.ID || rows[0].Latest != "failed" || rows[1].Latest != "completed" {
		t.Fatalf("--json: %+v %v", rows, err)
	}
	if out := only("--json", "--status", "cancelled"); strings.TrimSpace(out) != "[]" {
		t.Fatalf("empty --json: %q", out)
	}
	s.domtest("sessions", "--status", "bogus").expect(t, 2)
	s.domtest("sessions", "extra").expect(t, 2)
}

func TestLogs(t *testing.T) {
	s := newSess(t)
	r := s.done("", script{Final: "first answer"})
	if _, err := s.e.Engine.ContinueSession(context.Background(), engine.ContinueRequest{SessionID: r.Session.ID, Prompt: script{Final: "second answer"}.JSON()}); err != nil {
		t.Fatal(err)
	}
	s.wait(r.Session.ID, store.TurnID(r.Session.ID, 2))
	sid := r.Session.ID

	all := s.domtest("logs", sid).expect(t, 0).out
	for _, want := range []string{"session " + sid, sid + "-1 [completed]", sid + "-2 [completed]", "first answer", "second answer"} {
		if !strings.Contains(all, want) {
			t.Fatalf("logs lacks %q:\n%s", want, all)
		}
	}
	t2 := s.domtest("logs", sid, "--turn", "2").expect(t, 0).out
	if !strings.Contains(t2, "second answer") || strings.Contains(t2, "first answer") {
		t.Fatalf("--turn 2:\n%s", t2)
	}

	// Raw log: flags may follow the positional.
	first, err := s.e.Engine.GetSession(context.Background(), sid)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(first.Turns[0].TranscriptPath)
	if out := s.domtest("logs", sid, "--turn", "1", "--raw").expect(t, 0).out; len(raw) == 0 || !strings.Contains(out, string(raw)) {
		t.Fatalf("--raw lacks the raw log:\n%s", out)
	}

	s.domtest("logs", strings.Repeat("0", 24)).expect(t, 1)
	s.domtest("logs", "nope").expect(t, 2)
	s.domtest("logs", sid, "--turn", "9").expect(t, 1)
	for _, bad := range [][]string{
		{"--offset", "0"}, {"--max-bytes", "5"}, {"--turn", "1", "--offset", "-1"}, {"--turn", "1", "--max-bytes", "-1"},
		{"--turn", "0"}, {"--turn", "1", "--offset", "0", "--raw"},
	} {
		s.domtest(append([]string{"logs", sid}, bad...)...).expect(t, 2)
	}
	s.domtest("logs").expect(t, 2)
}

func TestLogsPagingAndLargeOutput(t *testing.T) {
	s := newSess(t)
	r := s.start("", script{})
	sid := r.Session.ID
	w := s.wait(sid, r.Turn.TurnID)
	// More than two 1 MiB slices of multi-byte text, so slices must end on
	// character boundaries. (A CLI line over 1 MiB is dropped by the runner,
	// so the file is written directly.)
	want := []byte(strings.Repeat("héllo wörld ✓ 日本語\n", 120000))
	if len(want) < 2<<20+1 {
		t.Fatalf("fixture too small: %d", len(want))
	}
	if err := os.WriteFile(w.Turn.OutputPath, want, 0o600); err != nil {
		t.Fatal(err)
	}
	if out := s.domtest("logs", sid).expect(t, 0).out; !strings.Contains(out, string(want)) {
		t.Fatal("the full output was not printed losslessly")
	}

	// Slices end on character boundaries, so the next offset is the length
	// actually returned.
	p := s.domtest("logs", sid, "--turn", "1", "--offset", "0", "--max-bytes", "100").expect(t, 0)
	n := len(p.out)
	if n == 0 || n > 100 || p.out != string(want[:n]) || !strings.Contains(p.err, fmt.Sprintf("next_offset=%d total_bytes=%d", n, len(want))) {
		t.Fatalf("page 1: %q / %q", p.out, p.err)
	}
	p = s.domtest("logs", sid, "--turn", "1", "--offset", strconv.Itoa(n), "--max-bytes", "50").expect(t, 0)
	m := len(p.out)
	if m == 0 || p.out != string(want[n:n+m]) || !strings.Contains(p.err, fmt.Sprintf("next_offset=%d", n+m)) {
		t.Fatalf("page 2: %q / %q", p.out, p.err)
	}
	// An explicit zero offset is still paged mode, with the default size.
	p = s.domtest("logs", sid, "--turn", "1", "--offset", "0").expect(t, 0)
	if !strings.HasPrefix(p.out, string(want[:1000])) || len(p.out) > 32768 || len(p.out) < 32768-4 || !strings.Contains(p.err, "next_offset=") {
		t.Fatalf("offset 0: %d bytes / %q", len(p.out), p.err)
	}
}

func TestCancelTree(t *testing.T) {
	s := newSess(t)
	cwd := s.e.Dir("tree")
	ready := []string{tmpFile(t), tmpFile(t), tmpFile(t)}
	grand := script{Ready: ready[2], SleepMs: 60000}.JSON()
	child := script{Ready: ready[1], SleepMs: 60000, Delegate: &fakeprovider.Delegate{Prompt: grand, Cwd: cwd, Model: "fake-fast", Async: true}}.JSON()
	parent := s.start(cwd, script{Ready: ready[0], SleepMs: 60000, Delegate: &fakeprovider.Delegate{Prompt: child, Cwd: cwd, Model: "fake-fast", Async: true}})
	for _, f := range ready {
		waitForFile(t, f)
	}

	r := s.domtest("cancel", parent.Session.ID).expect(t, 0)
	if strings.Count(r.out, "cancelled") != 3 {
		t.Fatalf("expected 3 cancelled turns:\n%s", r.out)
	}
	list, _ := s.e.Engine.ListSessions(context.Background(), engine.ListFilter{Status: store.StatusRunning})
	if len(list) != 0 {
		t.Fatalf("still running: %+v", list)
	}
	// A finished target is reported, exit 0.
	s.domtest("cancel", parent.Turn.TurnID).expect(t, 0).contains(t, "cancelled")
	s.domtest("cancel", "garbage").expect(t, 2)
	s.domtest("cancel", strings.Repeat("0", 24)).expect(t, 1)
	s.domtest("cancel").expect(t, 2)
}

func TestCancelNoCascadeLeavesChild(t *testing.T) {
	s := newSess(t)
	cwd := s.e.Dir("tree")
	ready := []string{tmpFile(t), tmpFile(t)}
	child := script{Ready: ready[1], SleepMs: 60000}.JSON()
	parent := s.start(cwd, script{Ready: ready[0], SleepMs: 60000, Delegate: &fakeprovider.Delegate{Prompt: child, Cwd: cwd, Model: "fake-fast", Async: true}})
	for _, f := range ready {
		waitForFile(t, f)
	}
	s.domtest("cancel", parent.Turn.TurnID, "--no-cascade").expect(t, 0)
	list, _ := s.e.Engine.ListSessions(context.Background(), engine.ListFilter{Status: store.StatusRunning})
	if len(list) != 1 {
		t.Fatalf("expected the child to keep running: %+v", list)
	}
	s.domtest("cancel", list[0].Session.ID).expect(t, 0)
}

func TestPrune(t *testing.T) {
	s := newSess(t)
	old := s.done("", script{})
	runningReady := tmpFile(t)
	running := s.start(s.e.Dir("busy"), script{Ready: runningReady, SleepMs: 60000})
	waitForFile(t, runningReady)
	exists := func(sid string) bool {
		_, err := os.Stat(filepath.Join(s.e.Data, "sessions", sid))
		return err == nil
	}
	time.Sleep(10 * time.Millisecond)

	s.domtest("prune").expect(t, 0)
	if !exists(old.Session.ID) {
		t.Fatal("default prune removed a fresh session")
	}
	d := s.domtest("prune", "--older-than", "1ms", "--dry-run").expect(t, 0)
	d.contains(t, "would remove "+old.Session.ID)
	d.contains(t, "skipped "+running.Session.ID)
	d.contains(t, "dom cancel "+running.Session.ID)
	if !exists(old.Session.ID) {
		t.Fatal("dry run removed a session")
	}
	s.domtest("prune", "--older-than", "1ms").expect(t, 0).contains(t, "removed "+old.Session.ID)
	if exists(old.Session.ID) || !exists(running.Session.ID) {
		t.Fatal("wrong sessions removed")
	}

	s.domtest("prune", "--session", running.Session.ID).expect(t, 1).contains(t, "skipped")
	s.domtest("prune", "--session", strings.Repeat("0", 24)).expect(t, 1)
	s.domtest("cancel", running.Session.ID).expect(t, 0)
	s.domtest("prune", "--session", running.Session.ID).expect(t, 0)
	if exists(running.Session.ID) {
		t.Fatal("--session did not remove the finished session")
	}

	for _, bad := range [][]string{{"--older-than", "0"}, {"--older-than", "-5h"}, {"--older-than", "abc"}, {"--older-than", "-200000d"}, {"--older-than", "0d"}, {"--older-than", "1h", "--session", strings.Repeat("0", 24)}, {"--session", "x"}} {
		s.domtest(append([]string{"prune"}, bad...)...).expect(t, 2)
	}
}

func TestPruneOlderThanDays(t *testing.T) {
	s := newSess(t)
	r := s.done("", script{})
	s.domtest("prune", "--older-than", "1d").expect(t, 0)
	if _, err := os.Stat(filepath.Join(s.e.Data, "sessions", r.Session.ID)); err != nil {
		t.Fatal("a fresh session was pruned with --older-than 1d")
	}
}

func TestVersionAndUsage(t *testing.T) {
	o := newOps(t)
	o.run("version").expect(t, 0).contains(t, "dom 0.1.0")
	o.run().expect(t, 2).contains(t, "usage: dom")
	o.run("bogus").expect(t, 2)
	o.run("--help").expect(t, 2)
	o.run("doctor", "--bogus").expect(t, 2)
}

func TestUninstallPurgeRefusesWhileTurnRuns(t *testing.T) {
	s := newSess(t)
	home := []string{"HOME=" + t.TempDir()} // never touch the real harness files
	ready := tmpFile(t)
	r := s.start("", script{Ready: ready, SleepMs: 60000})
	waitForFile(t, ready)

	out := s.domtestEnv(home, "uninstall", "--purge").expect(t, 1)
	out.contains(t, "dom cancel "+r.Session.ID)
	if _, err := os.Stat(filepath.Join(s.e.Data, "sessions", r.Session.ID)); err != nil {
		t.Fatalf("the refused purge removed data: %v", err)
	}
	s.domtest("cancel", r.Session.ID).expect(t, 0)
	s.domtestEnv(home, "uninstall", "--purge").expect(t, 0)
	if _, err := os.Stat(s.e.Data); !os.IsNotExist(err) {
		t.Fatalf("data dir remains: %v", err)
	}
}
