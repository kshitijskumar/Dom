package adapters

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kshitijskumar/dom/internal/adapters/testdata/mockcli/wire"
	"github.com/kshitijskumar/dom/internal/engine"
	"github.com/kshitijskumar/dom/internal/errs"
	"github.com/kshitijskumar/dom/internal/policy"
	"github.com/kshitijskumar/dom/internal/store"
	"github.com/kshitijskumar/dom/internal/testutil"
)

type (
	mockScenario   = wire.Scenario
	mockInvocation = wire.Invocation
)

func readInvocations(t testing.TB, path string) []mockInvocation {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read invocations %s: %v", path, err)
	}
	var out []mockInvocation
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		if line == "" {
			continue
		}
		var inv mockInvocation
		if err := json.Unmarshal([]byte(line), &inv); err != nil {
			t.Fatalf("unmarshal invocation %q: %v", line, err)
		}
		out = append(out, inv)
	}
	return out
}

type integrationEnv struct {
	eng  *engine.Engine
	cwd  string
	bins map[string]string
}

func newIntegrationEnv(t *testing.T, extraConfig string) *integrationEnv {
	t.Helper()
	domBin := buildDomBinary(t)
	root, cwd := testutil.IsolateXDG(t)

	bins := map[string]string{
		"claude": copyMockAs(t, "claude"),
		"agy":    copyMockAs(t, "agy"),
		"codex":  copyMockAs(t, "codex"),
	}
	testutil.WriteProviderConfig(t, root, extraConfig, bins)

	eng, err := engine.Open(engine.Options{
		Registry:     DefaultRegistry(),
		RunnerPath:   domBin,
		Grace:        200 * time.Millisecond,
		PollInterval: 20 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("engine.Open: %v", err)
	}
	return &integrationEnv{eng: eng, cwd: cwd, bins: bins}
}

func waitDone(t *testing.T, eng *engine.Engine, sid, tid string) engine.WaitResult {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	for {
		w, err := eng.WaitTurn(ctx, engine.WaitRequest{SessionID: sid, TurnID: tid, WaitSeconds: 5})
		if err != nil {
			t.Fatalf("WaitTurn(%s, %s): %v", sid, tid, err)
		}
		if w.Turn.Status.Terminal() {
			return w
		}
	}
}

func TestIntegrationAllProvidersStartAndResume(t *testing.T) {
	cases := []struct {
		name            string
		model           string
		effort          policy.Effort
		wantEffEffort   policy.Effort
		wantProvider    string
		wantModel       string
		wantStdinPrompt bool
		wantResumeFlag  string
	}{
		{
			name:            "claude",
			model:           "opus",
			effort:          policy.EffortHigh,
			wantEffEffort:   policy.EffortHigh,
			wantProvider:    "claude",
			wantModel:       "opus",
			wantStdinPrompt: true,
			wantResumeFlag:  "--resume",
		},
		{
			name:            "agy",
			model:           "neon",
			effort:          policy.EffortMax,
			wantEffEffort:   effortXHigh,
			wantProvider:    "agy",
			wantModel:       "gemini-4-neon",
			wantStdinPrompt: false,
			wantResumeFlag:  "--conversation",
		},
		{
			name:            "codex",
			model:           "codex",
			effort:          policy.EffortMax,
			wantEffEffort:   policy.EffortMax,
			wantProvider:    "codex",
			wantModel:       "gpt-6.1-sol",
			wantStdinPrompt: true,
			wantResumeFlag:  "resume",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := newIntegrationEnv(t, "")
			rec := filepath.Join(t.TempDir(), "inv.jsonl")

			// Turn 1: StartSession.
			p1 := mockScenario{
				Record:          rec,
				SessionID:       tc.name + "-id-1",
				Progress:        []string{"step1-progress"},
				Final:           "turn1-final-" + tc.name,
				InputTokens:     100,
				CacheReadTokens: 25,
				OutputTokens:    40,
				CostUSD:         0.015,
			}.JSON()

			res, err := env.eng.StartSession(context.Background(), engine.StartRequest{
				Prompt: p1,
				Cwd:    env.cwd,
				Model:  tc.model,
				Effort: tc.effort,
			})
			if err != nil {
				t.Fatalf("StartSession: %v", err)
			}
			if res.Session.Provider != tc.wantProvider || res.Session.Model != tc.wantModel {
				t.Fatalf("session = (%s, %s), want (%s, %s)", res.Session.Provider, res.Session.Model, tc.wantProvider, tc.wantModel)
			}
			if res.Turn.EffectiveEffort != tc.wantEffEffort {
				t.Fatalf("EffectiveEffort = %q, want %q", res.Turn.EffectiveEffort, tc.wantEffEffort)
			}

			w1 := waitDone(t, env.eng, res.Session.ID, res.Turn.TurnID)
			if w1.Turn.Status != store.StatusCompleted {
				t.Fatalf("turn 1 status = %s (%s: %s)", w1.Turn.Status, w1.Turn.FailureReason, w1.Turn.FailureDetail)
			}
			if w1.Output.Content != "turn1-final-"+tc.name {
				t.Fatalf("turn 1 output = %q", w1.Output.Content)
			}
			if w1.Turn.Stats == nil || w1.Turn.Stats.OutputTokens != 40 {
				t.Fatalf("turn 1 stats = %+v", w1.Turn.Stats)
			}
			if tc.name == "claude" && (w1.Turn.Stats.InputTokens != 125 || w1.Turn.Stats.CostUSD != 0.015) {
				t.Fatalf("claude stats = %+v", w1.Turn.Stats)
			}

			// Turn 2: ContinueSession.
			p2 := mockScenario{
				Record:       rec,
				Final:        "turn2-final-" + tc.name,
				InputTokens:  50,
				OutputTokens: 20,
			}.JSON()
			t2, err := env.eng.ContinueSession(context.Background(), engine.ContinueRequest{
				SessionID: res.Session.ID,
				Prompt:    p2,
			})
			if err != nil {
				t.Fatalf("ContinueSession: %v", err)
			}
			w2 := waitDone(t, env.eng, res.Session.ID, t2.TurnID)
			if w2.Turn.Status != store.StatusCompleted {
				t.Fatalf("turn 2 status = %s (%s: %s)", w2.Turn.Status, w2.Turn.FailureReason, w2.Turn.FailureDetail)
			}
			if w2.Output.Content != "turn2-final-"+tc.name {
				t.Fatalf("turn 2 output = %q", w2.Output.Content)
			}

			invs := readInvocations(t, rec)
			if len(invs) != 2 {
				t.Fatalf("expected 2 invocations, got %d", len(invs))
			}

			// Check stdin handling and DOM_* env propagation on turn 1.
			inv1 := invs[0]
			if tc.wantStdinPrompt && inv1.Stdin != p1 {
				t.Errorf("turn 1 stdin = %q, want prompt", inv1.Stdin)
			}
			if !tc.wantStdinPrompt && inv1.Stdin != "" {
				t.Errorf("turn 1 stdin = %q, want empty (/dev/null)", inv1.Stdin)
			}
			if inv1.Env["DOM_DEPTH"] != "1" || inv1.Env["DOM_PARENT_SESSION_ID"] != res.Session.ID || inv1.Env["DOM_MAX_CHILD_PERMISSION"] != "read-only" {
				t.Errorf("turn 1 DOM env = %v", inv1.Env)
			}

			// Check resume flag and exact session ID on turn 2.
			inv2 := invs[1]
			if !slices.Contains(inv2.Args, tc.wantResumeFlag) || !slices.Contains(inv2.Args, tc.name+"-id-1") {
				t.Errorf("turn 2 args missing resume flag/id: %v", inv2.Args)
			}
		})
	}
}

func TestIntegrationFailureClassificationAndErrorDetail(t *testing.T) {
	env := newIntegrationEnv(t, "")

	runCase := func(t *testing.T, model string, sc mockScenario, wantReason errs.FailureReason, wantDetailSubstr string) {
		t.Helper()
		res, err := env.eng.StartSession(context.Background(), engine.StartRequest{
			Prompt: sc.JSON(),
			Cwd:    env.cwd,
			Model:  model,
		})
		if err != nil {
			t.Fatalf("StartSession: %v", err)
		}
		w := waitDone(t, env.eng, res.Session.ID, res.Turn.TurnID)
		if w.Turn.Status != store.StatusFailed {
			t.Fatalf("status = %s, want failed", w.Turn.Status)
		}
		if w.Turn.FailureReason != wantReason {
			t.Fatalf("FailureReason = %q, want %q (detail=%q)", w.Turn.FailureReason, wantReason, w.Turn.FailureDetail)
		}
		if wantDetailSubstr != "" && !strings.Contains(w.Turn.FailureDetail, wantDetailSubstr) {
			t.Fatalf("FailureDetail = %q, want substring %q", w.Turn.FailureDetail, wantDetailSubstr)
		}
	}

	t.Run("claude_auth_failed", func(t *testing.T) {
		runCase(t, "opus", mockScenario{Mode: "auth_failed"}, errs.ReasonAuthFailed, "")
	})
	t.Run("agy_rate_limited", func(t *testing.T) {
		runCase(t, "neon", mockScenario{Mode: "rate_limited"}, errs.ReasonRateLimited, "")
	})
	t.Run("codex_exit0_structured_error", func(t *testing.T) {
		runCase(t, "codex", mockScenario{Mode: "exit0_error", ErrorText: "rate limit reached"}, errs.ReasonRateLimited, "rate limit reached")
	})
	t.Run("start_turn_suppresses_resume_broken_on_nonzero_and_exit0", func(t *testing.T) {
		runCase(t, "neon", mockScenario{Mode: "broken_resume"}, errs.ReasonCLIError, "")
		runCase(t, "opus", mockScenario{Mode: "exit0_error", ErrorText: "No conversation found with session ID: x"}, errs.ReasonCLIError, "")
	})
	t.Run("claude_preserves_stderr_and_error_detail", func(t *testing.T) {
		res, err := env.eng.StartSession(context.Background(), engine.StartRequest{
			Prompt: mockScenario{
				Mode:        "stderr_and_error_detail",
				StderrNoise: "stderr crash cause",
				ErrorText:   "structured claude failure",
			}.JSON(),
			Cwd:   env.cwd,
			Model: "opus",
		})
		if err != nil {
			t.Fatalf("StartSession: %v", err)
		}
		w := waitDone(t, env.eng, res.Session.ID, res.Turn.TurnID)
		if w.Turn.Status != store.StatusFailed || w.Turn.FailureReason != errs.ReasonCLIError {
			t.Fatalf("got (%s, %s), want (failed, cli_error)", w.Turn.Status, w.Turn.FailureReason)
		}
		if !strings.Contains(w.Turn.FailureDetail, "stderr crash cause") || !strings.Contains(w.Turn.FailureDetail, "structured claude failure") {
			t.Fatalf("FailureDetail = %q, want both stderr and ErrorDetail", w.Turn.FailureDetail)
		}
	})
	t.Run("codex_broken_resume", func(t *testing.T) {
		// Turn 1 succeeds to capture thread ID.
		r1, err := env.eng.StartSession(context.Background(), engine.StartRequest{
			Prompt: mockScenario{SessionID: "th-broken", Final: "ok"}.JSON(),
			Cwd:    env.cwd,
			Model:  "codex",
		})
		if err != nil {
			t.Fatal(err)
		}
		w1 := waitDone(t, env.eng, r1.Session.ID, r1.Turn.TurnID)
		if w1.Turn.Status != store.StatusCompleted {
			t.Fatalf("turn 1 failed: %+v", w1.Turn)
		}
		// Turn 2 returns broken resume error.
		t2, err := env.eng.ContinueSession(context.Background(), engine.ContinueRequest{
			SessionID: r1.Session.ID,
			Prompt:    mockScenario{Mode: "broken_resume"}.JSON(),
		})
		if err != nil {
			t.Fatal(err)
		}
		w2 := waitDone(t, env.eng, r1.Session.ID, t2.TurnID)
		if w2.Turn.Status != store.StatusFailed || w2.Turn.FailureReason != errs.ReasonResumeBroken {
			t.Fatalf("turn 2 = (%s, %s, %s), want (failed, resume_broken)", w2.Turn.Status, w2.Turn.FailureReason, w2.Turn.FailureDetail)
		}
	})
	t.Run("agy_fresh_session_on_resume_detected", func(t *testing.T) {
		r1, err := env.eng.StartSession(context.Background(), engine.StartRequest{
			Prompt: mockScenario{SessionID: "conv-orig", Final: "ok"}.JSON(),
			Cwd:    env.cwd,
			Model:  "neon",
		})
		if err != nil {
			t.Fatal(err)
		}
		waitDone(t, env.eng, r1.Session.ID, r1.Turn.TurnID)
		t2, err := env.eng.ContinueSession(context.Background(), engine.ContinueRequest{
			SessionID: r1.Session.ID,
			Prompt:    mockScenario{Mode: "fresh_session", Final: "oops"}.JSON(),
		})
		if err != nil {
			t.Fatal(err)
		}
		w2 := waitDone(t, env.eng, r1.Session.ID, t2.TurnID)
		if w2.Turn.Status != store.StatusFailed || w2.Turn.FailureReason != errs.ReasonResumeBroken {
			t.Fatalf("turn 2 = (%s, %s, %s), want (failed, resume_broken)", w2.Turn.Status, w2.Turn.FailureReason, w2.Turn.FailureDetail)
		}
	})
}

func TestIntegrationFailClosedTierUnsupportedNoFallback(t *testing.T) {
	t.Setenv("MOCKCLI_HELP_OMIT", "--settings")
	env := newIntegrationEnv(t, "")

	// Requesting agy read-only must fail closed with CodeTierUnsupported and
	// must never silently fall back to claude or codex.
	_, err := env.eng.StartSession(context.Background(), engine.StartRequest{
		Prompt:      "hello",
		Cwd:         env.cwd,
		Model:       "neon",
		Permissions: policy.ReadOnly,
	})
	if errs.CodeOf(err) != errs.CodeTierUnsupported {
		t.Fatalf("got %v (code=%q), want CodeTierUnsupported", err, errs.CodeOf(err))
	}
	sessions, err := env.eng.ListSessions(context.Background(), engine.ListFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(sessions) != 0 {
		t.Fatalf("expected 0 sessions after fail-closed rejection, got %d", len(sessions))
	}
}

func TestIntegrationStreamingProgress(t *testing.T) {
	env := newIntegrationEnv(t, "")
	res, err := env.eng.StartSession(context.Background(), engine.StartRequest{
		Prompt: mockScenario{
			Progress: []string{"streaming-snippet"},
			DelayMs:  1500,
			Final:    "done-after-stream",
		}.JSON(),
		Cwd:   env.cwd,
		Model: "opus",
	})
	if err != nil {
		t.Fatalf("StartSession: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	// Wait slightly over 1s so runner's 1s progress ticker flushes progress.json.
	time.Sleep(1150 * time.Millisecond)
	mid, err := env.eng.WaitTurn(ctx, engine.WaitRequest{SessionID: res.Session.ID, TurnID: res.Turn.TurnID, WaitSeconds: 1})
	if err != nil {
		t.Fatalf("mid WaitTurn: %v", err)
	}
	if mid.Progress != "streaming-snippet" {
		t.Fatalf("mid Progress = %q, want streaming-snippet (status=%s)", mid.Progress, mid.Turn.Status)
	}
	done := waitDone(t, env.eng, res.Session.ID, res.Turn.TurnID)
	if done.Turn.Status != store.StatusCompleted || done.Output.Content != "done-after-stream" {
		t.Fatalf("final = (%s, %q)", done.Turn.Status, done.Output.Content)
	}
}

func TestIntegrationCatalogRoutingAndEffort(t *testing.T) {
	t.Run("provider prefix and native precedence", func(t *testing.T) {
		env := newIntegrationEnv(t, "")
		// Unqualified claude-opus-5-5 routes to native claude even though agy lists it.
		r1, err := env.eng.StartSession(context.Background(), engine.StartRequest{
			Prompt: mockScenario{Final: "native"}.JSON(),
			Cwd:    env.cwd,
			Model:  "claude-opus-5-5",
			Effort: policy.EffortMax,
		})
		if err != nil {
			t.Fatalf("claude-opus-5-5: %v", err)
		}
		if r1.Session.Provider != "claude" || r1.Turn.EffectiveEffort != policy.EffortMax {
			t.Fatalf("got provider=%s eff=%s, want claude/max", r1.Session.Provider, r1.Turn.EffectiveEffort)
		}
		waitDone(t, env.eng, r1.Session.ID, r1.Turn.TurnID)

		// Explicit agy:claude-opus-5-5 routes to agy and clamps max -> high.
		r2, err := env.eng.StartSession(context.Background(), engine.StartRequest{
			Prompt: mockScenario{Final: "via-agy"}.JSON(),
			Cwd:    env.cwd,
			Model:  "agy:claude-opus-5-5",
			Effort: policy.EffortMax,
		})
		if err != nil {
			t.Fatalf("agy:claude-opus-5-5: %v", err)
		}
		if r2.Session.Provider != "agy" || r2.Session.Model != "claude-opus-5-5" || r2.Turn.EffectiveEffort != policy.EffortHigh {
			t.Fatalf("got (%s, %s, %s), want (agy, claude-opus-5-5, high)", r2.Session.Provider, r2.Session.Model, r2.Turn.EffectiveEffort)
		}
		waitDone(t, env.eng, r2.Session.ID, r2.Turn.TurnID)
	})

	t.Run("agy no-effort model omits --effort", func(t *testing.T) {
		env := newIntegrationEnv(t, "")
		rec := filepath.Join(t.TempDir(), "inv.jsonl")
		r, err := env.eng.StartSession(context.Background(), engine.StartRequest{
			Prompt: mockScenario{Record: rec, Final: "orch"}.JSON(),
			Cwd:    env.cwd,
			Model:  "gemini-pro-orchestrator-neon",
			Effort: policy.EffortMedium,
		})
		if err != nil {
			t.Fatalf("StartSession orchestrator: %v", err)
		}
		if r.Turn.EffectiveEffort != "" {
			t.Fatalf("expected empty EffectiveEffort, got %q", r.Turn.EffectiveEffort)
		}
		waitDone(t, env.eng, r.Session.ID, r.Turn.TurnID)
		invs := readInvocations(t, rec)
		if len(invs) != 1 || slices.Contains(invs[0].Args, "--effort") {
			t.Fatalf("expected --effort omitted, got args %+v", invs)
		}
	})

	t.Run("codex omits -m when discovery fails and passes max through", func(t *testing.T) {
		t.Setenv("MOCKCLI_CODEX_MODELS_EXIT", "1")
		env := newIntegrationEnv(t, "")
		rec := filepath.Join(t.TempDir(), "inv.jsonl")
		r, err := env.eng.StartSession(context.Background(), engine.StartRequest{
			Prompt: mockScenario{Record: rec, Final: "codex-default"}.JSON(),
			Cwd:    env.cwd,
			Model:  "codex",
			Effort: policy.EffortMax,
		})
		if err != nil {
			t.Fatalf("StartSession codex fallback: %v", err)
		}
		if r.Session.Model != "" || r.Turn.EffectiveEffort != policy.EffortMax {
			t.Fatalf("got model=%q eff=%q, want empty model and max", r.Session.Model, r.Turn.EffectiveEffort)
		}
		waitDone(t, env.eng, r.Session.ID, r.Turn.TurnID)
		invs := readInvocations(t, rec)
		if len(invs) != 1 || slices.Contains(invs[0].Args, "-m") {
			t.Fatalf("expected -m omitted, got args %+v", invs)
		}
	})
}
