//go:build live

package adapters

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kshitijskumar/dom/internal/engine"
	"github.com/kshitijskumar/dom/internal/policy"
	"github.com/kshitijskumar/dom/internal/store"
)

func TestLiveAdaptersReadOnlyStartAndResume(t *testing.T) {
	domBin := buildDomBinary(t)
	root := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(root, "data"))
	for _, kv := range os.Environ() {
		if k, _, _ := strings.Cut(kv, "="); strings.HasPrefix(k, "DOM_") {
			t.Setenv(k, "")
			os.Unsetenv(k)
		}
	}

	workDir := filepath.Join(root, "work")
	if err := os.MkdirAll(workDir, 0o700); err != nil {
		t.Fatal(err)
	}
	cwd, err := filepath.EvalSymlinks(workDir)
	if err != nil {
		t.Fatal(err)
	}

	reg := DefaultRegistry()
	eng, err := engine.Open(engine.Options{
		Registry:     reg,
		RunnerPath:   domBin,
		PollInterval: 100 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("engine.Open: %v", err)
	}

	cases := []struct {
		provider string
		model    string
	}{
		{provider: "claude", model: "haiku"},
		{provider: "agy", model: "neon"},
		{provider: "codex", model: "codex"},
	}

	for _, tc := range cases {
		t.Run(tc.provider, func(t *testing.T) {
			a, err := reg.Lookup(tc.provider)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()

			if err := a.CheckReady(ctx, ""); err != nil {
				t.Skipf("%s not ready on this host: %v", tc.provider, err)
			}

			r1, err := eng.StartSession(ctx, engine.StartRequest{
				Prompt:      "Reply with the single word: PING",
				Cwd:         cwd,
				Model:       tc.model,
				Effort:      policy.EffortLow,
				Permissions: policy.ReadOnly,
			})
			if err != nil {
				t.Fatalf("StartSession: %v", err)
			}
			w1, err := eng.WaitTurn(ctx, engine.WaitRequest{SessionID: r1.Session.ID, TurnID: r1.Turn.TurnID, WaitSeconds: 90})
			if err != nil {
				t.Fatalf("Wait turn 1: %v", err)
			}
			if w1.Turn.Status != store.StatusCompleted {
				t.Fatalf("turn 1 status = %s (%s: %s)", w1.Turn.Status, w1.Turn.FailureReason, w1.Turn.FailureDetail)
			}
			t.Logf("%s turn 1 output=%q stats=%+v", tc.provider, w1.Output.Content, w1.Turn.Stats)

			t2, err := eng.ContinueSession(ctx, engine.ContinueRequest{
				SessionID: r1.Session.ID,
				Prompt:    "Now reply with the single word: PONG",
			})
			if err != nil {
				t.Fatalf("ContinueSession: %v", err)
			}
			w2, err := eng.WaitTurn(ctx, engine.WaitRequest{SessionID: r1.Session.ID, TurnID: t2.TurnID, WaitSeconds: 90})
			if err != nil {
				t.Fatalf("Wait turn 2: %v", err)
			}
			if w2.Turn.Status != store.StatusCompleted {
				t.Fatalf("turn 2 status = %s (%s: %s)", w2.Turn.Status, w2.Turn.FailureReason, w2.Turn.FailureDetail)
			}
			t.Logf("%s turn 2 output=%q stats=%+v", tc.provider, w2.Output.Content, w2.Turn.Stats)
		})
	}
}
