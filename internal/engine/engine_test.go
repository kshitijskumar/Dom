package engine_test

import (
	"context"
	"encoding/json"
	"errors"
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

func code(err error) errs.Code {
	var ee *errs.Error
	if errors.As(err, &ee) {
		return ee.Code
	}
	return ""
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
	var d store.Turn
	b, err := os.ReadFile(filepath.Join(os.Getenv("XDG_DATA_HOME"), "dom", "sessions", turn.SessionID, "turns", itoa(turn.TurnNumber), "turn.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &d); err != nil {
		t.Fatal(err)
	}
	return d
}

func itoa(n int) string { return strconv.Itoa(n) }

func delegateTo(prompt, cwd, perm string) *fakeprovider.Delegate {
	return &fakeprovider.Delegate{Prompt: prompt, Cwd: cwd, Model: "fake-fast", Permissions: perm}
}
