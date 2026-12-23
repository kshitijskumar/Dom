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

func TestClaudeAliasesAndResolve(t *testing.T) {
	c := NewClaude()
	if c.Name() != "claude" {
		t.Fatalf("Name() = %q", c.Name())
	}
	aliases := c.DefaultAliases()
	for _, name := range []string{"opus", "sonnet", "haiku", "fable"} {
		al, ok := aliases[name]
		if !ok || al.Provider != "claude" || al.Model != name {
			t.Errorf("alias %q = %+v (ok=%v)", name, al, ok)
		}
	}
	resolveCases := []struct {
		model string
		in    policy.Effort
		want  policy.Effort
	}{
		{"opus", policy.EffortLow, policy.EffortLow},
		{"opus", policy.EffortMax, policy.EffortMax},
		{"sonnet", policy.EffortMax, policy.EffortMax},
		{"fable", policy.EffortMax, policy.EffortMax},
		{"claude-opus-5-5", policy.EffortMax, policy.EffortMax},
		{"claude-opus-5-6", policy.EffortMax, policy.EffortMax},
		{"claude-sonnet-4-6", policy.EffortMax, policy.EffortMax},
		{"claude-opus-4-5", policy.EffortHigh, policy.EffortHigh},
		{"claude-opus-4-5", policy.EffortMax, policy.EffortHigh},
		{"claude-opus-4-5-20251101", policy.EffortMax, policy.EffortHigh},
		{"haiku", policy.EffortMax, ""},
		{"haiku", policy.EffortLow, ""},
		{"claude-haiku-4-5-20251001", policy.EffortMedium, ""},
		{"claude-sonnet-4-5-20250929", policy.EffortHigh, ""},
		{"claude-opus-4-0", policy.EffortHigh, ""},
		{"claude-opus-4-1", policy.EffortHigh, ""},
		{"claude-3-7-sonnet-20250219", policy.EffortMedium, ""},
		{"claude-custom-model", policy.EffortMax, policy.EffortMax},
	}
	for _, tc := range resolveCases {
		m, e, err := c.Resolve(tc.model, tc.in, nil)
		if err != nil || m != tc.model || e != tc.want {
			t.Errorf("Resolve(%q, %q) = (%q, %q, %v), want (%q, %q, nil)", tc.model, tc.in, m, e, err, tc.model, tc.want)
		}
	}
}

func TestClaudeBuildCommand(t *testing.T) {
	bin := copyMockAs(t, "claude")
	c := NewClaude()

	// ReadOnly start with delegation enabled.
	cmd, err := c.BuildCommand(provider.CommandRequest{
		Binary:          bin,
		Model:           "opus",
		Effort:          policy.EffortHigh,
		Permissions:     policy.ReadOnly,
		AllowDelegation: true,
	})
	if err != nil {
		t.Fatalf("BuildCommand ReadOnly start: %v", err)
	}
	if !cmd.StdinFromPrompt {
		t.Fatal("expected StdinFromPrompt=true")
	}
	wantStart := []string{
		bin, "-p", "--output-format", "stream-json", "--verbose", "--disable-slash-commands",
		"--model", "opus", "--effort", "high",
		"--permission-mode", "plan", "--permission-prompts", "none",
		"--tools", "Read,Glob,Grep,WebSearch,WebFetch",
		"--allowedTools", "WebSearch,WebFetch,mcp__dom__*",
	}
	if !slices.Equal(cmd.Args, wantStart) {
		t.Fatalf("args:\n got: %v\nwant: %v", cmd.Args, wantStart)
	}

	// Empty effective effort (e.g. haiku) omits --effort.
	cmd, err = c.BuildCommand(provider.CommandRequest{
		Binary:      bin,
		Model:       "haiku",
		Effort:      "",
		Permissions: policy.ReadOnly,
	})
	if err != nil {
		t.Fatalf("BuildCommand haiku empty effort: %v", err)
	}
	if slices.Contains(cmd.Args, "--effort") {
		t.Fatalf("expected --effort omitted when Effort is empty, got: %v", cmd.Args)
	}

	// ReadOnly resume with delegation disabled.
	cmd, err = c.BuildCommand(provider.CommandRequest{
		Binary:            bin,
		Model:             "sonnet",
		Effort:            policy.EffortMax,
		Permissions:       policy.ReadOnly,
		ProviderSessionID: "uuid-123",
		AllowDelegation:   false,
	})
	if err != nil {
		t.Fatalf("BuildCommand ReadOnly resume: %v", err)
	}
	joined := strings.Join(cmd.Args, " ")
	if !strings.Contains(joined, "--resume uuid-123") || strings.Contains(joined, "--continue") {
		t.Fatalf("resume args wrong: %v", cmd.Args)
	}
	if !strings.Contains(joined, "--strict-mcp-config") || !strings.Contains(joined, "--allowedTools WebSearch,WebFetch") || !strings.Contains(joined, "--disallowedTools mcp__dom__*") {
		t.Fatalf("delegation disabled args wrong: %v", cmd.Args)
	}

	// WorkspaceWrite with delegation true vs false.
	cmd, err = c.BuildCommand(provider.CommandRequest{
		Binary:          bin,
		Model:           "sonnet",
		Effort:          policy.EffortMedium,
		Permissions:     policy.WorkspaceWrite,
		AllowDelegation: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	joined = strings.Join(cmd.Args, " ")
	if !strings.Contains(joined, "--permission-mode acceptEdits --permission-prompts none") ||
		!strings.Contains(joined, `--settings {"sandbox":{"enabled":true,"autoAllowBashIfSandboxed":true,"allowUnsandboxedCommands":false}}`) ||
		!strings.Contains(joined, "--allowedTools Read,Glob,Grep,WebSearch,WebFetch,Bash,mcp__dom__*") {
		t.Fatalf("workspace-write allow delegation args: %v", cmd.Args)
	}

	cmd, err = c.BuildCommand(provider.CommandRequest{
		Binary:          bin,
		Model:           "sonnet",
		Effort:          policy.EffortMedium,
		Permissions:     policy.WorkspaceWrite,
		AllowDelegation: false,
	})
	if err != nil {
		t.Fatal(err)
	}
	joined = strings.Join(cmd.Args, " ")
	if !strings.Contains(joined, "--allowedTools Read,Glob,Grep,WebSearch,WebFetch,Bash --disallowedTools mcp__dom__*") {
		t.Fatalf("workspace-write disallow delegation args: %v", cmd.Args)
	}

	// FullAccess with delegation true vs false.
	cmd, err = c.BuildCommand(provider.CommandRequest{
		Binary:          bin,
		Model:           "opus",
		Effort:          policy.EffortLow,
		Permissions:     policy.FullAccess,
		AllowDelegation: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	joined = strings.Join(cmd.Args, " ")
	if !strings.Contains(joined, "--dangerously-skip-permissions") || strings.Contains(joined, "--disallowedTools") {
		t.Fatalf("full-access allow delegation args: %v", cmd.Args)
	}

	cmd, err = c.BuildCommand(provider.CommandRequest{
		Binary:          bin,
		Model:           "opus",
		Effort:          policy.EffortLow,
		Permissions:     policy.FullAccess,
		AllowDelegation: false,
	})
	if err != nil {
		t.Fatal(err)
	}
	joined = strings.Join(cmd.Args, " ")
	if !strings.Contains(joined, "--dangerously-skip-permissions") || !strings.Contains(joined, "--disallowedTools mcp__dom__*") {
		t.Fatalf("full-access disallow delegation args: %v", cmd.Args)
	}

	// Unknown tier fails closed.
	if _, err := c.BuildCommand(provider.CommandRequest{Binary: bin, Model: "opus", Effort: policy.EffortLow}); !errors.Is(err, provider.ErrTierUnsupported) {
		t.Fatalf("unset tier got %v, want ErrTierUnsupported", err)
	}
}

func TestClaudeReadOnlyFailClosed(t *testing.T) {
	cases := []struct {
		omit   string
		wantRO bool
		wantWW bool
	}{
		{omit: "--permission-prompts", wantRO: true, wantWW: true},
		{omit: "--disable-slash-commands", wantRO: true, wantWW: true},
		{omit: "--tools", wantRO: true, wantWW: false},
		{omit: "--strict-mcp-config", wantRO: true, wantWW: false},
		{omit: "--settings", wantRO: false, wantWW: true},
	}
	for _, tc := range cases {
		t.Run("omit_"+tc.omit, func(t *testing.T) {
			bin := copyMockAs(t, "claude")
			t.Setenv("MOCKCLI_HELP_OMIT", tc.omit)
			c := NewClaude()

			_, roErr := c.BuildCommand(provider.CommandRequest{
				Binary:      bin,
				Model:       "opus",
				Effort:      policy.EffortMedium,
				Permissions: policy.ReadOnly,
			})
			if tc.wantRO {
				if !errors.Is(roErr, provider.ErrTierUnsupported) {
					t.Fatalf("ReadOnly got %v, want ErrTierUnsupported", roErr)
				}
				if !strings.Contains(roErr.Error(), tc.omit) || !strings.Contains(roErr.Error(), "claude update") {
					t.Errorf("ReadOnly error %q missing actionable detail", roErr)
				}
			} else if roErr != nil {
				t.Fatalf("ReadOnly unexpectedly failed when omitting %s: %v", tc.omit, roErr)
			}

			_, wwErr := c.BuildCommand(provider.CommandRequest{
				Binary:      bin,
				Model:       "opus",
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

func TestClaudeCheckReady(t *testing.T) {
	bin := copyMockAs(t, "claude")
	c := NewClaude()

	t.Setenv("MOCKCLI_AUTH_MODE", "ok")
	if err := c.CheckReady(context.Background(), bin); err != nil {
		t.Fatalf("CheckReady ok failed: %v", err)
	}

	t.Setenv("MOCKCLI_AUTH_MODE", "trailing")
	if err := c.CheckReady(context.Background(), bin); err != nil {
		t.Fatalf("CheckReady trailing JSON failed: %v", err)
	}

	t.Setenv("MOCKCLI_AUTH_MODE", "logged_out")
	if err := c.CheckReady(context.Background(), bin); err == nil || !strings.Contains(err.Error(), "claude auth login") {
		t.Fatalf("CheckReady logged_out got %v", err)
	}

	t.Setenv("MOCKCLI_AUTH_MODE", "error")
	if err := c.CheckReady(context.Background(), bin); err == nil || !strings.Contains(err.Error(), "claude auth login") {
		t.Fatalf("CheckReady error got %v", err)
	}

	// Cancelled context after capability cache hit reports probe failure, not auth failure.
	ctxCancel, cancel := context.WithCancel(context.Background())
	cancel()
	if err := c.CheckReady(ctxCancel, bin); !errors.Is(err, context.Canceled) {
		t.Fatalf("CheckReady cancelled got %v, want context.Canceled", err)
	}

	// Missing read-only flags fails CheckReady.
	binBad := copyMockAs(t, "claude")
	t.Setenv("MOCKCLI_AUTH_MODE", "ok")
	t.Setenv("MOCKCLI_HELP_OMIT", "--tools")
	if err := c.CheckReady(context.Background(), binBad); !errors.Is(err, provider.ErrTierUnsupported) {
		t.Fatalf("CheckReady missing flags got %v, want ErrTierUnsupported", err)
	}
}

func TestClaudeParserAndClassify(t *testing.T) {
	c := NewClaude()
	p := c.NewParser()
	p.Feed([]byte(`{"type":"system","subtype":"init","session_id":"sess-abc"}`))
	p.Feed([]byte(`{"type":"assistant","session_id":"sess-abc","message":{"content":[{"type":"text","text":"Working..."}]}}`))
	if got := p.Progress(); got != "Working..." {
		t.Fatalf("Progress() = %q, want Working...", got)
	}
	p.Feed([]byte(`{"type":"result","session_id":"sess-abc","result":"Done!","total_cost_usd":0.042,"usage":{"input_tokens":100,"cache_creation_input_tokens":20,"cache_read_input_tokens":30,"output_tokens":50}}`))

	res := p.Result()
	if res.ProviderSessionID != "sess-abc" || res.FinalMessage != "Done!" || res.ErrorDetail != "" {
		t.Fatalf("unexpected result: %+v", res)
	}
	if res.Stats == nil || res.Stats.InputTokens != 150 || res.Stats.OutputTokens != 50 || res.Stats.CostUSD != 0.042 {
		t.Fatalf("unexpected stats: %+v", res.Stats)
	}
	if err := p.CheckResume("sess-abc"); err != nil {
		t.Fatalf("CheckResume same ID failed: %v", err)
	}
	if err := p.CheckResume("other-id"); err == nil {
		t.Fatal("CheckResume mismatched ID should fail")
	}

	// is_error: true populates ErrorDetail without falling back to assistant text.
	pErr := c.NewParser()
	pErr.Feed([]byte(`{"type":"assistant","session_id":"sess-1","message":{"content":[{"type":"text","text":"partial text"}]}}`))
	pErr.Feed([]byte(`{"type":"result","session_id":"sess-1","is_error":true,"errors":["rate_limit reached"]}`))
	errRes := pErr.Result()
	if errRes.FinalMessage != "" {
		t.Fatalf("expected empty FinalMessage on is_error, got %q", errRes.FinalMessage)
	}
	if errRes.ErrorDetail != "rate_limit reached" {
		t.Fatalf("ErrorDetail = %q", errRes.ErrorDetail)
	}

	// ClassifyFailure from stderr and ErrorDetail.
	if got := c.ClassifyFailure(1, []byte("No conversation found with session ID: x"), provider.Result{}); got != errs.ReasonResumeBroken {
		t.Errorf("broken resume stderr: got %q", got)
	}
	if got := c.ClassifyFailure(1, nil, provider.Result{ErrorDetail: "Invalid session ID"}); got != errs.ReasonResumeBroken {
		t.Errorf("broken resume ErrorDetail: got %q", got)
	}
	if got := c.ClassifyFailure(1, []byte("Not logged in, please run /login"), provider.Result{}); got != errs.ReasonAuthFailed {
		t.Errorf("auth failed: got %q", got)
	}
	if got := c.ClassifyFailure(0, nil, provider.Result{ErrorDetail: "429 Too Many Requests"}); got != errs.ReasonRateLimited {
		t.Errorf("rate limited: got %q", got)
	}
	if got := c.ClassifyFailure(1, nil, provider.Result{ErrorDetail: "You've hit your 5-hour limit · resets 3pm"}); got != errs.ReasonRateLimited {
		t.Errorf("claude subscription limit: got %q", got)
	}
	if got := c.ClassifyFailure(1, nil, provider.Result{ErrorDetail: "Credit balance is too low"}); got != errs.ReasonRateLimited {
		t.Errorf("claude credit balance limit: got %q", got)
	}
	if got := c.ClassifyFailure(1, []byte("something else"), provider.Result{}); got != errs.ReasonCLIError {
		t.Errorf("cli error: got %q", got)
	}
}
