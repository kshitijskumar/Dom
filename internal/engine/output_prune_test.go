package engine_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kshitijskumar/dom/internal/engine"
	"github.com/kshitijskumar/dom/internal/errs"
	"github.com/kshitijskumar/dom/internal/store"
	"github.com/kshitijskumar/dom/internal/testutil"
)

func TestOutputPaginationAndInlineCap(t *testing.T) {
	e := testutil.NewEnv(t)
	const size = 200 << 10
	r := start(t, e, nil, "", sc{FinalSize: size})
	w := wait(t, e.Engine, r.Session.ID, r.Turn.TurnID)
	if int(w.Output.TotalBytes) != size || len(w.Output.Content) != 32768 || !w.Output.Truncated || w.Output.NextOffset != 32768 {
		t.Fatalf("inline: total=%d len=%d truncated=%v next=%d", w.Output.TotalBytes, len(w.Output.Content), w.Output.Truncated, w.Output.NextOffset)
	}
	var got strings.Builder
	var off int64
	for {
		sl, err := e.Engine.ReadOutput(ctx(), engine.ReadRequest{SessionID: r.Session.ID, TurnID: r.Turn.TurnID, Offset: off, MaxBytes: 32768})
		if err != nil {
			t.Fatal(err)
		}
		got.WriteString(sl.Content)
		if !sl.Truncated {
			break
		}
		off = sl.NextOffset
	}
	want, _ := os.ReadFile(w.Turn.OutputPath)
	if got.String() != string(want) || len(want) != size {
		t.Fatalf("reassembled %d bytes, file has %d", got.Len(), len(want))
	}
	sl, err := e.Engine.ReadOutput(ctx(), engine.ReadRequest{SessionID: r.Session.ID, Offset: size + 10})
	if err != nil || sl.Content != "" || sl.NextOffset != size {
		t.Fatalf("past end: %+v %v", sl, err)
	}
	if _, err := e.Engine.ReadOutput(ctx(), engine.ReadRequest{SessionID: r.Session.ID, Offset: -1}); errs.CodeOf(err) != errs.CodeInvalidRequest {
		t.Fatalf("negative offset: %v", err)
	}
	if _, err := e.Engine.ReadOutput(ctx(), engine.ReadRequest{SessionID: r.Session.ID, TurnID: r.Session.ID + "-5"}); errs.CodeOf(err) != errs.CodeNotFound {
		t.Fatalf("unknown turn: %v", err)
	}
}

func TestInlineCapFromConfig(t *testing.T) {
	e := testutil.NewEnv(t, func(o *testutil.Options) { o.ConfigExtra = "max_inline_output_bytes = 10\n" })
	r := start(t, e, nil, "", sc{Final: "0123456789abcdef"})
	w := wait(t, e.Engine, r.Session.ID, r.Turn.TurnID)
	if w.Output.Content != "0123456789" || !w.Output.Truncated || w.Output.TotalBytes != 16 {
		t.Fatalf("%+v", w.Output)
	}
}

func sessionDirExists(e *testutil.Env, sid string) bool {
	_, err := os.Stat(filepath.Join(e.Data, "sessions", sid))
	return err == nil
}

func TestPrune(t *testing.T) {
	e := testutil.NewEnv(t)
	old := start(t, e, nil, "", sc{})
	wait(t, e.Engine, old.Session.ID, old.Turn.TurnID)
	running := start(t, e, nil, e.Dir("busy"), sc{Ready: tempFile(t), SleepMs: 4000})
	recent := start(t, e, nil, e.Dir("recent"), sc{})
	wait(t, e.Engine, recent.Session.ID, recent.Turn.TurnID)

	// Age: only `old` and `running` are older than retention.
	future := agedEngine(e)
	// `recent` must look fresh: rewrite its activity to the aged clock.
	touch(t, e, recent.Session.ID, time.Now().Add(39*24*time.Hour))

	res, err := future.Prune(ctx(), engine.PruneRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Removed) != 1 || res.Removed[0] != old.Session.ID {
		t.Fatalf("removed %v", res.Removed)
	}
	if len(res.Skipped) != 1 || res.Skipped[0] != running.Session.ID {
		t.Fatalf("skipped %v", res.Skipped)
	}
	if sessionDirExists(e, old.Session.ID) || !sessionDirExists(e, running.Session.ID) || !sessionDirExists(e, recent.Session.ID) {
		t.Fatal("wrong sessions pruned")
	}
	if ls, _ := e.Engine.ListSessions(ctx(), engine.ListFilter{Cwd: e.Cwd}); len(ls) != 0 {
		t.Fatalf("cwd marker of the pruned session remains: %+v", ls)
	}
	if _, err := e.Engine.GetSession(ctx(), old.Session.ID); errs.CodeOf(err) != errs.CodeNotFound {
		t.Fatalf("pruned session: %v", err)
	}
	wait(t, e.Engine, running.Session.ID, running.Turn.TurnID)
}

func TestLazyPruneAtMostOncePerHour(t *testing.T) {
	e := testutil.NewEnv(t)
	base := time.Now().Add(40 * 24 * time.Hour)
	var offset time.Duration
	future := e.NewEngine(testutil.Options{Now: func() time.Time { return base.Add(offset) }})
	mk := func() engine.StartResult {
		r := start(t, e, nil, "", sc{})
		wait(t, e.Engine, r.Session.ID, r.Turn.TurnID)
		return r
	}
	a := mk()
	if _, err := tryStart(future, e, e.Dir("x"), sc{}); err != nil {
		t.Fatal(err)
	}
	if sessionDirExists(e, a.Session.ID) {
		t.Fatal("the first start did not prune the aged session")
	}
	b := mk()
	offset = 30 * time.Minute
	if _, err := tryStart(future, e, e.Dir("y"), sc{}); err != nil {
		t.Fatal(err)
	}
	if !sessionDirExists(e, b.Session.ID) {
		t.Fatal("pruned again within the hour")
	}
	offset = 61 * time.Minute
	if _, err := tryStart(future, e, e.Dir("z"), sc{}); err != nil {
		t.Fatal(err)
	}
	if sessionDirExists(e, b.Session.ID) {
		t.Fatal("did not prune again after an hour")
	}
}

// touch sets a session's last activity directly.
func touch(t *testing.T, e *testutil.Env, sid string, at time.Time) {
	t.Helper()
	st, err := store.Open(e.Data)
	if err != nil {
		t.Fatal(err)
	}
	s, err := st.LoadSession(sid)
	if err != nil {
		t.Fatal(err)
	}
	s.LastActivityAt = at
	if err := st.SaveSession(s); err != nil {
		t.Fatal(err)
	}
}

func TestLazyPruneIgnoresCallerContext(t *testing.T) {
	e := testutil.NewEnv(t)
	a := start(t, e, nil, "", sc{})
	wait(t, e.Engine, a.Session.ID, a.Turn.TurnID)
	future := agedEngine(e)
	cctx, cancel := context.WithCancel(context.Background())
	cancel()
	r, err := future.StartSession(cctx, engine.StartRequest{Prompt: sc{}.JSON(), Cwd: e.Dir("z"), Model: "fake-fast"})
	if err != nil {
		t.Fatal(err)
	}
	wait(t, future, r.Session.ID, r.Turn.TurnID)
	if sessionDirExists(e, a.Session.ID) {
		t.Fatal("a cancelled first caller spent the lazy prune")
	}
}

func TestPruneRemovesLeftoverSessionDirs(t *testing.T) {
	e := testutil.NewEnv(t)
	st, err := store.Open(e.Data)
	if err != nil {
		t.Fatal(err)
	}
	mk := func(age time.Duration) string {
		sid, _ := store.NewSessionID()
		if err := st.CreateSession(sid); err != nil {
			t.Fatal(err)
		}
		at := time.Now().Add(-age)
		os.Chtimes(st.SessionDir(sid), at, at)
		return sid
	}
	stale, fresh, locked := mk(2*time.Hour), mk(5*time.Minute), mk(2*time.Hour)
	l, ok, err := st.TryLockSession(locked)
	if err != nil || !ok {
		t.Fatalf("%v %v", ok, err)
	}
	defer l.Close()
	os.Chtimes(st.SessionDir(locked), time.Now().Add(-2*time.Hour), time.Now().Add(-2*time.Hour))

	res, err := e.Engine.Prune(ctx(), engine.PruneRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Removed) != 1 || res.Removed[0] != stale {
		t.Fatalf("removed %v", res.Removed)
	}
	if sessionDirExists(e, stale) || !sessionDirExists(e, fresh) || !sessionDirExists(e, locked) {
		t.Fatal("wrong leftover directories pruned")
	}
}

func TestPruneRemovesDanglingCwdMarkers(t *testing.T) {
	e := testutil.NewEnv(t)
	st, _ := store.Open(e.Data)
	ghost, _ := store.NewSessionID()
	if err := st.AddCwdIndex(e.Cwd, ghost); err != nil {
		t.Fatal(err)
	}
	live := start(t, e, nil, "", sc{})
	wait(t, e.Engine, live.Session.ID, live.Turn.TurnID)
	if _, err := e.Engine.Prune(ctx(), engine.PruneRequest{}); err != nil {
		t.Fatal(err)
	}
	ids, _ := st.SessionIDsByCwd(e.Cwd)
	if len(ids) != 1 || ids[0] != live.Session.ID {
		t.Fatalf("markers after prune: %v", ids)
	}
	// The cwd directory and its lock file stay.
	if _, ok, _, err := st.TryLockCwd(e.Cwd); err != nil || !ok {
		t.Fatalf("cwd lock: %v %v", ok, err)
	}
}

func TestPruneKeepsSessionsWithHugeRetention(t *testing.T) {
	e := testutil.NewEnv(t, func(o *testutil.Options) { o.ConfigExtra = "retention_days = 1000000\n" })
	r := start(t, e, nil, "", sc{})
	wait(t, e.Engine, r.Session.ID, r.Turn.TurnID)
	future := e.NewEngine(testutil.Options{Now: func() time.Time { return time.Now().Add(400 * 24 * time.Hour) }})
	res, err := future.Prune(ctx(), engine.PruneRequest{})
	if err != nil || len(res.Removed) != 0 || !sessionDirExists(e, r.Session.ID) {
		t.Fatalf("removed %v err %v", res.Removed, err)
	}
}

func TestPruneLeavesUnreadableSessionAlone(t *testing.T) {
	e := testutil.NewEnv(t)
	r := start(t, e, nil, "", sc{})
	wait(t, e.Engine, r.Session.ID, r.Turn.TurnID)
	dir := filepath.Join(e.Data, "sessions", r.Session.ID)
	// A session.json that cannot be decoded, in a directory idle for hours.
	if err := os.WriteFile(filepath.Join(dir, "session.json"), []byte(`{"max_child_permission":"admin"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-3 * time.Hour)
	os.Chtimes(dir, old, old)
	res, err := e.Engine.Prune(ctx(), engine.PruneRequest{})
	if err != nil || len(res.Removed) != 0 || !sessionDirExists(e, r.Session.ID) {
		t.Fatalf("removed %v err %v", res.Removed, err)
	}
}

func agedEngine(e *testutil.Env) *engine.Engine {
	return e.NewEngine(testutil.Options{Now: func() time.Time { return time.Now().Add(40 * 24 * time.Hour) }})
}

func TestInvalidStartDoesNotPrune(t *testing.T) {
	e := testutil.NewEnv(t)
	a := start(t, e, nil, "", sc{})
	wait(t, e.Engine, a.Session.ID, a.Turn.TurnID)
	future := agedEngine(e)
	for name, mut := range map[string]func(*engine.StartRequest){
		"empty prompt":  func(r *engine.StartRequest) { r.Prompt = "" },
		"bad cwd":       func(r *engine.StartRequest) { r.Cwd = "/no/such/dir" },
		"unknown alias": func(r *engine.StartRequest) { r.Model = "nope" },
	} {
		if _, err := tryStart(future, e, "", sc{}, mut); err == nil {
			t.Fatalf("%s: expected an error", name)
		}
		if !sessionDirExists(e, a.Session.ID) {
			t.Fatalf("%s: a rejected start pruned", name)
		}
	}
	// The rejected starts did not spend the hourly prune.
	if _, err := tryStart(future, e, e.Dir("ok"), sc{}); err != nil {
		t.Fatal(err)
	}
	if sessionDirExists(e, a.Session.ID) {
		t.Fatal("a valid start did not prune")
	}
}

func TestStartDoesNotWaitForARunningPrune(t *testing.T) {
	e := testutil.NewEnv(t)
	a := start(t, e, nil, "", sc{})
	wait(t, e.Engine, a.Session.ID, a.Turn.TurnID)
	future := agedEngine(e)
	release := future.HoldPrune()
	done := make(chan error, 1)
	go func() { _, err := tryStart(future, e, e.Dir("busy"), sc{}); done <- err }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("StartSession waited for the running prune")
	}
	if !sessionDirExists(e, a.Session.ID) {
		t.Fatal("a start that skipped the prune still pruned")
	}
	release()
	if _, err := tryStart(future, e, e.Dir("later"), sc{}); err != nil {
		t.Fatal(err)
	}
	if sessionDirExists(e, a.Session.ID) {
		t.Fatal("the skipped prune was not retried by the next start")
	}
}

func TestPruneDryRunRemovesNothing(t *testing.T) {
	e := testutil.NewEnv(t)
	a := start(t, e, nil, "", sc{})
	wait(t, e.Engine, a.Session.ID, a.Turn.TurnID)
	st, _ := store.Open(e.Data)
	stale, _ := store.NewSessionID()
	if err := st.CreateSession(stale); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * time.Hour)
	os.Chtimes(st.SessionDir(stale), old, old)

	res, err := agedEngine(e).Prune(ctx(), engine.PruneRequest{DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Removed) != 2 {
		t.Fatalf("would remove %v", res.Removed)
	}
	if !sessionDirExists(e, a.Session.ID) || !sessionDirExists(e, stale) {
		t.Fatal("a dry run removed a session")
	}
}

func TestPruneOlderThanOverridesRetention(t *testing.T) {
	e := testutil.NewEnv(t)
	a := start(t, e, nil, "", sc{})
	wait(t, e.Engine, a.Session.ID, a.Turn.TurnID)
	res, err := e.Engine.Prune(ctx(), engine.PruneRequest{})
	if err != nil || len(res.Removed) != 0 {
		t.Fatalf("default prune: %v %v", res, err)
	}
	time.Sleep(5 * time.Millisecond)
	res, err = e.Engine.Prune(ctx(), engine.PruneRequest{OlderThan: time.Millisecond})
	if err != nil || len(res.Removed) != 1 || sessionDirExists(e, a.Session.ID) {
		t.Fatalf("older-than prune: %v %v", res, err)
	}
}

func TestPruneSessionIgnoresAgeAndReportsNotFound(t *testing.T) {
	e := testutil.NewEnv(t)
	a := start(t, e, nil, "", sc{})
	wait(t, e.Engine, a.Session.ID, a.Turn.TurnID)
	b := start(t, e, nil, e.Dir("b"), sc{})
	wait(t, e.Engine, b.Session.ID, b.Turn.TurnID)
	res, err := e.Engine.Prune(ctx(), engine.PruneRequest{SessionID: a.Session.ID})
	if err != nil || len(res.Removed) != 1 || res.Removed[0] != a.Session.ID {
		t.Fatalf("%v %v", res, err)
	}
	if sessionDirExists(e, a.Session.ID) || !sessionDirExists(e, b.Session.ID) {
		t.Fatal("wrong session removed")
	}
	missing, _ := store.NewSessionID()
	if _, err := e.Engine.Prune(ctx(), engine.PruneRequest{SessionID: missing}); errs.CodeOf(err) != errs.CodeNotFound {
		t.Fatalf("missing session: %v", err)
	}
}

func TestPruneSessionSkipsRunning(t *testing.T) {
	e := testutil.NewEnv(t)
	r := start(t, e, nil, "", sc{Ready: tempFile(t), SleepMs: 4000})
	res, err := e.Engine.Prune(ctx(), engine.PruneRequest{SessionID: r.Session.ID})
	if err != nil || len(res.Removed) != 0 || len(res.Skipped) != 1 || !sessionDirExists(e, r.Session.ID) {
		t.Fatalf("%v %v", res, err)
	}
	wait(t, e.Engine, r.Session.ID, r.Turn.TurnID)
}

func TestPruneReportsRemovalFailure(t *testing.T) {
	e := testutil.NewEnv(t)
	a := start(t, e, nil, "", sc{})
	wait(t, e.Engine, a.Session.ID, a.Turn.TurnID)
	dir := filepath.Join(e.Data, "sessions")
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(dir, 0o700)
	res, err := e.Engine.Prune(ctx(), engine.PruneRequest{SessionID: a.Session.ID})
	if err == nil || len(res.Removed) != 0 {
		t.Fatalf("removal failure not reported: %v %v", res, err)
	}
}
