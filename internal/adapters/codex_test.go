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
		"codex":         "gpt-6.1-sol",
		"sol":           "gpt-6.1-sol",
		"gpt-6.1-sol":   "gpt-6.1-sol",
		"sol-6":         "gpt-6-sol",
		"gpt-6-sol":     "gpt-6-sol",
		"luna":          "gpt-6-luna",
		"gpt-6-luna":    "gpt-6-luna",
		"terra":         "gpt-5.6-terra",
		"gpt-5.6-terra": "gpt-5.6-terra",
		"astra":         "gpt-6-astra",
		"gpt-6-astra":   "gpt-6-astra",
	}
	for k, wantModel := range want {
		al, ok := aliases[k]
		if !ok || al.Provider != "codex" || al.Model != wantModel {
			t.Errorf("alias %q = %+v (ok=%v), want model %q", k, al, ok, wantModel)
		}
	}

	// Effort clamping: gpt-6.x / gpt-5.6-* pass max through; gpt-5.5* clamps max to xhigh.
	cases := []struct {
		model string
		in    policy.Effort
		want  policy.Effort
	}{
		{"gpt-6.1-sol", policy.EffortLow, policy.EffortLow},
		{"gpt-6.1-sol", policy.EffortMedium, policy.EffortMedium},
		{"gpt-6.1-sol", policy.EffortHigh, policy.EffortHigh},
		{"gpt-6.1-sol", policy.EffortMax, policy.EffortMax},
		{"gpt-6-sol", policy.EffortMax, policy.EffortMax},
		{"gpt-5.6-terra", policy.EffortMax, policy.EffortMax},
		{"gpt-6-astra", policy.EffortMax, policy.EffortMax},
		{"gpt-daybreak-blue-latest", policy.EffortMax, policy.EffortMax},
		{"gpt-daybreak-red-latest", policy.EffortMax, policy.EffortMax},
		{"codex-auto-review", policy.EffortMax, policy.EffortMax},
		{"gpt-5.5", policy.EffortHigh, policy.EffortHigh},
		{"gpt-5.5", policy.EffortMax, effortXHigh},
		{"gpt-5.5-codex", policy.EffortMax, effortXHigh},
		{"custom-unverified-codex", policy.EffortMax, effortXHigh},
	}
	for _, tc := range cases {
		m, eff, err := c.Resolve(tc.model, tc.in)
		if err != nil || m != tc.model || eff != tc.want {
			t.Errorf("Resolve(%q, %q) = (%q, %q, %v), want %q", tc.model, tc.in, m, eff, err, tc.want)
		}
	}
}

func TestCodexBuildCommand(t *testing.T) {
	bin := copyMockAs(t, "codex")
	c := NewCodex()

	// Start read-only (includes --ignore-rules).
	cmd, err := c.BuildCommand(provider.CommandRequest{
		Binary:          bin,
		Model:           "gpt-6.1-sol",
		Effort:          effortXHigh,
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
		bin, "-a", "never", "exec", "--json", "--skip-git-repo-check", "--ignore-rules",
		"-m", "gpt-6.1-sol",
		"-c", `model_reasoning_effort="xhigh"`,
		"-c", "mcp_servers.dom.enabled=false",
		"--sandbox", "read-only",
		"-",
	}
	if !slices.Equal(cmd.Args, wantStart) {
		t.Fatalf("start args:\n got: %v\nwant: %v", cmd.Args, wantStart)
	}

	// Resume read-only (includes --ignore-rules, never --last).
	cmd, err = c.BuildCommand(provider.CommandRequest{
		Binary:            bin,
		Model:             "gpt-6.1-sol",
		Effort:            policy.EffortHigh,
		Permissions:       policy.ReadOnly,
		ProviderSessionID: "thread-ro",
	})
	if err != nil {
		t.Fatalf("BuildCommand read-only resume: %v", err)
	}
	wantROResume := []string{
		bin, "-a", "never", "exec", "resume", "--json", "--skip-git-repo-check", "--ignore-rules",
		"-m", "gpt-6.1-sol",
		"-c", `model_reasoning_effort="high"`,
		"-c", "mcp_servers.dom.enabled=false",
		"-c", `sandbox_mode="read-only"`,
		"thread-ro",
		"-",
	}
	if !slices.Equal(cmd.Args, wantROResume) {
		t.Fatalf("read-only resume args:\n got: %v\nwant: %v", cmd.Args, wantROResume)
	}

	// Resume workspace-write (no --ignore-rules, never --last, uses -c sandbox_mode="workspace-write").
	cmd, err = c.BuildCommand(provider.CommandRequest{
		Binary:            bin,
		Model:             "gpt-6.1-sol",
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
		"-m", "gpt-6.1-sol",
		"-c", `model_reasoning_effort="medium"`,
		"-c", "mcp_servers.dom.enabled=false",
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
	cases := []struct {
		omit   string
		wantRO bool
		wantWW bool
	}{
		{omit: "--sandbox", wantRO: true, wantWW: true},
		{omit: "--skip-git-repo-check", wantRO: true, wantWW: true},
		{omit: "--model", wantRO: true, wantWW: true},
		{omit: "--config", wantRO: true, wantWW: true},
		{omit: "--ignore-rules", wantRO: true, wantWW: false},
	}
	for _, tc := range cases {
		t.Run("omit_"+tc.omit, func(t *testing.T) {
			bin := copyMockAs(t, "codex")
			t.Setenv("MOCKCLI_HELP_OMIT", tc.omit)
			c := NewCodex()

			_, roErr := c.BuildCommand(provider.CommandRequest{
				Binary:      bin,
				Model:       "gpt-6.1-sol",
				Effort:      policy.EffortMedium,
				Permissions: policy.ReadOnly,
			})
			if tc.wantRO {
				if !errors.Is(roErr, provider.ErrTierUnsupported) {
					t.Fatalf("ReadOnly got %v, want ErrTierUnsupported", roErr)
				}
				if !strings.Contains(roErr.Error(), tc.omit) {
					t.Errorf("ReadOnly error %q missing flag name %q", roErr, tc.omit)
				}
			} else if roErr != nil {
				t.Fatalf("ReadOnly unexpectedly failed: %v", roErr)
			}

			_, wwErr := c.BuildCommand(provider.CommandRequest{
				Binary:      bin,
				Model:       "gpt-6.1-sol",
				Effort:      policy.EffortMedium,
				Permissions: policy.WorkspaceWrite,
			})
			if tc.wantWW {
				if !errors.Is(wwErr, provider.ErrTierUnsupported) {
					t.Fatalf("WorkspaceWrite got %v, want ErrTierUnsupported", wwErr)
				}
			} else if wwErr != nil {
				t.Fatalf("WorkspaceWrite unexpectedly failed when omitting %s: %v", tc.omit, wwErr)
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
	if got := c.ClassifyFailure(1, nil, provider.Result{ErrorDetail: "You've hit your usage limit. Upgrade to Plus/Pro to continue."}); got != errs.ReasonRateLimited {
		t.Errorf("codex usage limit: got %q", got)
	}
	if got := c.ClassifyFailure(1, []byte("boom"), provider.Result{}); got != errs.ReasonCLIError {
		t.Errorf("cli error: got %q", got)
	}
}
