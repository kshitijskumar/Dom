package engine_test

import (
	"testing"
	"time"

	"github.com/kshitijskumar/dom/internal/engine"
	"github.com/kshitijskumar/dom/internal/errs"
	"github.com/kshitijskumar/dom/internal/policy"
	"github.com/kshitijskumar/dom/internal/store"
	"github.com/kshitijskumar/dom/internal/testutil"
)

func TestConcurrentReadOnlyTurnsShareCwd(t *testing.T) {
	e := testutil.NewEnv(t)
	ready := []string{tempFile(t), tempFile(t)}
	a := start(t, e, nil, "", sc{Ready: ready[0], SleepMs: 600})
	b := start(t, e, nil, "", sc{Ready: ready[1], SleepMs: 600})
	waitFile(t, ready[0])
	waitFile(t, ready[1]) // both CLIs running at once
	for _, r := range []engine.StartResult{a, b} {
		if w := wait(t, e.Engine, r.Session.ID, r.Turn.TurnID); w.Turn.Status != store.StatusCompleted {
			t.Fatalf("%+v", w.Turn)
		}
	}
}

func TestWriteLockConflictAndHandoff(t *testing.T) {
	e := testutil.NewEnv(t)
	ready := tempFile(t)
	first := start(t, e, nil, "", sc{Ready: ready, SleepMs: 800}, perm(policy.WorkspaceWrite))
	waitFile(t, ready)
	_, err := tryStart(nil, e, "", sc{}, perm(policy.WorkspaceWrite))
	var ee *errs.Error
	if errs.CodeOf(err) != errs.CodeWriteLocked {
		t.Fatalf("got %v", err)
	}
	ee = err.(*errs.Error)
	if ee.Holder == nil || ee.Holder.SessionID != first.Session.ID || ee.Holder.TurnID != first.Turn.TurnID {
		t.Fatalf("holder %+v", ee.Holder)
	}
	// A read-only turn is unaffected, and a different cwd runs in parallel.
	if _, err := tryStart(nil, e, "", sc{}); err != nil {
		t.Fatalf("read-only blocked: %v", err)
	}
	if _, err := tryStart(nil, e, e.Dir("elsewhere"), sc{}, perm(policy.WorkspaceWrite)); err != nil {
		t.Fatalf("other cwd blocked: %v", err)
	}
	wait(t, e.Engine, first.Session.ID, first.Turn.TurnID)
	// Immediately after completion the next write turn must start.
	second, err := tryStart(nil, e, "", sc{Final: "again"}, perm(policy.WorkspaceWrite))
	if err != nil {
		t.Fatalf("write lock not released on completion: %v", err)
	}
	wait(t, e.Engine, second.Session.ID, second.Turn.TurnID)
}

func TestWriteLockReleasedByFailureTimeoutAndCancel(t *testing.T) {
	e := testutil.NewEnv(t, func(o *testutil.Options) { o.ConfigExtra = "default_timeout_seconds = 1\n" })
	next := func(what string) {
		t.Helper()
		r, err := tryStart(nil, e, "", sc{Final: "next"}, perm(policy.WorkspaceWrite))
		if err != nil {
			t.Fatalf("after %s: %v", what, err)
		}
		wait(t, e.Engine, r.Session.ID, r.Turn.TurnID)
	}
	f := start(t, e, nil, "", sc{Exit: 1}, perm(policy.WorkspaceWrite))
	if w := wait(t, e.Engine, f.Session.ID, f.Turn.TurnID); w.Turn.Status != store.StatusFailed || w.Turn.FailureReason != errs.ReasonCLIError {
		t.Fatalf("%+v", w.Turn)
	}
	next("failure")

	to := start(t, e, nil, "", sc{SleepMs: 30000}, perm(policy.WorkspaceWrite))
	if w := wait(t, e.Engine, to.Session.ID, to.Turn.TurnID); w.Turn.Status != store.StatusTimedOut {
		t.Fatalf("%+v", w.Turn)
	}
	next("timeout")

	c := start(t, e, nil, "", sc{SleepMs: 30000}, perm(policy.WorkspaceWrite))
	res, err := e.Engine.CancelTurn(ctx(), engine.CancelRequest{SessionID: c.Session.ID})
	if err != nil || res.Turns[0].Status != store.StatusCancelled {
		t.Fatalf("%+v %v", res, err)
	}
	next("cancel")
}

func TestSpawnFailureLeavesNothingBehind(t *testing.T) {
	e := testutil.NewEnv(t)
	bad := e.NewEngine(testutil.Options{RunnerPath: "/nonexistent/runner"})
	_, err := tryStart(bad, e, "", sc{}, perm(policy.WorkspaceWrite))
	if errs.CodeOf(err) != errs.CodeSpawnFailed {
		t.Fatalf("got %v", err)
	}
	if ls, _ := e.Engine.ListSessions(ctx(), engine.ListFilter{}); len(ls) != 0 {
		t.Fatalf("sessions left: %+v", ls)
	}
	if ls, _ := e.Engine.ListSessions(ctx(), engine.ListFilter{Cwd: e.Cwd}); len(ls) != 0 {
		t.Fatalf("cwd index left: %+v", ls)
	}
	r := start(t, e, nil, "", sc{Final: "fine"}, perm(policy.WorkspaceWrite))
	wait(t, e.Engine, r.Session.ID, r.Turn.TurnID)

	// On continue the failed turn is kept as history and the locks are free.
	_, err = bad.ContinueSession(ctx(), engine.ContinueRequest{SessionID: r.Session.ID, Prompt: "x"})
	if errs.CodeOf(err) != errs.CodeSpawnFailed {
		t.Fatalf("got %v", err)
	}
	sd, _ := e.Engine.GetSession(ctx(), r.Session.ID)
	if len(sd.Turns) != 2 || sd.Turns[1].Status != store.StatusFailed || sd.Turns[1].FailureReason != errs.ReasonSpawnFailed {
		t.Fatalf("%+v", sd.Turns)
	}
	t3, err := e.Engine.ContinueSession(ctx(), engine.ContinueRequest{SessionID: r.Session.ID, Prompt: sc{Final: "recovered"}.JSON()})
	if err != nil {
		t.Fatalf("locks not free after spawn failure: %v", err)
	}
	if w := wait(t, e.Engine, r.Session.ID, t3.TurnID); w.Output.Content != "recovered" {
		t.Fatalf("%+v", w)
	}
}

func TestContinueWaitsOutAReconcileOfACrashedRunner(t *testing.T) {
	e := testutil.NewEnv(t)
	r := start(t, e, nil, "", sc{})
	wait(t, e.Engine, r.Session.ID, r.Turn.TurnID)
	t2, err := e.Engine.ContinueSession(ctx(), engine.ContinueRequest{SessionID: r.Session.ID, Prompt: sc{Ready: tempFile(t), SleepMs: 60000}.JSON()})
	if err != nil {
		t.Fatal(err)
	}
	killRunner(t, t2)

	// Another process is mid-reconcile: it holds the session lock for a moment.
	st, _ := store.Open(e.Data)
	var lock *store.Lock
	for deadline := time.Now().Add(5 * time.Second); lock == nil; time.Sleep(10 * time.Millisecond) {
		l, ok, err := st.TryLockSession(r.Session.ID)
		if err != nil {
			t.Fatal(err)
		}
		if ok {
			lock = l
		} else if time.Now().After(deadline) {
			t.Fatal("the killed runner never released the lock")
		}
	}
	go func() {
		time.Sleep(400 * time.Millisecond)
		lock.Close()
	}()
	t3, err := e.Engine.ContinueSession(ctx(), engine.ContinueRequest{SessionID: r.Session.ID, Prompt: sc{Final: "after"}.JSON()})
	if err != nil {
		t.Fatalf("continue failed instead of waiting out the reconcile: %v", err)
	}
	if w := wait(t, e.Engine, r.Session.ID, t3.TurnID); w.Output.Content != "after" {
		t.Fatalf("%+v", w)
	}
}

func TestWriteLockWaitsOutAHolderThatHasNotRecordedItself(t *testing.T) {
	e := testutil.NewEnv(t)
	st, _ := store.Open(e.Data)
	lock, ok, _, err := st.TryLockCwd(e.Cwd) // held, but write.lock.json is empty
	if err != nil || !ok {
		t.Fatalf("%v %v", ok, err)
	}
	go func() {
		time.Sleep(300 * time.Millisecond)
		lock.Close()
	}()
	r, err := tryStart(nil, e, "", sc{Final: "ok"}, perm(policy.WorkspaceWrite))
	if err != nil {
		t.Fatalf("spurious write_locked while the holder was still launching: %v", err)
	}
	wait(t, e.Engine, r.Session.ID, r.Turn.TurnID)
}

func TestWriteLockIgnoresAHolderNamingAPrunedTurn(t *testing.T) {
	e := testutil.NewEnv(t)
	st, _ := store.Open(e.Data)
	lock, ok, _, err := st.TryLockCwd(e.Cwd)
	if err != nil || !ok {
		t.Fatalf("%v %v", ok, err)
	}
	ghost, _ := store.NewSessionID()
	if err := st.WriteHolder(e.Cwd, store.LockHolder{SessionID: ghost, TurnID: store.TurnID(ghost, 1)}); err != nil {
		t.Fatal(err)
	}
	go func() {
		time.Sleep(300 * time.Millisecond)
		lock.Close()
	}()
	r, err := tryStart(nil, e, "", sc{Final: "ok"}, perm(policy.WorkspaceWrite))
	if err != nil {
		t.Fatalf("spurious write_locked blaming a deleted session: %v", err)
	}
	wait(t, e.Engine, r.Session.ID, r.Turn.TurnID)
}
