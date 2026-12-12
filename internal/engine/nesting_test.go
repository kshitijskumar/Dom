package engine_test

import (
	"strings"
	"testing"

	"github.com/kshitijskumar/dom/internal/engine"
	"github.com/kshitijskumar/dom/internal/errs"
	"github.com/kshitijskumar/dom/internal/policy"
	"github.com/kshitijskumar/dom/internal/testutil"
)

func TestMalformedCallerEnvFailsClosed(t *testing.T) {
	e := testutil.NewEnv(t)
	for _, kv := range [][]string{{"DOM_DEPTH", "x"}, {"DOM_MAX_CHILD_PERMISSION", "root"}} {
		eng := e.NewEngine(testutil.Options{Caller: map[string]string{kv[0]: kv[1]}})
		if _, err := tryStart(eng, e, "", sc{}); errs.CodeOf(err) != errs.CodeInvalidCallerEnv {
			t.Errorf("%v: got %v", kv, err)
		}
	}
}

func TestCeilingRejectedNotClamped(t *testing.T) {
	e := testutil.NewEnv(t)
	leaf := e.NewEngine(testutil.Options{Caller: map[string]string{"DOM_DEPTH": "1", "DOM_MAX_CHILD_PERMISSION": "read-only"}})
	if _, err := tryStart(leaf, e, "", sc{}, perm(policy.WorkspaceWrite)); errs.CodeOf(err) != errs.CodeAboveCeiling {
		t.Fatalf("turn tier above ceiling: %v", err)
	}
	if _, err := tryStart(leaf, e, "", sc{}, func(r *engine.StartRequest) { r.MaxChildPermission = policy.WorkspaceWrite }); errs.CodeOf(err) != errs.CodeAboveCeiling {
		t.Fatalf("explicit ceiling above caller ceiling: %v", err)
	}
	r, err := tryStart(leaf, e, "", sc{}, func(r *engine.StartRequest) { r.MaxChildPermission = policy.ReadOnly })
	if err != nil {
		t.Fatal(err)
	}
	if r.Session.Depth != 2 || r.Session.MaxChildPermission != policy.ReadOnly {
		t.Fatalf("%+v", r.Session)
	}
}

func TestCeilingOrchestratorVersusLeaf(t *testing.T) {
	e := testutil.NewEnv(t)
	child := sc{Final: "child-ran"}.JSON()
	childCwd := e.Dir("child")

	// A read-only orchestrator granted a workspace-write ceiling may start a writer.
	orch := start(t, e, nil, "", sc{Delegate: delegateTo(child, childCwd, policy.WorkspaceWrite)}, func(r *engine.StartRequest) {
		r.MaxChildPermission = policy.WorkspaceWrite
	})
	if w := wait(t, e.Engine, orch.Session.ID, orch.Turn.TurnID); w.Output.Content != "OK:child-ran" {
		t.Fatalf("orchestrator: %q", w.Output.Content)
	}
	// A default read-only leaf may not.
	leaf := start(t, e, nil, "", sc{Delegate: delegateTo(child, childCwd, policy.WorkspaceWrite)})
	if w := wait(t, e.Engine, leaf.Session.ID, leaf.Turn.TurnID); w.Output.Content != "ERR:above_ceiling" {
		t.Fatalf("leaf: %q", w.Output.Content)
	}
}

func TestDepthChainPropagatesEnv(t *testing.T) {
	e := testutil.NewEnv(t)
	recs := []string{tempFile(t), tempFile(t), tempFile(t), tempFile(t)}
	cwd := e.Dir("chain")
	hop := func(i int, next string) string {
		s := sc{Record: recs[i]}
		if next != "" {
			s.Delegate = delegateTo(next, cwd, policy.TierUnset)
		}
		return s.JSON()
	}
	// hops 1-3 succeed; the 4th is rejected inside hop 3.
	s4 := hop(3, "")
	s3 := hop(2, s4)
	s2 := hop(1, s3)
	s1 := hop(0, s2)
	r, err := e.Engine.StartSession(ctx(), engine.StartRequest{Prompt: s1, Cwd: cwd, Model: "fake-fast"})
	if err != nil {
		t.Fatal(err)
	}
	w := wait(t, e.Engine, r.Session.ID, r.Turn.TurnID)
	if w.Output.Content != "OK:OK:ERR:depth_exceeded" {
		t.Fatalf("chain outcome %q", w.Output.Content)
	}
	sessions, _ := e.Engine.ListSessions(ctx(), engine.ListFilter{})
	if len(sessions) != 3 {
		t.Fatalf("expected 3 sessions, got %d", len(sessions))
	}
	byDepth := map[int]string{}
	parents := map[int]string{}
	for _, s := range sessions {
		byDepth[s.Session.Depth] = s.Session.ID
		parents[s.Session.Depth] = s.Session.ParentSessionID
	}
	if parents[1] != "" || parents[2] != byDepth[1] || parents[3] != byDepth[2] {
		t.Fatalf("parent chain wrong: %v %v", byDepth, parents)
	}
	for i := 0; i < 3; i++ {
		inv := records(t, recs[i])[0]
		if inv.Env["DOM_DEPTH"] != string(rune('1'+i)) || inv.Env["DOM_PARENT_SESSION_ID"] != byDepth[i+1] {
			t.Errorf("hop %d env: %v", i+1, inv.Env)
		}
		// The CLI may delegate only while its own depth is below max_depth.
		wantDelegation := "--delegation true"
		if i == 2 {
			wantDelegation = "--delegation false"
		}
		if !strings.Contains(strings.Join(inv.Args, " "), wantDelegation) {
			t.Errorf("hop %d args %v, want %q", i+1, inv.Args, wantDelegation)
		}
	}
}

// continueSetup creates a read-only session (workspace-write ceiling) at depth 1.
func continueSetup(t *testing.T) (*testutil.Env, engine.StartResult, string) {
	e := testutil.NewEnv(t)
	rec := tempFile(t)
	r := start(t, e, nil, "", sc{Record: rec}, func(q *engine.StartRequest) { q.MaxChildPermission = policy.WorkspaceWrite })
	wait(t, e.Engine, r.Session.ID, r.Turn.TurnID)
	return e, r, rec
}

func TestContinueCannotLaunderDepth(t *testing.T) {
	e, r, rec := continueSetup(t)
	deep := e.NewEngine(testutil.Options{Caller: map[string]string{"DOM_DEPTH": "3"}})
	if _, err := deep.ContinueSession(ctx(), engine.ContinueRequest{SessionID: r.Session.ID, Prompt: sc{Record: rec}.JSON()}); errs.CodeOf(err) != errs.CodeDepthExceeded {
		t.Fatalf("depth-3 caller: %v", err)
	}
	mid := e.NewEngine(testutil.Options{Caller: map[string]string{"DOM_DEPTH": "2"}})
	turn, err := mid.ContinueSession(ctx(), engine.ContinueRequest{SessionID: r.Session.ID, Prompt: sc{Record: rec}.JSON()})
	if err != nil {
		t.Fatal(err)
	}
	wait(t, e.Engine, r.Session.ID, turn.TurnID)
	recs := records(t, rec)
	if got := recs[len(recs)-1].Env["DOM_DEPTH"]; got != "3" || turn.Depth != 3 {
		t.Fatalf("CLI got DOM_DEPTH=%s, turn depth %d", got, turn.Depth)
	}
}

func TestContinueCannotRaiseCeiling(t *testing.T) {
	e, r, rec := continueSetup(t)
	low := e.NewEngine(testutil.Options{Caller: map[string]string{"DOM_DEPTH": "0", "DOM_MAX_CHILD_PERMISSION": "read-only"}})
	turn, err := low.ContinueSession(ctx(), engine.ContinueRequest{SessionID: r.Session.ID, Prompt: sc{Record: rec}.JSON()})
	if err != nil {
		t.Fatal(err)
	}
	wait(t, e.Engine, r.Session.ID, turn.TurnID)
	recs := records(t, rec)
	if got := recs[len(recs)-1].Env["DOM_MAX_CHILD_PERMISSION"]; got != "read-only" || turn.MaxChildPermission != policy.ReadOnly {
		t.Fatalf("CLI got ceiling %s, turn %v", got, turn.MaxChildPermission)
	}
	// A continuing turn above the caller's ceiling is rejected.
	if _, err := low.ContinueSession(ctx(), engine.ContinueRequest{SessionID: r.Session.ID, Prompt: "x", Permissions: policy.WorkspaceWrite}); errs.CodeOf(err) != errs.CodeAboveCeiling {
		t.Fatalf("got %v", err)
	}
}

func TestContinueByOwnParentKeepsSessionValues(t *testing.T) {
	e, r, rec := continueSetup(t)
	turn, err := e.Engine.ContinueSession(ctx(), engine.ContinueRequest{SessionID: r.Session.ID, Prompt: sc{Record: rec}.JSON()})
	if err != nil {
		t.Fatal(err)
	}
	wait(t, e.Engine, r.Session.ID, turn.TurnID)
	recs := records(t, rec)
	last := recs[len(recs)-1]
	if last.Env["DOM_DEPTH"] != "1" || last.Env["DOM_MAX_CHILD_PERMISSION"] != "workspace-write" || last.Env["DOM_PARENT_SESSION_ID"] != r.Session.ID {
		t.Fatalf("%v", last.Env)
	}
}

func TestDisableDelegationPersistsAcrossContinue(t *testing.T) {
	e := testutil.NewEnv(t)
	rec := tempFile(t)
	r := start(t, e, nil, "", sc{Record: rec}, func(q *engine.StartRequest) {
		q.DisableDelegation = true
	})
	wait(t, e.Engine, r.Session.ID, r.Turn.TurnID)

	turn2, err := e.Engine.ContinueSession(ctx(), engine.ContinueRequest{
		SessionID: r.Session.ID,
		Prompt:    sc{Record: rec}.JSON(),
	})
	if err != nil {
		t.Fatal(err)
	}
	wait(t, e.Engine, r.Session.ID, turn2.TurnID)

	recs := records(t, rec)
	if len(recs) != 2 {
		t.Fatalf("expected 2 records, got %d", len(recs))
	}
	for i, inv := range recs {
		if inv.Env["DOM_DEPTH"] != "1" {
			t.Errorf("turn %d DOM_DEPTH = %q, want 1", i+1, inv.Env["DOM_DEPTH"])
		}
		if !strings.Contains(strings.Join(inv.Args, " "), "--delegation false") {
			t.Errorf("turn %d args %v, want --delegation false", i+1, inv.Args)
		}
	}
}
