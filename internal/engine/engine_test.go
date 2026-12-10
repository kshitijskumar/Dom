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
