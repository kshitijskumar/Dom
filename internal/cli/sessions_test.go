package cli_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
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
	return runCmd(s.t, s.e.Cwd, append(os.Environ(), env...), s.e.Domtest, args...)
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

func TestWaitSingleAllAnyAndDedupe(t *testing.T) {
	s := newSess(t)
	a := s.start("", script{SleepMs: 120, Final: "alpha"})
	r1 := s.domtest("wait", a.Turn.TurnID).expect(t, 0)
	r1.contains(t, "✓ completed")
	r1.contains(t, "alpha")
	r2 := s.domtest("wait", a.Session.ID).expect(t, 0)
	r2.contains(t, "✓ completed")
	r2.contains(t, "alpha")

	// Duplicate IDs are deduplicated and printed once.
	dup := s.domtest("wait", a.Turn.TurnID, a.Turn.TurnID).expect(t, 0)
	if strings.Count(dup.out, "· turn "+a.Turn.TurnID) != 1 {
		t.Fatalf("duplicate turn printed more than once:\n%s", dup.out)
	}

	// Fan-out --any returns as soon as fast finishes while slow is still running.
	slow := s.start("", script{SleepMs: 2500, Progress: "still-busy", Final: "slow-out"})
	fast := s.start("", script{SleepMs: 100, Final: "fast-out"})
	defer s.domtest("cancel", slow.Session.ID)

	anyRes := s.domtest("wait", "--any", slow.Turn.TurnID, fast.Turn.TurnID).expect(t, 0)
	if strings.Index(anyRes.out, slow.Turn.TurnID) > strings.Index(anyRes.out, fast.Turn.TurnID) {
		t.Fatalf("input order not preserved:\n%s", anyRes.out)
	}
	anyRes.contains(t, "still running (")
	anyRes.contains(t, "✓ completed")
	anyRes.contains(t, "fast-out")

	// Default (all) and explicit --all wait for both in input order.
	allRes := s.domtest("wait", "--all", slow.Turn.TurnID, fast.Turn.TurnID).expect(t, 0)
	if strings.Index(allRes.out, slow.Turn.TurnID) > strings.Index(allRes.out, fast.Turn.TurnID) {
		t.Fatalf("input order not preserved:\n%s", allRes.out)
	}
	allRes.contains(t, "slow-out")
	allRes.contains(t, "fast-out")
}

func TestWaitJSONAndTruncation(t *testing.T) {
	s := newSess(t)
	small := s.done("", script{Final: "short"})
	bigText := strings.Repeat("A", 40*1024) // exceeds default 32 KB MaxInlineOutputBytes
	large := s.done("", script{Final: bigText})

	// Text mode prints truncated output plus pointer.
	txt := s.domtest("wait", large.Turn.TurnID).expect(t, 0)
	txt.contains(t, "[output truncated:")
	txt.contains(t, fmt.Sprintf("dom logs %s --turn 1 --offset ", large.Session.ID))

	// JSON mode prints valid JSON array with truncation fields.
	js := s.domtest("wait", "--json", small.Turn.TurnID, large.Turn.TurnID).expect(t, 0)
	var rows []struct {
		SessionID      string `json:"session_id"`
		TurnID         string `json:"turn_id"`
		Status         string `json:"status"`
		Content        string `json:"content"`
		NextOffset     int64  `json:"next_offset"`
		TotalBytes     int64  `json:"total_bytes"`
		Truncated      bool   `json:"truncated"`
		TruncationHint string `json:"truncation_hint"`
	}
	if err := json.Unmarshal([]byte(js.out), &rows); err != nil {
		t.Fatalf("json: %v\n%s", err, js.out)
	}
	if len(rows) != 2 || rows[0].TurnID != small.Turn.TurnID || rows[1].TurnID != large.Turn.TurnID {
		t.Fatalf("unexpected rows: %+v", rows)
	}
	if rows[0].Truncated || rows[0].Content != "short" {
		t.Fatalf("rows[0] = %+v", rows[0])
	}
	if !rows[1].Truncated || rows[1].TotalBytes != int64(len(bigText)) || rows[1].NextOffset <= 0 ||
		!strings.Contains(rows[1].TruncationHint, "dom logs "+large.Session.ID+" --turn 1 --offset") {
		t.Fatalf("rows[1] = %+v", rows[1])
	}
}

func TestWaitTerminalFailureTimeoutAndCancelled(t *testing.T) {
	s := newSess(t)
	failed := s.done("", script{Exit: 1, Stderr: "boom"})
	failRes := s.domtest("wait", failed.Turn.TurnID).expect(t, 0)
	failRes.contains(t, "✗ failed")
	failRes.contains(t, "cli_error")
	failRes.contains(t, "boom")

	// Timed out turn (engine timeout_seconds=1).
	toRes, err := s.e.Engine.StartSession(context.Background(), engine.StartRequest{
		Prompt:         script{SleepMs: 5000}.JSON(),
		Cwd:            s.e.Cwd,
		Model:          "fake-fast",
		TimeoutSeconds: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	s.domtest("wait", toRes.Turn.TurnID).expect(t, 0).contains(t, "timed_out")

	// Cancelled mid-wait.
	ready := tmpFile(t)
	canc := s.start("", script{Ready: ready, SleepMs: 30000})
	waitForFile(t, ready)
	go func() {
		time.Sleep(120 * time.Millisecond)
		s.domtest("cancel", canc.Turn.TurnID)
	}()
	s.domtest("wait", canc.Turn.TurnID).expect(t, 0).contains(t, "cancelled")
}

func TestWaitTimeoutSIGINTAndErrors(t *testing.T) {
	s := newSess(t)
	ready := tmpFile(t)
	slow := s.start("", script{Ready: ready, SleepMs: 30000, Final: "still-running"})
	waitForFile(t, ready)
	defer s.domtest("cancel", slow.Session.ID)

	// --timeout exits 1 and stderr has the message. Text mode has printed the
	// header but no footer or response; --json prints nothing.
	to := s.domtest("wait", "--timeout", "100ms", slow.Turn.TurnID).expect(t, 1)
	if !strings.HasPrefix(to.out, "▶ ") || strings.Count(to.out, "\n") != 1 || strings.Contains(to.out, "✓") {
		t.Fatalf("expected only the header on timeout, got %q", to.out)
	}
	if js := s.domtest("wait", "--json", "--timeout", "100ms", slow.Turn.TurnID).expect(t, 1); js.out != "" {
		t.Fatalf("expected empty stdout on --json timeout, got %q", js.out)
	}
	if !strings.Contains(to.err, "timed out") {
		t.Fatalf("expected timeout message on stderr, got %q", to.err)
	}
	sd, err := s.e.Engine.GetSession(context.Background(), slow.Session.ID)
	if err != nil || sd.Turns[0].Status != store.StatusRunning {
		t.Fatalf("turn did not stay running after --timeout: %+v %v", sd, err)
	}

	// SIGINT exits 1 and leaves turn running.
	cmd := exec.Command(s.e.Domtest, "wait", slow.Turn.TurnID)
	cmd.Dir = s.e.Cwd
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(250 * time.Millisecond)
	if err := syscall.Kill(cmd.Process.Pid, 0); err != nil {
		t.Fatalf("dom wait exited before SIGINT: %v", err)
	}
	if err := cmd.Process.Signal(syscall.SIGINT); err != nil {
		t.Fatal(err)
	}
	err = cmd.Wait()
	if ee, ok := err.(*exec.ExitError); !ok || ee.ExitCode() != 1 {
		t.Fatalf("expected exit 1 on SIGINT, got %v", err)
	}
	sd2, err := s.e.Engine.GetSession(context.Background(), slow.Session.ID)
	if err != nil || sd2.Turns[0].Status != store.StatusRunning {
		t.Fatalf("turn did not stay running after SIGINT: %+v %v", sd2, err)
	}

	// Usage errors -> exit 2.
	for _, bad := range [][]string{
		{},
		{"not-an-id"},
		{"--all", "--any", slow.Turn.TurnID},
		{"--timeout", "-1s", slow.Turn.TurnID},
	} {
		s.domtest(append([]string{"wait"}, bad...)...).expect(t, 2)
	}

	// Unknown valid-format session/turn ID -> exit 1.
	s.domtest("wait", strings.Repeat("0", 24)).expect(t, 1)
	s.domtest("wait", strings.Repeat("0", 24)+"-1").expect(t, 1)
}

func TestWaitTargetRemovedMidWaitFailsFast(t *testing.T) {
	s := newSess(t)
	ready := tmpFile(t)
	slow := s.start("", script{Ready: ready, SleepMs: 30000, Final: "slow-done"})
	fast := s.done("", script{Final: "fast-readable"})
	waitForFile(t, ready)
	defer s.domtest("cancel", slow.Session.ID)

	cmd := exec.Command(s.e.Domtest, "wait", slow.Turn.TurnID, fast.Turn.TurnID)
	cmd.Dir = s.e.Cwd
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(250 * time.Millisecond)
	if err := syscall.Kill(cmd.Process.Pid, 0); err != nil {
		t.Fatalf("dom wait exited before mid-wait removal: %v", err)
	}
	if err := os.RemoveAll(filepath.Join(s.e.Data, "sessions", slow.Session.ID)); err != nil {
		t.Fatal(err)
	}
	err := cmd.Wait()
	if ee, ok := err.(*exec.ExitError); !ok || ee.ExitCode() != 1 {
		t.Fatalf("expected exit 1 after mid-wait removal, got %v", err)
	}
	s.domtest("logs", fast.Session.ID).expect(t, 0).contains(t, "fast-readable")
}
