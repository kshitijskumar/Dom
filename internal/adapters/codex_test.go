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
	if len(aliases) != 1 {
		t.Fatalf("DefaultAliases() = %+v, want only codex", aliases)
	}
	al, ok := aliases["codex"]
	if !ok || al.Provider != "codex" || al.Model != "" {
		t.Fatalf("alias codex = %+v (ok=%v), want empty default model", al, ok)
	}

	astraMeta := &provider.DiscoveredModel{
		ID:               "gpt-6.3-astra",
		SupportedEfforts: []policy.Effort{policy.EffortLow, policy.EffortMedium, policy.EffortHigh, effortXHigh, policy.EffortMax},
	}
	gpt55Meta := &provider.DiscoveredModel{
		ID:               "gpt-5.5",
		SupportedEfforts: []policy.Effort{policy.EffortLow, policy.EffortMedium, policy.EffortHigh, effortXHigh},
	}
	hiddenMeta := &provider.DiscoveredModel{
		ID:               "gpt-hidden-internal",
		Hidden:           true,
		SupportedEfforts: []policy.Effort{policy.EffortLow, policy.EffortMedium, policy.EffortHigh, effortXHigh},
	}

	cases := []struct {
		model string
		in    policy.Effort
		meta  *provider.DiscoveredModel
		want  policy.Effort
	}{
		{"gpt-6.3-astra", policy.EffortLow, astraMeta, policy.EffortLow},
		{"gpt-6.3-astra", policy.EffortMax, astraMeta, policy.EffortMax},
		{"gpt-5.5", policy.EffortHigh, gpt55Meta, policy.EffortHigh},
		{"gpt-5.5", policy.EffortMax, gpt55Meta, effortXHigh},
		{"gpt-hidden-internal", policy.EffortMax, hiddenMeta, effortXHigh},
		// Uncached or discovery failure passes max through untouched.
		{"gpt-7-brand-new", policy.EffortMax, nil, policy.EffortMax},
		{"custom-unverified-codex", policy.EffortMax, nil, policy.EffortMax},
	}
	for _, tc := range cases {
		m, eff, err := c.Resolve(tc.model, tc.in, tc.meta)
		if err != nil || m != tc.model || eff != tc.want {
			t.Errorf("Resolve(%q, %q) = (%q, %q, %v), want %q", tc.model, tc.in, m, eff, err, tc.want)
		}
	}
}

func TestCodexParseModelsPriorityAndHidden(t *testing.T) {
	raw := []byte(`{
		"models": [
			{"slug":"gpt-6-astra","display_name":"GPT-6 Astra","visibility":"list","priority":10,"supported_reasoning_levels":[{"effort":"max"}]},
			{"slug":"gpt-6.3-astra","display_name":"GPT-6.3 Astra","visibility":"list","priority":2,"supported_reasoning_levels":[{"effort":"low"},{"effort":"max"},{"effort":"ultra"}]},
			{"slug":"gpt-9-astra","display_name":"GPT-9 Hidden Astra","visibility":"hide","priority":0,"supported_reasoning_levels":[{"effort":"xhigh"}]}
		]
	}`)
	models, err := parseCodexModels(raw)
	if err != nil {
		t.Fatalf("parseCodexModels: %v", err)
	}
	byID := map[string]provider.DiscoveredModel{}
	for _, m := range models {
		byID[m.ID] = m
	}
	if a := byID["gpt-6.3-astra"]; !slices.Equal(a.ShortAliases, []string{"astra"}) {
		t.Fatalf("expected gpt-6.3-astra to own astra alias, got %+v", a)
	}
	if old := byID["gpt-6-astra"]; len(old.ShortAliases) != 0 {
		t.Fatalf("expected lower-priority gpt-6-astra to have no alias, got %+v", old)
	}
	if hid := byID["gpt-9-astra"]; !hid.Hidden || len(hid.ShortAliases) != 0 {
		t.Fatalf("expected hidden model excluded from alias derivation, got %+v", hid)
	}
}

func TestCodexBuildCommandOmitsEmptyModel(t *testing.T) {
	bin := copyMockAs(t, "codex")
	c := NewCodex()
	cmd, err := c.BuildCommand(provider.CommandRequest{
		Binary:      bin,
		Model:       "",
		Effort:      policy.EffortMedium,
		Permissions: policy.ReadOnly,
	})
	if err != nil {
		t.Fatalf("BuildCommand: %v", err)
	}
	if slices.Contains(cmd.Args, "-m") {
		t.Fatalf("expected -m omitted when Model is empty, got %v", cmd.Args)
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
