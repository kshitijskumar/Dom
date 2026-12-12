package engine_test

import (
	"context"
	"encoding/json"
	"os"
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

func TestMain(m *testing.M) {
	code := m.Run()
	testutil.Cleanup()
	os.Exit(code)
}

type sc = fakeprovider.Script

func ctx() context.Context { return context.Background() }

func start(t *testing.T, e *testutil.Env, eng *engine.Engine, cwd string, s sc, mut ...func(*engine.StartRequest)) engine.StartResult {
	t.Helper()
	res, err := tryStart(eng, e, cwd, s, mut...)
	if err != nil {
		t.Fatalf("StartSession: %v", err)
	}
	return res
}

func tryStart(eng *engine.Engine, e *testutil.Env, cwd string, s sc, mut ...func(*engine.StartRequest)) (engine.StartResult, error) {
	if eng == nil {
		eng = e.Engine
	}
	if cwd == "" {
		cwd = e.Cwd
	}
	req := engine.StartRequest{Prompt: s.JSON(), Cwd: cwd, Model: "fake-fast"}
	for _, m := range mut {
		m(&req)
	}
	return eng.StartSession(ctx(), req)
}

func perm(p policy.Tier) func(*engine.StartRequest) {
	return func(r *engine.StartRequest) { r.Permissions = p }
}

func wait(t *testing.T, eng *engine.Engine, sid, tid string) engine.WaitResult {
	t.Helper()
	for i := 0; i < 20; i++ {
		w, err := eng.WaitTurn(ctx(), engine.WaitRequest{SessionID: sid, TurnID: tid, WaitSeconds: 5})
		if err != nil {
			t.Fatalf("WaitTurn: %v", err)
		}
		if w.Turn.Status.Terminal() {
			return w
		}
	}
	t.Fatal("turn did not finish")
	return engine.WaitResult{}
}

func tempFile(t *testing.T) string { return filepath.Join(t.TempDir(), "f") }

func records(t *testing.T, path string) []fakeprovider.Invocation {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read record: %v", err)
	}
	var out []fakeprovider.Invocation
	for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		var inv fakeprovider.Invocation
		if err := json.Unmarshal([]byte(l), &inv); err != nil {
			t.Fatal(err)
		}
		out = append(out, inv)
	}
	return out
}

func waitFile(t *testing.T, path string) {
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

func waitGone(t *testing.T, pgid int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if !platform.GroupAlive(pgid) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("process group %d still alive", pgid)
}

func killRunner(t *testing.T, turn store.Turn) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		d := loadTurn(t, turn)
		if d.RunnerPID > 0 && d.CLIPgid > 0 {
			if err := syscall.Kill(d.RunnerPID, syscall.SIGKILL); err != nil {
				t.Fatal(err)
			}
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("runner never started its CLI")
}

func loadTurn(t *testing.T, turn store.Turn) store.Turn {
	t.Helper()
	st, err := store.Open(filepath.Join(os.Getenv("XDG_DATA_HOME"), "dom"))
	if err != nil {
		t.Fatal(err)
	}
	d, err := st.LoadTurn(turn.SessionID, turn.TurnNumber)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func itoa(n int) string { return strconv.Itoa(n) }

func delegateTo(prompt, cwd string, perm policy.Tier) *fakeprovider.Delegate {
	return &fakeprovider.Delegate{Prompt: prompt, Cwd: cwd, Model: "fake-fast", Permissions: perm}
}

// holdSessionLock waits for a killed runner to release the session lock, then
// holds it for d, as a concurrent reconciler in another process would.
func holdSessionLock(t *testing.T, e *testutil.Env, sid string, d time.Duration) {
	t.Helper()
	st, err := store.Open(e.Data)
	if err != nil {
		t.Fatal(err)
	}
	var lock *store.Lock
	for deadline := time.Now().Add(5 * time.Second); lock == nil; time.Sleep(10 * time.Millisecond) {
		l, ok, err := st.TryLockSession(sid)
		if err != nil {
			t.Fatal(err)
		}
		if ok {
			lock = l
		} else if time.Now().After(deadline) {
			t.Fatal("the session lock was never released")
		}
	}
	go func() {
		time.Sleep(d)
		lock.Close()
	}()
}

// lastHeartbeat returns the last timestamp a fake CLI wrote to its heartbeat file.
func lastHeartbeat(t *testing.T, path string) int64 {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var last int64
	for _, f := range strings.Fields(string(data)) {
		n, err := strconv.ParseInt(f, 10, 64)
		if err != nil {
			t.Fatalf("bad heartbeat %q", f)
		}
		last = n
	}
	return last
}

func TestPerTurnTimeoutOverride(t *testing.T) {
	e := testutil.NewEnv(t)

	// Negative timeout rejected on StartSession.
	if _, err := tryStart(e.Engine, e, "", sc{Final: "hi"}, func(r *engine.StartRequest) {
		r.TimeoutSeconds = -1
	}); errs.CodeOf(err) != errs.CodeInvalidRequest {
		t.Fatalf("negative start timeout: got %v, want invalid_request", err)
	}

	// Short timeout triggers timed_out even though config default is 900s.
	res := start(t, e, nil, "", sc{SleepMs: 5000, Final: "late"}, func(r *engine.StartRequest) {
		r.TimeoutSeconds = 1
	})
	if res.Turn.TimeoutSeconds != 1 {
		t.Fatalf("Turn.TimeoutSeconds = %d, want 1", res.Turn.TimeoutSeconds)
	}
	w := wait(t, e.Engine, res.Session.ID, res.Turn.TurnID)
	if w.Turn.Status != store.StatusTimedOut {
		t.Fatalf("status = %s, want timed_out", w.Turn.Status)
	}

	// ContinueSession timeout override and negative validation.
	res2 := start(t, e, nil, "", sc{Final: "first"})
	wait(t, e.Engine, res2.Session.ID, res2.Turn.TurnID)
	if _, err := e.Engine.ContinueSession(ctx(), engine.ContinueRequest{
		SessionID:      res2.Session.ID,
		Prompt:         sc{Final: "second"}.JSON(),
		TimeoutSeconds: -2,
	}); errs.CodeOf(err) != errs.CodeInvalidRequest {
		t.Fatalf("negative continue timeout: got %v, want invalid_request", err)
	}
	t2, err := e.Engine.ContinueSession(ctx(), engine.ContinueRequest{
		SessionID:      res2.Session.ID,
		Prompt:         sc{SleepMs: 5000, Final: "late2"}.JSON(),
		TimeoutSeconds: 1,
	})
	if err != nil {
		t.Fatalf("ContinueSession: %v", err)
	}
	if t2.TimeoutSeconds != 1 {
		t.Fatalf("turn 2 TimeoutSeconds = %d, want 1", t2.TimeoutSeconds)
	}
	w2 := wait(t, e.Engine, res2.Session.ID, t2.TurnID)
	if w2.Turn.Status != store.StatusTimedOut {
		t.Fatalf("turn 2 status = %s, want timed_out", w2.Turn.Status)
	}
}

func TestListSessionsFiltersAndOrdering(t *testing.T) {
	base := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	now := base
	e := testutil.NewEnv(t, func(o *testutil.Options) {
		o.Now = func() time.Time { return now }
	})

	dirA := e.Dir("a")
	dirB := e.Dir("b")

	// Session 1: completed, dirA, label "alpha"
	s1 := start(t, e, nil, dirA, sc{Final: "one"}, func(r *engine.StartRequest) { r.Label = "alpha" })
	wait(t, e.Engine, s1.Session.ID, s1.Turn.TurnID)

	// Session 2: failed, dirB, label "beta", later activity
	now = base.Add(10 * time.Second)
	s2 := start(t, e, nil, dirB, sc{Exit: 1}, func(r *engine.StartRequest) { r.Label = "beta" })
	wait(t, e.Engine, s2.Session.ID, s2.Turn.TurnID)

	// Session 3: completed, dirA, parent = s1, even later activity
	now = base.Add(20 * time.Second)
	childEng := e.NewEngine(testutil.Options{
		Now: func() time.Time { return now },
		Caller: map[string]string{
			policy.EnvDepth:   "1",
			policy.EnvParent:  s1.Session.ID,
			policy.EnvCeiling: "read-only",
		},
	})
	s3 := start(t, e, childEng, dirA, sc{Final: "child"}, func(r *engine.StartRequest) { r.Label = "alpha" })
	wait(t, childEng, s3.Session.ID, s3.Turn.TurnID)

	// Unfiltered: ordered by LastActivityAt desc (s3, s2, s1)
	all, err := e.Engine.ListSessions(ctx(), engine.ListFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 3 {
		t.Fatalf("got %d sessions, want 3", len(all))
	}
	if all[0].Session.ID != s3.Session.ID || all[1].Session.ID != s2.Session.ID || all[2].Session.ID != s1.Session.ID {
		t.Fatalf("order = [%s, %s, %s], want [%s, %s, %s]",
			all[0].Session.ID, all[1].Session.ID, all[2].Session.ID,
			s3.Session.ID, s2.Session.ID, s1.Session.ID)
	}

	// Filter by Status
	failed, err := e.Engine.ListSessions(ctx(), engine.ListFilter{Status: store.StatusFailed})
	if err != nil || len(failed) != 1 || failed[0].Session.ID != s2.Session.ID {
		t.Fatalf("status filter: %+v %v", failed, err)
	}

	// Filter by Provider
	none, err := e.Engine.ListSessions(ctx(), engine.ListFilter{Provider: "other"})
	if err != nil || len(none) != 0 {
		t.Fatalf("provider filter: %+v %v", none, err)
	}

	// Filter by ParentSessionID
	children, err := e.Engine.ListSessions(ctx(), engine.ListFilter{ParentSessionID: s1.Session.ID})
	if err != nil || len(children) != 1 || children[0].Session.ID != s3.Session.ID {
		t.Fatalf("parent filter: %+v %v", children, err)
	}

	// Filter by Label + Cwd
	labeled, err := e.Engine.ListSessions(ctx(), engine.ListFilter{Cwd: dirA, Label: "alpha"})
	if err != nil || len(labeled) != 2 || labeled[0].Session.ID != s3.Session.ID || labeled[1].Session.ID != s1.Session.ID {
		t.Fatalf("label+cwd filter: %+v %v", labeled, err)
	}
}
