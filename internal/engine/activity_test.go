package engine_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/kshitijskumar/dom/internal/engine"
	"github.com/kshitijskumar/dom/internal/provider"
	"github.com/kshitijskumar/dom/internal/store"
	"github.com/kshitijskumar/dom/internal/testutil"
	"github.com/kshitijskumar/dom/internal/testutil/fakeprovider"
)

func activityLine(t *testing.T, a provider.Activity) string {
	t.Helper()
	b, err := json.Marshal(map[string]any{"type": "activity", "activity": a})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestRunnerWritesSanitizedActivity(t *testing.T) {
	e := testutil.NewEnv(t)
	before := time.Now()
	r := start(t, e, nil, "", sc{Out: []string{
		activityLine(t, provider.Activity{Kind: provider.ActivityRead, Tool: "Read", Target: filepath.Join(e.Cwd, "internal", "a.go")}),
		activityLine(t, provider.Activity{Kind: provider.ActivityCommand, Tool: "Bash", Target: "cd x && go test ./... -run Foo", Failed: true}),
		activityLine(t, provider.Activity{Kind: provider.ActivityTool, Tool: "WebSearch", Target: "secret"}),
		activityLine(t, provider.Activity{Kind: provider.ActivityEdit, Tool: "Edit", Target: "/etc/hosts"}),
		activityLine(t, provider.Activity{Kind: provider.ActivityMessage, Target: "```go\nfunc f() {}\n```\nChecking [ledger.md](file:///abs/ledger.md)\nnow."}),
		activityLine(t, provider.Activity{Kind: provider.ActivityMessage, Target: "   \n  "}),
		activityLine(t, provider.Activity{Kind: provider.ActivityMessage, Target: "```sh\necho hi\n```"}),
	}, Final: "ok"})
	w := wait(t, e.Engine, r.Session.ID, r.Turn.TurnID)
	if w.Turn.Status != store.StatusCompleted {
		t.Fatalf("%+v", w.Turn)
	}
	acts, _, err := e.Engine.ReadActivity(w.Turn, 0)
	if err != nil {
		t.Fatal(err)
	}
	want := []provider.Activity{
		{Kind: provider.ActivityRead, Tool: "Read", Target: filepath.Join("internal", "a.go")},
		{Kind: provider.ActivityCommand, Tool: "Bash", Target: "go test ./...", Failed: true},
		{Kind: provider.ActivityTool, Tool: "WebSearch"},
		{Kind: provider.ActivityEdit, Tool: "Edit", Target: "hosts"},
		{Kind: provider.ActivityMessage, Target: "Checking ledger.md now."},
	}
	if len(acts) != len(want) {
		t.Fatalf("activity = %+v", acts)
	}
	for i, a := range acts {
		if a.At.Before(before.Add(-time.Second)) || a.At.IsZero() {
			t.Errorf("line %d has At %v", i, a.At)
		}
		a.At = time.Time{}
		if a != want[i] {
			t.Errorf("line %d = %+v, want %+v", i, a, want[i])
		}
	}
}

func TestTurnCompletesWhenActivityLogCannotBeCreated(t *testing.T) {
	// A runner wrapper that pre-creates activity.jsonl as a directory.
	wrapper := filepath.Join(t.TempDir(), "runner.sh")
	script := fmt.Sprintf("#!/bin/sh\nmkdir -p \"$3/sessions/$5/turns/$7/activity.jsonl\"\nexec %q \"$@\"\n", testutil.BuildDomtest(t))
	if err := os.WriteFile(wrapper, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	e := testutil.NewEnv(t, func(o *testutil.Options) { o.RunnerPath = wrapper })
	r := start(t, e, nil, "", sc{Out: []string{
		activityLine(t, provider.Activity{Kind: provider.ActivityRead, Tool: "Read", Target: "a.go"}),
	}, Final: "still fine"})
	w := wait(t, e.Engine, r.Session.ID, r.Turn.TurnID)
	if w.Turn.Status != store.StatusCompleted || w.Output.Content != "still fine" {
		t.Fatalf("turn = %+v output = %+v", w.Turn, w.Output)
	}
	if acts, _, err := e.Engine.ReadActivity(w.Turn, 0); err == nil && len(acts) != 0 {
		t.Fatalf("activity written despite open failure: %+v", acts)
	}
}

func TestIdentity(t *testing.T) {
	e := testutil.NewEnv(t)
	labelled := start(t, e, nil, "", sc{Final: "x"}, func(r *engine.StartRequest) { r.Label = "Developer" })
	w := wait(t, e.Engine, labelled.Session.ID, labelled.Turn.TurnID)
	label, id := e.Engine.Identity(w.Turn)
	if label != "Developer" || id != "Developer · fake fake-model-fast medium" {
		t.Fatalf("label %q identity %q", label, id)
	}

	plain := start(t, e, nil, "", sc{Final: "x"})
	pw := wait(t, e.Engine, plain.Session.ID, plain.Turn.TurnID)
	label, id = e.Engine.Identity(pw.Turn)
	if label != "" || id[:len("fake fake-model-fast medium · \"{")] != "fake fake-model-fast medium · \"{" {
		t.Fatalf("label %q identity %q", label, id)
	}
}

func TestChildTurns(t *testing.T) {
	e := testutil.NewEnv(t)
	cwd := e.Dir("kids")
	grand := sc{Final: "g"}.JSON()
	child := sc{SleepMs: 100, Final: "c", Delegate: &fakeprovider.Delegate{Prompt: grand, Cwd: cwd, Model: "fake-fast"}}.JSON()
	parent := start(t, e, nil, cwd, sc{SleepMs: 100, Final: "p", Delegate: &fakeprovider.Delegate{Prompt: child, Cwd: cwd, Model: "fake-fast"}}, func(r *engine.StartRequest) {
		r.Label = "Lead"
	})
	pw := wait(t, e.Engine, parent.Session.ID, parent.Turn.TurnID)
	// Wait for the whole tree to finish.
	deadline := time.Now().Add(15 * time.Second)
	var kids []engine.ChildTurn
	for time.Now().Before(deadline) {
		var err error
		kids, err = e.Engine.ChildTurns(pw.Turn)
		if err != nil {
			t.Fatal(err)
		}
		if len(kids) == 1 && kids[0].Turn.Status.Terminal() {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if len(kids) != 1 || kids[0].Turn.ParentSessionID != parent.Session.ID {
		t.Fatalf("direct children = %+v (grandchildren must not be listed)", kids)
	}
	if kids[0].Identity == "" {
		t.Fatal("child identity empty")
	}

	// A parent turn that started after the child does not list it.
	later := pw.Turn
	later.StartedAt = kids[0].Turn.StartedAt.Add(time.Second)
	later.EndedAt = nil
	if got, _ := e.Engine.ChildTurns(later); len(got) != 0 {
		t.Fatalf("child started before the parent turn: %+v", got)
	}
	// A parent turn that ended before the child started does not list it.
	ended := pw.Turn
	end := kids[0].Turn.StartedAt.Add(-time.Second)
	ended.EndedAt = &end
	if got, _ := e.Engine.ChildTurns(ended); len(got) != 0 {
		t.Fatalf("child started after the parent ended: %+v", got)
	}
}

func TestIdentityMissingSessionAndPrompt(t *testing.T) {
	e := testutil.NewEnv(t)
	label, id := e.Engine.Identity(store.Turn{SessionID: "000000000000000000000000", TurnNumber: 1, Provider: "agy", EffectiveModel: "m", EffectiveEffort: "high"})
	if label != "" || id != "agy m high" {
		t.Fatalf("label %q identity %q", label, id)
	}
}
