package engine_test

import (
	"bufio"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/kshitijskumar/dom/internal/engine"
	"github.com/kshitijskumar/dom/internal/errs"
	"github.com/kshitijskumar/dom/internal/platform"
	"github.com/kshitijskumar/dom/internal/policy"
	"github.com/kshitijskumar/dom/internal/store"
	"github.com/kshitijskumar/dom/internal/testutil"
	"github.com/kshitijskumar/dom/internal/testutil/fakeprovider"
)

func TestTimeoutKillsGroupIncludingTermIgnorers(t *testing.T) {
	e := testutil.NewEnv(t, func(o *testutil.Options) { o.ConfigExtra = "default_timeout_seconds = 1\n" })
	r := start(t, e, nil, "", sc{SleepMs: 60000, IgnoreTerm: true, Grandchild: true})
	w := wait(t, e.Engine, r.Session.ID, r.Turn.TurnID)
	if w.Turn.Status != store.StatusTimedOut {
		t.Fatalf("%+v", w.Turn)
	}
	waitGone(t, w.Turn.CLIPgid)
}

func TestRealFiveSecondGrace(t *testing.T) {
	// Grace is left unset so the production default is what gets exercised.
	e := testutil.NewEnv(t, func(o *testutil.Options) {
		o.ConfigExtra = "default_timeout_seconds = 1\n"
		o.Grace = -1
	})
	r := start(t, e, nil, "", sc{SleepMs: 60000, IgnoreTerm: true})
	w := wait(t, e.Engine, r.Session.ID, r.Turn.TurnID)
	if w.Turn.Status != store.StatusTimedOut {
		t.Fatalf("%+v", w.Turn)
	}
	took := w.Turn.EndedAt.Sub(w.Turn.StartedAt)
	if took < 6*time.Second-100*time.Millisecond || took > 8*time.Second {
		t.Fatalf("1s timeout + 5s grace should end near 6s, took %v", took)
	}
	waitGone(t, w.Turn.CLIPgid)
}

func asyncDelegate(prompt, cwd string) *fakeprovider.Delegate {
	return &fakeprovider.Delegate{Prompt: prompt, Cwd: cwd, Model: "fake-fast", Async: true}
}

// tree starts parent -> child -> grandchild, all running.
func tree(t *testing.T, e *testutil.Env) (parent engine.StartResult, turns map[string]store.Turn) {
	t.Helper()
	cwd := e.Dir("tree")
	ready := []string{tempFile(t), tempFile(t), tempFile(t)}
	grand := sc{Ready: ready[2], SleepMs: 60000}.JSON()
	child := sc{Ready: ready[1], SleepMs: 60000, Delegate: asyncDelegate(grand, cwd)}.JSON()
	parent = start(t, e, nil, cwd, sc{Ready: ready[0], SleepMs: 60000, Delegate: asyncDelegate(child, cwd)})
	for _, r := range ready {
		waitFile(t, r)
	}
	turns = map[string]store.Turn{}
	ls, _ := e.Engine.ListSessions(ctx(), engine.ListFilter{})
	if len(ls) != 3 {
		t.Fatalf("expected 3 sessions, got %d", len(ls))
	}
	for _, s := range ls {
		sd, _ := e.Engine.GetSession(ctx(), s.Session.ID)
		turns[s.Session.ID] = sd.Turns[0]
	}
	return parent, turns
}

func TestCancelCascade(t *testing.T) {
	e := testutil.NewEnv(t)
	parent, _ := tree(t, e)
	res, err := e.Engine.CancelTurn(ctx(), engine.CancelRequest{SessionID: parent.Session.ID})
	if err != nil || len(res.Turns) != 3 {
		t.Fatalf("%+v %v", res, err)
	}
	for _, tr := range res.Turns {
		if tr.Status != store.StatusCancelled {
			t.Errorf("turn %s is %s", tr.TurnID, tr.Status)
		}
		waitGone(t, tr.CLIPgid)
	}
	// Idempotent.
	res, err = e.Engine.CancelTurn(ctx(), engine.CancelRequest{SessionID: parent.Session.ID, TurnID: parent.Turn.TurnID})
	if err != nil || res.Turns[0].Status != store.StatusCancelled {
		t.Fatalf("second cancel: %+v %v", res, err)
	}
	if _, err := e.Engine.CancelTurn(ctx(), engine.CancelRequest{SessionID: parent.Session.ID, TurnID: parent.Session.ID + "-9"}); errs.CodeOf(err) != errs.CodeNotFound {
		t.Fatalf("unknown turn: %v", err)
	}
}

func TestCancelCascadeEscalatesToSigkill(t *testing.T) {
	e := testutil.NewEnv(t)
	cwd := e.Dir("stubborn")
	ready := []string{tempFile(t), tempFile(t), tempFile(t)}
	stubborn := func(r string, d *fakeprovider.Delegate) string {
		return sc{Ready: r, SleepMs: 60000, IgnoreTerm: true, Grandchild: true, Delegate: d}.JSON()
	}
	grand := stubborn(ready[2], nil)
	child := stubborn(ready[1], asyncDelegate(grand, cwd))
	parent := start(t, e, nil, cwd, sc{Ready: ready[0], SleepMs: 60000, IgnoreTerm: true, Grandchild: true, Delegate: asyncDelegate(child, cwd)})
	for _, r := range ready {
		waitFile(t, r)
	}
	res, err := e.Engine.CancelTurn(ctx(), engine.CancelRequest{SessionID: parent.Session.ID})
	if err != nil || len(res.Turns) != 3 {
		t.Fatalf("%+v %v", res, err)
	}
	for _, tr := range res.Turns {
		if tr.Status != store.StatusCancelled {
			t.Errorf("turn %s is %s", tr.TurnID, tr.Status)
		}
		waitGone(t, tr.CLIPgid)
	}
}

func TestCancelNoCascade(t *testing.T) {
	e := testutil.NewEnv(t)
	parent, turns := tree(t, e)
	res, err := e.Engine.CancelTurn(ctx(), engine.CancelRequest{SessionID: parent.Session.ID, NoCascade: true})
	if err != nil || len(res.Turns) != 1 || res.Turns[0].Status != store.StatusCancelled {
		t.Fatalf("%+v %v", res, err)
	}
	for sid, tr := range turns {
		if sid == parent.Session.ID {
			continue
		}
		if !platform.GroupAlive(tr.CLIPgid) {
			t.Fatalf("descendant %s was cancelled by a non-cascading cancel", sid)
		}
	}
	// Clean up the rest.
	e.Engine.CancelTurn(ctx(), engine.CancelRequest{SessionID: parent.Session.ID})
}

func TestCancelAfterTimedOutParentStillCascades(t *testing.T) {
	e := testutil.NewEnv(t)
	parent, _ := tree(t, e)
	// Stop the parent only (timeouts do not cascade), then cancel it again with cascade.
	e.Engine.CancelTurn(ctx(), engine.CancelRequest{SessionID: parent.Session.ID, NoCascade: true})
	res, err := e.Engine.CancelTurn(ctx(), engine.CancelRequest{SessionID: parent.Session.ID})
	if err != nil || len(res.Turns) != 3 {
		t.Fatalf("%+v %v", res, err)
	}
}

func TestCancelBeforeRunnerStartsCLI(t *testing.T) {
	e := testutil.NewEnv(t)
	wrapper := filepath.Join(t.TempDir(), "runner.sh")
	os.WriteFile(wrapper, []byte("#!/bin/sh\nsleep 1\nexec "+e.Domtest+" \"$@\"\n"), 0o700)
	slow := e.NewEngine(testutil.Options{RunnerPath: wrapper, Grace: 200 * time.Millisecond})
	rec := tempFile(t)
	r, err := tryStart(slow, e, "", sc{Record: rec, SleepMs: 5000})
	if err != nil {
		t.Fatal(err)
	}
	res, err := slow.CancelTurn(ctx(), engine.CancelRequest{SessionID: r.Session.ID})
	if err != nil || res.Turns[0].Status != store.StatusCancelled {
		t.Fatalf("%+v %v", res, err)
	}
	if _, err := os.Stat(rec); err == nil {
		t.Fatal("the CLI started despite an earlier cancel")
	}
}

func TestSurvivesParentExit(t *testing.T) {
	e := testutil.NewEnv(t)
	cmd := exec.Command(e.Domtest, "start-and-exit", e.Cwd, sc{SleepMs: 800, Final: "survived"}.JSON())
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("start-and-exit: %v", err)
	}
	f := strings.Fields(string(out))
	if len(f) != 2 {
		t.Fatalf("output %q", out)
	}
	w := wait(t, e.Engine, f[0], f[1])
	if w.Turn.Status != store.StatusCompleted || w.Output.Content != "survived" {
		t.Fatalf("%+v", w)
	}
}

func TestStaleRunnerReconciledToFailed(t *testing.T) {
	e := testutil.NewEnv(t)
	r := start(t, e, nil, "", sc{SleepMs: 60000, Heartbeat: tempFile(t)}, perm(policy.WorkspaceWrite))
	killRunner(t, r.Turn)
	w, err := e.Engine.WaitTurn(ctx(), engine.WaitRequest{SessionID: r.Session.ID, WaitSeconds: 5})
	if err != nil {
		t.Fatal(err)
	}
	if w.Turn.Status != store.StatusFailed || w.Turn.FailureReason != errs.ReasonRunnerCrashed {
		t.Fatalf("%+v", w.Turn)
	}
	waitGone(t, w.Turn.CLIPgid)
	next, err := tryStart(nil, e, "", sc{Final: "ok"}, perm(policy.WorkspaceWrite))
	if err != nil {
		t.Fatalf("crashed runner still blocks the cwd: %v", err)
	}
	wait(t, e.Engine, next.Session.ID, next.Turn.TurnID)
}

func TestStaleWriteHolderKilledBeforeNextWriteTurn(t *testing.T) {
	e := testutil.NewEnv(t)
	beat, rec := tempFile(t), tempFile(t)
	r := start(t, e, nil, "", sc{SleepMs: 60000, Heartbeat: beat}, perm(policy.WorkspaceWrite))
	killRunner(t, r.Turn) // the CLI is orphaned and keeps running
	// No Get/Wait in between: starting the next write turn must reconcile.
	next, err := tryStart(nil, e, "", sc{Record: rec, Final: "ok"}, perm(policy.WorkspaceWrite))
	if err != nil {
		t.Fatalf("stale holder blocked the next write turn: %v", err)
	}
	wait(t, e.Engine, next.Session.ID, next.Turn.TurnID)
	started := records(t, rec)[0].Start
	f, err := os.Open(beat)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var last int64
	sc2 := bufio.NewScanner(f)
	for sc2.Scan() {
		var n int64
		for _, c := range sc2.Text() {
			n = n*10 + int64(c-'0')
		}
		last = n
	}
	if last == 0 || last >= started {
		t.Fatalf("orphan was still writing (%d) when the new CLI started (%d)", last, started)
	}
	if platform.GroupAlive(loadTurn(t, r.Turn).CLIPgid) {
		t.Fatal("orphan CLI group survived")
	}
	if w, _ := e.Engine.WaitTurn(ctx(), engine.WaitRequest{SessionID: r.Session.ID, WaitSeconds: 1}); w.Turn.Status != store.StatusFailed || w.Turn.FailureReason != errs.ReasonRunnerCrashed {
		t.Fatalf("%+v", w.Turn)
	}
}

func TestCancelAfterRunnerCrashSendsNoSignal(t *testing.T) {
	e := testutil.NewEnv(t)
	r := start(t, e, nil, "", sc{SleepMs: 60000})
	killRunner(t, r.Turn)
	// Simulate PID reuse: the recorded runner pid now belongs to an unrelated process.
	helper := exec.Command("sleep", "60")
	if err := helper.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { helper.Process.Kill(); helper.Wait() }()
	cur := loadTurn(t, r.Turn)
	rewriteTurn(t, e, cur, func(x *store.Turn) { x.RunnerPID = helper.Process.Pid })

	res, err := e.Engine.CancelTurn(ctx(), engine.CancelRequest{SessionID: r.Session.ID})
	if err != nil || res.Turns[0].Status != store.StatusCancelled {
		t.Fatalf("%+v %v", res, err)
	}
	if err := syscall.Kill(helper.Process.Pid, 0); err != nil {
		t.Fatalf("the unrelated process was signalled: %v", err)
	}
	waitGone(t, cur.CLIPgid)
}

func TestLingeringStdoutHolderDoesNotHoldTurnOpen(t *testing.T) {
	e := testutil.NewEnv(t, func(o *testutil.Options) { o.ConfigExtra = "default_timeout_seconds = 60\n" })
	pidFile := tempFile(t)
	// The lingering child sits in its own session, outside the CLI's group, and
	// keeps the CLI's stdout open: only the runner's drain deadline releases the turn.
	r := start(t, e, nil, "", sc{Linger: true, LingerPid: pidFile, Final: "kept"})
	t.Cleanup(func() {
		if b, err := os.ReadFile(pidFile); err == nil {
			if pid, err := strconv.Atoi(string(b)); err == nil {
				syscall.Kill(pid, syscall.SIGKILL)
			}
		}
	})
	begin := time.Now()
	w, err := e.Engine.WaitTurn(ctx(), engine.WaitRequest{SessionID: r.Session.ID, TurnID: r.Turn.TurnID, WaitSeconds: 10})
	if err != nil {
		t.Fatal(err)
	}
	if w.Turn.Status != store.StatusCompleted || w.Output.Content != "kept" {
		t.Fatalf("turn did not finish while a child held stdout: %+v", w.Turn)
	}
	if took := time.Since(begin); took < 1500*time.Millisecond {
		t.Fatalf("finished in %v: the child was not holding stdout open", took)
	}
	b, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatalf("no lingering child was started: %v", err)
	}
	pid, _ := strconv.Atoi(string(b))
	if err := syscall.Kill(pid, 0); err != nil {
		t.Fatalf("the lingering child is gone, so the drain path was not exercised: %v", err)
	}
}

func TestCancelTurnHonoursContext(t *testing.T) {
	e := testutil.NewEnv(t, func(o *testutil.Options) { o.Grace = 5 * time.Second })
	ready := tempFile(t)
	r := start(t, e, nil, "", sc{Ready: ready, SleepMs: 60000, IgnoreTerm: true})
	waitFile(t, ready)
	c, cancel := contextWithTimeout(300 * time.Millisecond)
	defer cancel()
	begin := time.Now()
	if _, err := e.Engine.CancelTurn(c, engine.CancelRequest{SessionID: r.Session.ID, NoCascade: true}); err == nil {
		t.Fatal("an expired context was swallowed")
	}
	if took := time.Since(begin); took > 3*time.Second {
		t.Fatalf("CancelTurn ignored its context for %v", took)
	}
	// The cancellation itself still completes in the runner.
	w := wait(t, e.Engine, r.Session.ID, r.Turn.TurnID)
	if w.Turn.Status != store.StatusCancelled {
		t.Fatalf("%+v", w.Turn)
	}
}

// crashedTurn starts a turn, kills its runner and then its CLI group, so the
// turn.json says running with nothing left alive.
func crashedTurn(t *testing.T, e *testutil.Env) store.Turn {
	t.Helper()
	ready := tempFile(t)
	r := start(t, e, nil, "", sc{Ready: ready, SleepMs: 60000})
	waitFile(t, ready)
	killRunner(t, r.Turn)
	cur := loadTurn(t, r.Turn)
	syscall.Kill(-cur.CLIPgid, syscall.SIGKILL)
	waitGone(t, cur.CLIPgid)
	return cur
}

func rewriteTurn(t *testing.T, e *testutil.Env, tr store.Turn, mut func(*store.Turn)) {
	t.Helper()
	st, err := store.Open(e.Data)
	if err != nil {
		t.Fatal(err)
	}
	mut(&tr)
	if err := st.SaveTurn(tr); err != nil {
		t.Fatal(err)
	}
}

// bystander is an unrelated process in its own process group.
func bystander(t *testing.T) *exec.Cmd {
	t.Helper()
	c := exec.Command("sleep", "60")
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Process.Kill(); c.Wait() })
	return c
}

func assertCrashedAndAlive(t *testing.T, e *testutil.Env, tr store.Turn, b *exec.Cmd) {
	t.Helper()
	w, err := e.Engine.WaitTurn(ctx(), engine.WaitRequest{SessionID: tr.SessionID, WaitSeconds: 5})
	if err != nil {
		t.Fatal(err)
	}
	if w.Turn.Status != store.StatusFailed || w.Turn.FailureReason != errs.ReasonRunnerCrashed {
		t.Fatalf("%+v", w.Turn)
	}
	if !platform.GroupAlive(b.Process.Pid) {
		t.Fatal("an unrelated process group was killed")
	}
}

func TestReconcileKillsGroupWhoseLeaderIsGone(t *testing.T) {
	e := testutil.NewEnv(t)
	ready := tempFile(t)
	r := start(t, e, nil, "", sc{Ready: ready, SleepMs: 60000, Grandchild: true})
	waitFile(t, ready)
	killRunner(t, r.Turn)
	cur := loadTurn(t, r.Turn)
	// Kill only the CLI leader; its SIGTERM-ignoring grandchild keeps the group alive.
	syscall.Kill(cur.CLIPgid, syscall.SIGKILL)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := platform.ProcessIdentity(cur.CLIPgid); err != nil {
			break // leader reaped
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !platform.GroupAlive(cur.CLIPgid) {
		t.Skip("the group did not outlive its leader on this system")
	}
	w, err := e.Engine.WaitTurn(ctx(), engine.WaitRequest{SessionID: r.Session.ID, WaitSeconds: 5})
	if err != nil || w.Turn.FailureReason != errs.ReasonRunnerCrashed {
		t.Fatalf("%+v %v", w.Turn, err)
	}
	waitGone(t, cur.CLIPgid)
}

func TestReconcileDoesNotKillWithoutRecordedIdentity(t *testing.T) {
	e := testutil.NewEnv(t)
	tr := crashedTurn(t, e)
	b := bystander(t)
	rewriteTurn(t, e, tr, func(x *store.Turn) { x.CLIPgid = b.Process.Pid; x.CLIIdentity = "" })
	assertCrashedAndAlive(t, e, tr, b)
}

func TestReconcileDoesNotKillReusedProcessGroup(t *testing.T) {
	for name, mutate := range map[string]func(id string) string{
		"different start time": func(id string) string { return platform.IdentityBootPart(id) + "|1" },
		"different boot":       func(id string) string { return "another-boot|" + id[len(platform.IdentityBootPart(id))+1:] },
	} {
		t.Run(name, func(t *testing.T) {
			e := testutil.NewEnv(t)
			tr := crashedTurn(t, e)
			b := bystander(t)
			id, err := platform.ProcessIdentity(b.Process.Pid)
			if err != nil {
				t.Fatal(err)
			}
			rewriteTurn(t, e, tr, func(x *store.Turn) { x.CLIPgid = b.Process.Pid; x.CLIIdentity = mutate(id) })
			assertCrashedAndAlive(t, e, tr, b)
		})
	}
}

func TestCancelDoesNotSignalAReusedRunnerPid(t *testing.T) {
	e := testutil.NewEnv(t)
	r := start(t, e, nil, "", sc{Ready: tempFile(t), SleepMs: 60000})
	killRunner(t, r.Turn)
	cur := loadTurn(t, r.Turn)
	if cur.RunnerIdentity == "" {
		t.Fatal("the runner did not record its identity")
	}
	helper := bystander(t)
	rewriteTurn(t, e, cur, func(x *store.Turn) { x.RunnerPID = helper.Process.Pid })

	// A concurrent reconcile holds the session lock, so cancel cannot tell the runner is dead.
	st, _ := store.Open(e.Data)
	lock, ok, err := st.TryLockSession(r.Session.ID)
	if err != nil || !ok {
		t.Fatalf("%v %v", ok, err)
	}
	go func() {
		time.Sleep(400 * time.Millisecond)
		lock.Close()
	}()
	res, err := e.Engine.CancelTurn(ctx(), engine.CancelRequest{SessionID: r.Session.ID})
	if err != nil || res.Turns[0].Status != store.StatusCancelled {
		t.Fatalf("%+v %v", res, err)
	}
	if err := syscall.Kill(helper.Process.Pid, 0); err != nil {
		t.Fatalf("the process that reused the runner pid was signalled: %v", err)
	}
	waitGone(t, cur.CLIPgid)
}

func TestCancelUsesTheFiveSecondGrace(t *testing.T) {
	e := testutil.NewEnv(t, func(o *testutil.Options) { o.Grace = -1 })
	ready := tempFile(t)
	r := start(t, e, nil, "", sc{Ready: ready, SleepMs: 60000, IgnoreTerm: true})
	waitFile(t, ready)
	begin := time.Now()
	res, err := e.Engine.CancelTurn(ctx(), engine.CancelRequest{SessionID: r.Session.ID, NoCascade: true})
	if err != nil || res.Turns[0].Status != store.StatusCancelled {
		t.Fatalf("%+v %v", res, err)
	}
	if took := time.Since(begin); took < 4800*time.Millisecond || took > 8*time.Second {
		t.Fatalf("a TERM-ignoring CLI should be killed after about 5s, cancel took %v", took)
	}
	waitGone(t, res.Turns[0].CLIPgid)
}

func TestCancelOfAnOlderFinishedTurnDoesNotCascade(t *testing.T) {
	e := testutil.NewEnv(t)
	first := start(t, e, nil, "", sc{Final: "one"})
	wait(t, e.Engine, first.Session.ID, first.Turn.TurnID)
	cwd := e.Dir("kids")
	ready := []string{tempFile(t), tempFile(t)}
	child := sc{Ready: ready[1], SleepMs: 60000}.JSON()
	t2, err := e.Engine.ContinueSession(ctx(), engine.ContinueRequest{SessionID: first.Session.ID,
		Prompt: sc{Ready: ready[0], SleepMs: 60000, Delegate: asyncDelegate(child, cwd)}.JSON()})
	if err != nil {
		t.Fatal(err)
	}
	waitFile(t, ready[0])
	waitFile(t, ready[1])

	res, err := e.Engine.CancelTurn(ctx(), engine.CancelRequest{SessionID: first.Session.ID, TurnID: first.Turn.TurnID})
	if err != nil || len(res.Turns) != 1 || res.Turns[0].Status != store.StatusCompleted {
		t.Fatalf("%+v %v", res, err)
	}
	ls, _ := e.Engine.ListSessions(ctx(), engine.ListFilter{})
	for _, s := range ls {
		if s.LatestStatus != store.StatusRunning && s.Session.ID != first.Session.ID {
			t.Fatalf("child %s was cancelled by cancelling an older turn", s.Session.ID)
		}
	}
	w, _ := e.Engine.WaitTurn(ctx(), engine.WaitRequest{SessionID: first.Session.ID, TurnID: t2.TurnID, WaitSeconds: 1})
	if w.Turn.Status != store.StatusRunning {
		t.Fatalf("the running turn was touched: %s", w.Turn.Status)
	}
	// Cancelling the latest turn still cascades.
	res, err = e.Engine.CancelTurn(ctx(), engine.CancelRequest{SessionID: first.Session.ID})
	if err != nil || len(res.Turns) != 2 {
		t.Fatalf("%+v %v", res, err)
	}
}

func TestNewWriteTurnWaitsForAConcurrentReconcileOfTheCrashedHolder(t *testing.T) {
	e := testutil.NewEnv(t)
	beat, rec := tempFile(t), tempFile(t)
	ready := tempFile(t)
	a := start(t, e, nil, "", sc{Ready: ready, SleepMs: 60000, Heartbeat: beat}, perm(policy.WorkspaceWrite))
	waitFile(t, ready)
	killRunner(t, a.Turn)

	// Another process is reconciling A: it holds A's session lock for a while.
	st, _ := store.Open(e.Data)
	var lock *store.Lock
	for deadline := time.Now().Add(5 * time.Second); lock == nil; time.Sleep(10 * time.Millisecond) {
		l, ok, err := st.TryLockSession(a.Session.ID)
		if err != nil {
			t.Fatal(err)
		}
		if ok {
			lock = l
		} else if time.Now().After(deadline) {
			t.Fatal("the killed runner never released its lock")
		}
	}
	go func() {
		time.Sleep(500 * time.Millisecond)
		lock.Close()
	}()
	b, err := tryStart(nil, e, "", sc{Record: rec, Final: "ok"}, perm(policy.WorkspaceWrite))
	if err != nil {
		t.Fatalf("new write turn failed: %v", err)
	}
	wait(t, e.Engine, b.Session.ID, b.Turn.TurnID)
	started := records(t, rec)[0].Start
	data, _ := os.ReadFile(beat)
	var last int64
	for _, l := range strings.Fields(string(data)) {
		var n int64
		for _, c := range l {
			n = n*10 + int64(c-'0')
		}
		last = n
	}
	if last == 0 || last >= started {
		t.Fatalf("the orphan was still writing (%d) when the new CLI started (%d)", last, started)
	}
}

func TestCancelWithAnExpiredContextDoesNotCascade(t *testing.T) {
	e := testutil.NewEnv(t)
	parent, turns := tree(t, e)
	c, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := e.Engine.CancelTurn(c, engine.CancelRequest{SessionID: parent.Session.ID}); err == nil {
		t.Fatal("an expired context was not reported")
	}
	for sid, tr := range turns {
		if sid != parent.Session.ID && !platform.GroupAlive(tr.CLIPgid) {
			t.Fatalf("descendant %s was cancelled after the context expired", sid)
		}
	}
	e.Engine.CancelTurn(ctx(), engine.CancelRequest{SessionID: parent.Session.ID})
}
