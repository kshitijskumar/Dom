package adapters

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/kshitijskumar/dom/internal/errs"
	"github.com/kshitijskumar/dom/internal/policy"
	"github.com/kshitijskumar/dom/internal/provider"
)

func TestCodexAliasesAndResolve(t *testing.T) {
	c := NewCodex()
	if c.Name() != "codex" {
		t.Fatalf("Name() = %q", c.Name())
	}
	aliases := c.DefaultAliases()
	want := map[string]string{
		"codex":         "gpt-6.2-sol",
		"sol":           "gpt-6.2-sol",
		"gpt-6.2-sol":   "gpt-6.2-sol",
		"sol-6.1":       "gpt-6.1-sol",
		"gpt-6.1-sol":   "gpt-6.1-sol",
		"terra":         "gpt-6.1-terra",
		"gpt-6.1-terra": "gpt-6.1-terra",
		"luna":          "gpt-6.1-luna",
		"gpt-6.1-luna":  "gpt-6.1-luna",
	}
	for k, wantModel := range want {
		al, ok := aliases[k]
		if !ok || al.Provider != "codex" || al.Model != wantModel {
			t.Errorf("alias %q = %+v (ok=%v), want model %q", k, al, ok, wantModel)
		}
	}

	// Effort clamping: low/medium/high pass through, max clamps to xhigh.
	cases := []struct {
		in   policy.Effort
		want policy.Effort
	}{
		{policy.EffortLow, policy.EffortLow},
		{policy.EffortMedium, policy.EffortMedium},
		{policy.EffortHigh, policy.EffortHigh},
		{policy.EffortMax, policy.Effort("xhigh")},
	}
	for _, tc := range cases {
		m, eff, err := c.Resolve("gpt-6.2-sol", tc.in)
		if err != nil || m != "gpt-6.2-sol" || eff != tc.want {
			t.Errorf("Resolve(%q) = (%q, %q, %v), want %q", tc.in, m, eff, err, tc.want)
		}
	}
}

func TestCodexBuildCommand(t *testing.T) {
	bin := copyMockAs(t, "codex")
	c := NewCodex()

	// Start read-only.
	cmd, err := c.BuildCommand(provider.CommandRequest{
		Binary:          bin,
		Model:           "gpt-6.2-sol",
		Effort:          policy.Effort("xhigh"),
		Permissions:     policy.ReadOnly,
		AllowDelegation: true, // ignored for leaf node
	})
	if err != nil {
		t.Fatalf("BuildCommand start: %v", err)
	}
	if !cmd.StdinFromPrompt {
		t.Fatal("expected StdinFromPrompt=true")
	}
	wantStart := []string{
		bin, "-a", "never", "exec", "--json", "--skip-git-repo-check",
		"-m", "gpt-6.2-sol",
		"-c", `model_reasoning_effort="xhigh"`,
		"--sandbox", "read-only",
		"-",
	}
	if !slices.Equal(cmd.Args, wantStart) {
		t.Fatalf("start args:\n got: %v\nwant: %v", cmd.Args, wantStart)
	}

	// Resume workspace-write (never --last, uses -c sandbox_mode="workspace-write").
	cmd, err = c.BuildCommand(provider.CommandRequest{
		Binary:            bin,
		Model:             "gpt-6.2-sol",
		Effort:            policy.EffortMedium,
		Permissions:       policy.WorkspaceWrite,
		ProviderSessionID: "thread-xyz",
		AllowDelegation:   false,
	})
	if err != nil {
		t.Fatalf("BuildCommand resume: %v", err)
	}
	wantResume := []string{
		bin, "-a", "never", "exec", "resume", "--json", "--skip-git-repo-check",
		"-m", "gpt-6.2-sol",
		"-c", `model_reasoning_effort="medium"`,
		"-c", `sandbox_mode="workspace-write"`,
		"thread-xyz",
		"-",
	}
	if !slices.Equal(cmd.Args, wantResume) {
		t.Fatalf("resume args:\n got: %v\nwant: %v", cmd.Args, wantResume)
	}
	if slices.Contains(cmd.Args, "--last") {
		t.Fatalf("resume must never pass --last: %v", cmd.Args)
	}

	// FullAccess start.
	cmd, err = c.BuildCommand(provider.CommandRequest{
		Binary:      bin,
		Model:       "gpt-6.2-sol",
		Effort:      policy.EffortLow,
		Permissions: policy.FullAccess,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(cmd.Args, " "), "--sandbox danger-full-access") {
		t.Fatalf("full-access args: %v", cmd.Args)
	}
}

func TestCodexReadOnlyFailClosed(t *testing.T) {
	for _, omit := range []string{"--sandbox", "--skip-git-repo-check", "--model"} {
		t.Run("omit_"+omit, func(t *testing.T) {
			bin := copyMockAs(t, "codex")
			t.Setenv("MOCKCLI_HELP_OMIT", omit)
			c := NewCodex()
			_, err := c.BuildCommand(provider.CommandRequest{
				Binary:      bin,
				Model:       "gpt-6.2-sol",
				Effort:      policy.EffortMedium,
				Permissions: policy.ReadOnly,
			})
			if !errors.Is(err, provider.ErrTierUnsupported) {
				t.Fatalf("got %v, want ErrTierUnsupported", err)
			}
			if !strings.Contains(err.Error(), omit) {
				t.Errorf("error %q missing flag name %q", err, omit)
			}
		})
	}
}

func TestCodexCheckReady(t *testing.T) {
	bin := copyMockAs(t, "codex")
	c := NewCodex()

	t.Setenv("MOCKCLI_AUTH_MODE", "ok")
	if err := c.CheckReady(context.Background(), bin); err != nil {
		t.Fatalf("CheckReady ok failed: %v", err)
	}

	t.Setenv("MOCKCLI_AUTH_MODE", "logged_out")
	if err := c.CheckReady(context.Background(), bin); err == nil || !strings.Contains(err.Error(), "codex login") {
		t.Fatalf("CheckReady logged_out got %v", err)
	}
}

func TestCodexParserAndClassify(t *testing.T) {
	c := NewCodex()
	p := c.NewParser()
	p.Feed([]byte(`{"type":"thread.started","thread_id":"th-123"}`))
	p.Feed([]byte(`{"type":"error","message":"Reconnecting... 1/5"}`))
	p.Feed([]byte(`{"type":"item.updated","item":{"type":"agent_message","text":"Drafting..."}}`))
	if got := p.Progress(); got != "Drafting..." {
		t.Fatalf("Progress() = %q", got)
	}
	p.Feed([]byte(`{"type":"item.completed","item":{"type":"agent_message","text":"All done"}}`))
	p.Feed([]byte(`{"type":"turn.completed","usage":{"input_tokens":200,"output_tokens":45}}`))

	res := p.Result()
	if res.ProviderSessionID != "th-123" || res.FinalMessage != "All done" || res.ErrorDetail != "" {
		t.Fatalf("unexpected result (transient error should clear on turn.completed): %+v", res)
	}
	if res.Stats == nil || res.Stats.InputTokens != 200 || res.Stats.OutputTokens != 45 {
		t.Fatalf("unexpected stats: %+v", res.Stats)
	}
	if err := p.CheckResume("th-123"); err != nil {
		t.Fatalf("CheckResume same ID failed: %v", err)
	}
	if err := p.CheckResume("th-other"); err == nil {
		t.Fatal("CheckResume mismatched ID should fail")
	}

	// turn.failed populates ErrorDetail and clears any partial agent message.
	pFail := c.NewParser()
	pFail.Feed([]byte(`{"type":"item.updated","item":{"type":"agent_message","text":"partial"}}`))
	pFail.Feed([]byte(`{"type":"turn.failed","error":{"message":"401 Unauthorized"}}`))
	failRes := pFail.Result()
	if failRes.ErrorDetail != "401 Unauthorized" || failRes.FinalMessage != "" {
		t.Fatalf("turn.failed result = %+v, want ErrorDetail=401 Unauthorized and empty FinalMessage", failRes)
	}

	// ClassifyFailure.
	if got := c.ClassifyFailure(1, []byte("thread/resume failed: no rollout found for thread id th-1"), provider.Result{}); got != errs.ReasonResumeBroken {
		t.Errorf("broken resume: got %q", got)
	}
	if got := c.ClassifyFailure(1, nil, provider.Result{ErrorDetail: "401 Unauthorized: Missing bearer"}); got != errs.ReasonAuthFailed {
		t.Errorf("auth failed: got %q", got)
	}
	if got := c.ClassifyFailure(1, []byte("429 Too Many Requests"), provider.Result{}); got != errs.ReasonRateLimited {
		t.Errorf("rate limited: got %q", got)
	}
	if got := c.ClassifyFailure(1, []byte("boom"), provider.Result{}); got != errs.ReasonCLIError {
		t.Errorf("cli error: got %q", got)
	}
}
