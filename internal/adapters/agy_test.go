package adapters

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/kshitijskumar/dom/internal/errs"
	"github.com/kshitijskumar/dom/internal/platform"
	"github.com/kshitijskumar/dom/internal/policy"
	"github.com/kshitijskumar/dom/internal/provider"
)

func TestAgyAliasesAndResolve(t *testing.T) {
	a := NewAgy()
	if a.Name() != "agy" {
		t.Fatalf("Name() = %q", a.Name())
	}
	if got := a.DefaultAliases(); len(got) != 0 {
		t.Fatalf("DefaultAliases() = %+v, want empty", got)
	}

	neonMeta := &provider.DiscoveredModel{
		ID:               "gemini-4-neon",
		SupportedEfforts: []policy.Effort{policy.EffortLow, policy.EffortMedium, policy.EffortHigh, effortXHigh},
	}
	carbonMeta := &provider.DiscoveredModel{
		ID:               "gemini-4-carbon",
		SupportedEfforts: []policy.Effort{policy.EffortLow, policy.EffortMedium, policy.EffortHigh},
	}
	claudeMeta := &provider.DiscoveredModel{
		ID:               "claude-opus-5-5",
		SupportedEfforts: []policy.Effort{policy.EffortLow, policy.EffortMedium, policy.EffortHigh},
	}
	noEffortMeta := &provider.DiscoveredModel{
		ID: "gemini-pro-orchestrator-neon",
	}

	resolveCases := []struct {
		model string
		in    policy.Effort
		meta  *provider.DiscoveredModel
		want  policy.Effort
	}{
		{"gemini-4-neon", policy.EffortLow, neonMeta, policy.EffortLow},
		{"gemini-4-neon", policy.EffortMedium, neonMeta, policy.EffortMedium},
		{"gemini-4-neon", policy.EffortHigh, neonMeta, policy.EffortHigh},
		{"gemini-4-neon", policy.EffortMax, neonMeta, effortXHigh},
		{"gemini-4-carbon", policy.EffortHigh, carbonMeta, policy.EffortHigh},
		{"gemini-4-carbon", policy.EffortMax, carbonMeta, policy.EffortHigh},
		{"claude-opus-5-5", policy.EffortMax, claudeMeta, policy.EffortHigh},
		{"gemini-pro-orchestrator-neon", policy.EffortMedium, noEffortMeta, ""},
		{"gemini-pro-orchestrator-neon", policy.EffortMax, noEffortMeta, ""},
		{"gemini-custom", policy.EffortLow, nil, policy.EffortLow},
		{"gemini-custom", policy.EffortMax, nil, effortXHigh},
		{"gemini-4-carbon-high", policy.EffortMedium, carbonMeta, policy.EffortHigh},
		{"gemini-4-neon-xhigh", policy.EffortLow, neonMeta, effortXHigh},
		{"claude-opus-5-5-low", policy.EffortHigh, claudeMeta, policy.EffortLow},
	}
	for _, tc := range resolveCases {
		m, e, err := a.Resolve(tc.model, tc.in, tc.meta)
		if err != nil || m != tc.model || e != tc.want {
			t.Errorf("Resolve(%q, %q) = (%q, %q, %v), want (%q, %q, nil)", tc.model, tc.in, m, e, err, tc.model, tc.want)
		}
	}
}

func TestAgyDiscoverModels(t *testing.T) {
	models := parseAgyModels([]byte(strings.Join([]string{
		"gemini-4-neon-low\tGemini 4 Neon (Low)",
		"gemini-4-neon-medium\tGemini 4 Neon (Medium)",
		"gemini-4-neon-high\tGemini 4 Neon (High)",
		"gemini-4-neon-xhigh\tGemini 4 Neon (XHigh)",
		"gemini-helium-low\tGemini Helium (Low)",
		"gemini-helium-xhigh\tGemini Helium (XHigh)",
		"gemini-pro-orchestrator-neon\tGemini Pro Orchestrator Neon",
		"gemini-4-dup\tDup A",
		"gemini-5-dup\tDup B",
		"malformed-line-without-tab",
	}, "\n")))

	byID := map[string]provider.DiscoveredModel{}
	for _, m := range models {
		byID[m.ID] = m
	}
	if neon := byID["gemini-4-neon"]; !slices.Equal(neon.ShortAliases, []string{"neon"}) ||
		!slices.Equal(neon.SupportedEfforts, []policy.Effort{policy.EffortLow, policy.EffortMedium, policy.EffortHigh, effortXHigh}) ||
		neon.DisplayName != "Gemini 4 Neon" {
		t.Fatalf("unexpected gemini-4-neon: %+v", neon)
	}
	if helium := byID["gemini-helium"]; !slices.Equal(helium.ShortAliases, []string{"helium"}) {
		t.Fatalf("unexpected gemini-helium: %+v", helium)
	}
	if orch := byID["gemini-pro-orchestrator-neon"]; len(orch.SupportedEfforts) != 0 || len(orch.ShortAliases) != 0 {
		t.Fatalf("unexpected orchestrator model: %+v", orch)
	}
	if dupA := byID["gemini-4-dup"]; len(dupA.ShortAliases) != 0 {
		t.Fatalf("expected ambiguous short alias dropped for gemini-4-dup, got %+v", dupA)
	}
	if dupB := byID["gemini-5-dup"]; len(dupB.ShortAliases) != 0 {
		t.Fatalf("expected ambiguous short alias dropped for gemini-5-dup, got %+v", dupB)
	}
}

func parseSettingsFlag(t *testing.T, args []string) agySettings {
	t.Helper()
	for i := 0; i < len(args)-1; i++ {
		if args[i] == "--settings" {
			var s agySettings
			if err := json.Unmarshal([]byte(args[i+1]), &s); err != nil {
				t.Fatalf("unmarshal --settings %q: %v", args[i+1], err)
			}
			return s
		}
	}
	t.Fatalf("--settings flag not found in %v", args)
	return agySettings{}
}

func TestAgyBuildCommand(t *testing.T) {
	bin := copyMockAs(t, "agy")
	a := NewAgy()
	promptFile := filepath.Join(t.TempDir(), "prompt.txt")
	if err := os.WriteFile(promptFile, []byte("-leading-dash prompt"), 0o600); err != nil {
		t.Fatal(err)
	}

	// ReadOnly start with delegation enabled.
	cmd, err := a.BuildCommand(provider.CommandRequest{
		Binary:          bin,
		Model:           "gemini-4-neon",
		Effort:          policy.EffortMedium,
		Permissions:     policy.ReadOnly,
		PromptPath:      promptFile,
		AllowDelegation: true,
	})
	if err != nil {
		t.Fatalf("BuildCommand ReadOnly: %v", err)
	}
	if cmd.StdinFromPrompt {
		t.Fatal("expected StdinFromPrompt=false for agy")
	}
	if !slices.Contains(cmd.Args, "--disable-slash-commands") {
		t.Fatalf("expected --disable-slash-commands in args: %v", cmd.Args)
	}
	if got := cmd.Args[len(cmd.Args)-1]; got != "--print=-leading-dash prompt" {
		t.Fatalf("last arg = %q, want --print=-leading-dash prompt", got)
	}
	s := parseSettingsFlag(t, cmd.Args)
	if !slices.Contains(s.Permissions.Allow, "read_file(*)") || !slices.Contains(s.Permissions.Allow, "read_url(*)") || !slices.Contains(s.Permissions.Allow, "mcp(dom/*)") {
		t.Fatalf("read-only allow = %v", s.Permissions.Allow)
	}
	for _, d := range []string{"write_file(*)", "command(*)", "execute_url(*)", "download_url(*)"} {
		if !slices.Contains(s.Permissions.Deny, d) {
			t.Errorf("read-only deny missing %q: %v", d, s.Permissions.Deny)
		}
	}

	// Effort-suffixed raw model omits --effort so agy never reports a conflict.
	cmd, err = a.BuildCommand(provider.CommandRequest{
		Binary:      bin,
		Model:       "gemini-4-carbon-high",
		Effort:      policy.EffortHigh,
		Permissions: policy.ReadOnly,
		PromptPath:  promptFile,
	})
	if err != nil {
		t.Fatalf("BuildCommand suffixed model: %v", err)
	}
	if slices.Contains(cmd.Args, "--effort") {
		t.Fatalf("suffixed model should omit --effort, got args: %v", cmd.Args)
	}

	// ReadOnly resume with delegation disabled.
	cmd, err = a.BuildCommand(provider.CommandRequest{
		Binary:            bin,
		Model:             "gemini-4-neon",
		Effort:            policy.EffortHigh,
		Permissions:       policy.ReadOnly,
		PromptPath:        promptFile,
		ProviderSessionID: "conv-99",
		AllowDelegation:   false,
	})
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(cmd.Args, " ")
	if !strings.Contains(joined, "--conversation conv-99") || strings.Contains(joined, "--continue") {
		t.Fatalf("resume args wrong: %v", cmd.Args)
	}
	s = parseSettingsFlag(t, cmd.Args)
	if slices.Contains(s.Permissions.Allow, "mcp(dom/*)") || !slices.Contains(s.Permissions.Deny, "mcp(*)") {
		t.Fatalf("read-only disallow delegation settings: %+v", s)
	}

	// WorkspaceWrite with delegation true vs false.
	cmd, err = a.BuildCommand(provider.CommandRequest{
		Binary:          bin,
		Model:           "gemini-4-carbon",
		Effort:          policy.EffortLow,
		Permissions:     policy.WorkspaceWrite,
		PromptPath:      promptFile,
		AllowDelegation: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	joined = strings.Join(cmd.Args, " ")
	if !strings.Contains(joined, "--mode accept-edits --sandbox") {
		t.Fatalf("workspace-write flags missing: %v", cmd.Args)
	}
	s = parseSettingsFlag(t, cmd.Args)
	if !slices.Contains(s.Permissions.Allow, "read_file(*)") || !slices.Contains(s.Permissions.Allow, "read_url(*)") || !slices.Contains(s.Permissions.Allow, "command(*)") || !slices.Contains(s.Permissions.Allow, "mcp(dom/*)") {
		t.Fatalf("workspace-write allow = %v", s.Permissions.Allow)
	}

	cmd, err = a.BuildCommand(provider.CommandRequest{
		Binary:          bin,
		Model:           "gemini-4-carbon",
		Effort:          policy.EffortLow,
		Permissions:     policy.WorkspaceWrite,
		PromptPath:      promptFile,
		AllowDelegation: false,
	})
	if err != nil {
		t.Fatal(err)
	}
	s = parseSettingsFlag(t, cmd.Args)
	if slices.Contains(s.Permissions.Allow, "mcp(dom/*)") || !slices.Contains(s.Permissions.Deny, "mcp(dom/*)") {
		t.Fatalf("workspace-write disallow delegation settings: %+v", s)
	}

	// FullAccess with delegation true vs false.
	cmd, err = a.BuildCommand(provider.CommandRequest{
		Binary:          bin,
		Model:           "gemini-4-neon",
		Effort:          policy.EffortMax,
		Permissions:     policy.FullAccess,
		PromptPath:      promptFile,
		AllowDelegation: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(cmd.Args, "--dangerously-skip-permissions") {
		t.Fatalf("full-access missing --dangerously-skip-permissions: %v", cmd.Args)
	}
	s = parseSettingsFlag(t, cmd.Args)
	if !slices.Contains(s.Permissions.Allow, "mcp(dom/*)") || len(s.Permissions.Deny) != 0 {
		t.Fatalf("full-access allow delegation settings: %+v", s)
	}

	cmd, err = a.BuildCommand(provider.CommandRequest{
		Binary:          bin,
		Model:           "gemini-4-neon",
		Effort:          policy.EffortMax,
		Permissions:     policy.FullAccess,
		PromptPath:      promptFile,
		AllowDelegation: false,
	})
	if err != nil {
		t.Fatal(err)
	}
	s = parseSettingsFlag(t, cmd.Args)
	if !slices.Contains(s.Permissions.Deny, "mcp(dom/*)") {
		t.Fatalf("full-access disallow delegation settings: %+v", s)
	}

	// Empty prompt file fails.
	emptyFile := filepath.Join(t.TempDir(), "empty.txt")
	if err := os.WriteFile(emptyFile, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := a.BuildCommand(provider.CommandRequest{
		Binary:      bin,
		Model:       "gemini-4-neon",
		Effort:      policy.EffortLow,
		Permissions: policy.ReadOnly,
		PromptPath:  emptyFile,
	}); err == nil {
		t.Fatal("expected error on empty prompt file")
	}

	// Prompt containing NUL byte fails early.
	nulFile := filepath.Join(t.TempDir(), "nul.txt")
	if err := os.WriteFile(nulFile, []byte("hello\x00world"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := a.BuildCommand(provider.CommandRequest{
		Binary:      bin,
		Model:       "gemini-4-neon",
		Effort:      policy.EffortLow,
		Permissions: policy.ReadOnly,
		PromptPath:  nulFile,
	}); err == nil || !strings.Contains(err.Error(), "NUL") {
		t.Fatalf("expected NUL byte error, got %v", err)
	}

	// Prompt exceeding platform.MaxArgBytes() fails early.
	bigFile := filepath.Join(t.TempDir(), "big.txt")
	if err := os.WriteFile(bigFile, []byte(strings.Repeat("a", platform.MaxArgBytes()+1)), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := a.BuildCommand(provider.CommandRequest{
		Binary:      bin,
		Model:       "gemini-4-neon",
		Effort:      policy.EffortLow,
		Permissions: policy.ReadOnly,
		PromptPath:  bigFile,
	}); err == nil || !strings.Contains(err.Error(), "exceeds maximum") {
		t.Fatalf("expected max prompt size error, got %v", err)
	}
}

func TestAgyReadOnlyFailClosed(t *testing.T) {
	bin := copyMockAs(t, "agy")
	t.Setenv("MOCKCLI_HELP_OMIT", "--settings")
	a := NewAgy()
	promptFile := filepath.Join(t.TempDir(), "prompt.txt")
	if err := os.WriteFile(promptFile, []byte("hi"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := a.BuildCommand(provider.CommandRequest{
		Binary:      bin,
		Model:       "gemini-4-neon",
		Effort:      policy.EffortMedium,
		Permissions: policy.ReadOnly,
		PromptPath:  promptFile,
	})
	if !errors.Is(err, provider.ErrTierUnsupported) {
		t.Fatalf("got %v, want ErrTierUnsupported", err)
	}
	if !strings.Contains(err.Error(), "--settings") || !strings.Contains(err.Error(), "agy update") {
		t.Errorf("error %q missing actionable detail", err)
	}
	// WorkspaceWrite also fails closed when required flags are missing.
	_, err = a.BuildCommand(provider.CommandRequest{
		Binary:      bin,
		Model:       "gemini-4-neon",
		Effort:      policy.EffortMedium,
		Permissions: policy.WorkspaceWrite,
		PromptPath:  promptFile,
	})
	if !errors.Is(err, provider.ErrTierUnsupported) {
		t.Fatalf("WorkspaceWrite got %v, want ErrTierUnsupported", err)
	}

	// ReadOnly does not require --mode/--sandbox; WorkspaceWrite does.
	binNoSandbox := copyMockAs(t, "agy")
	t.Setenv("MOCKCLI_HELP_OMIT", "--mode,--sandbox")
	a2 := NewAgy()
	if _, err := a2.BuildCommand(provider.CommandRequest{
		Binary:      binNoSandbox,
		Model:       "gemini-4-neon",
		Effort:      policy.EffortMedium,
		Permissions: policy.ReadOnly,
		PromptPath:  promptFile,
	}); err != nil {
		t.Fatalf("ReadOnly without --mode/--sandbox should succeed, got: %v", err)
	}
	if _, err := a2.BuildCommand(provider.CommandRequest{
		Binary:      binNoSandbox,
		Model:       "gemini-4-neon",
		Effort:      policy.EffortMedium,
		Permissions: policy.WorkspaceWrite,
		PromptPath:  promptFile,
	}); !errors.Is(err, provider.ErrTierUnsupported) {
		t.Fatalf("WorkspaceWrite without --mode/--sandbox got %v, want ErrTierUnsupported", err)
	}
}

func TestAgyCheckReady(t *testing.T) {
	bin := copyMockAs(t, "agy")
	a := NewAgy()

	t.Setenv("MOCKCLI_AUTH_MODE", "ok")
	if err := a.CheckReady(context.Background(), bin); err != nil {
		t.Fatalf("CheckReady ok failed: %v", err)
	}

	t.Setenv("MOCKCLI_AUTH_MODE", "logged_out")
	if err := a.CheckReady(context.Background(), bin); err == nil || !strings.Contains(err.Error(), "agy login") {
		t.Fatalf("CheckReady logged_out got %v", err)
	}

	binBad := copyMockAs(t, "agy")
	t.Setenv("MOCKCLI_AUTH_MODE", "ok")
	t.Setenv("MOCKCLI_HELP_OMIT", "--settings")
	if err := a.CheckReady(context.Background(), binBad); !errors.Is(err, provider.ErrTierUnsupported) {
		t.Fatalf("CheckReady missing --settings got %v, want ErrTierUnsupported", err)
	}
}

func TestAgyVersionGates(t *testing.T) {
	promptFile := filepath.Join(t.TempDir(), "prompt.txt")
	if err := os.WriteFile(promptFile, []byte("hi"), 0o600); err != nil {
		t.Fatal(err)
	}

	// < 1.5.8 fails closed with ErrTierUnsupported for ReadOnly.
	t.Run("below_1_5_8_blocks_readonly", func(t *testing.T) {
		bin := copyMockAs(t, "agy")
		t.Setenv("MOCKCLI_AGY_VERSION", "1.5.7")
		a := NewAgy()
		_, err := a.BuildCommand(provider.CommandRequest{
			Binary:      bin,
			Model:       "gemini-4-neon",
			Effort:      policy.EffortMedium,
			Permissions: policy.ReadOnly,
			PromptPath:  promptFile,
		})
		if !errors.Is(err, provider.ErrTierUnsupported) || !strings.Contains(err.Error(), "1.5.8") {
			t.Fatalf("got %v, want ErrTierUnsupported mentioning 1.5.8", err)
		}
	})

	// 1.5.10 allows ReadOnly start, but refuses resume (< 1.5.20).
	t.Run("1_5_10_allows_readonly_blocks_resume", func(t *testing.T) {
		bin := copyMockAs(t, "agy")
		t.Setenv("MOCKCLI_AGY_VERSION", "1.5.10")
		a := NewAgy()
		if _, err := a.BuildCommand(provider.CommandRequest{
			Binary:      bin,
			Model:       "gemini-4-neon",
			Effort:      policy.EffortMedium,
			Permissions: policy.ReadOnly,
			PromptPath:  promptFile,
		}); err != nil {
			t.Fatalf("1.5.10 ReadOnly start failed: %v", err)
		}
		_, err := a.BuildCommand(provider.CommandRequest{
			Binary:            bin,
			Model:             "gemini-4-neon",
			Effort:            policy.EffortMedium,
			Permissions:       policy.ReadOnly,
			ProviderSessionID: "conv-1",
			PromptPath:        promptFile,
		})
		if err == nil || !strings.Contains(err.Error(), "1.5.20") || !strings.Contains(err.Error(), "agy update") {
			t.Fatalf("1.5.10 resume got %v, want upgrade error mentioning 1.5.20", err)
		}
	})

	// 1.5.20 allows resume, but CheckReady requires >= 1.5.28 and returns upgrade error (not auth error).
	t.Run("1_5_20_checkready_reports_upgrade_not_auth", func(t *testing.T) {
		bin := copyMockAs(t, "agy")
		t.Setenv("MOCKCLI_AGY_VERSION", "1.5.20")
		t.Setenv("MOCKCLI_AUTH_MODE", "logged_out")
		a := NewAgy()
		if _, err := a.BuildCommand(provider.CommandRequest{
			Binary:            bin,
			Model:             "gemini-4-neon",
			Effort:            policy.EffortMedium,
			Permissions:       policy.ReadOnly,
			ProviderSessionID: "conv-1",
			PromptPath:        promptFile,
		}); err != nil {
			t.Fatalf("1.5.20 resume failed: %v", err)
		}
		err := a.CheckReady(context.Background(), bin)
		if err == nil || !strings.Contains(err.Error(), "1.5.28") || !strings.Contains(err.Error(), "agy update") {
			t.Fatalf("1.5.20 CheckReady got %v, want upgrade error mentioning 1.5.28", err)
		}
	})

	// Unparseable --version fails closed cleanly.
	t.Run("unparseable_version_fails_closed", func(t *testing.T) {
		bin := copyMockAs(t, "agy")
		t.Setenv("MOCKCLI_AGY_VERSION", "dev-build-unknown")
		a := NewAgy()
		_, err := a.BuildCommand(provider.CommandRequest{
			Binary:      bin,
			Model:       "gemini-4-neon",
			Effort:      policy.EffortMedium,
			Permissions: policy.ReadOnly,
			PromptPath:  promptFile,
		})
		if !errors.Is(err, provider.ErrTierUnsupported) || !strings.Contains(err.Error(), "unparseable version") {
			t.Fatalf("unparseable version got %v, want ErrTierUnsupported", err)
		}
	})
}

func TestAgyParserAndClassify(t *testing.T) {
	a := NewAgy()
	p := a.NewParser()
	p.Feed([]byte(`{"event":"init","conversation_id":"conv-1"}`))
	p.Feed([]byte(`{"event":"step_update","step_update":{"conversation_id":"conv-1","step_index":0,"step_type":"tool","tool_name":"read_file"}}`))
	if got := p.Progress(); !strings.Contains(got, "read_file") {
		t.Fatalf("tool progress = %q", got)
	}
	p.Feed([]byte(`{"event":"step_update","step_update":{"conversation_id":"conv-1","step_index":1,"step_type":"agent_response","text_delta":"Hello "}}`))
	p.Feed([]byte(`{"event":"step_update","step_update":{"conversation_id":"conv-1","step_index":1,"step_type":"agent_response","text_delta":"world"}}`))
	if got := p.Progress(); got != "Hello world" {
		t.Fatalf("response progress = %q, want 'Hello world'", got)
	}
	p.Feed([]byte(`{"event":"result","result":{"conversation_id":"conv-1","status":"COMPLETED","response":"Final answer","usage":{"input_tokens":80,"output_tokens":20}}}`))

	res := p.Result()
	if res.ProviderSessionID != "conv-1" || res.FinalMessage != "Hello world" || res.ErrorDetail != "" {
		t.Fatalf("unexpected result: %+v", res)
	}
	// When no agent_response step was streamed, FinalMessage falls back to result.response.
	pFallback := a.NewParser()
	pFallback.Feed([]byte(`{"event":"init","conversation_id":"conv-fb"}`))
	pFallback.Feed([]byte(`{"event":"result","result":{"conversation_id":"conv-fb","status":"COMPLETED","response":"Final answer"}}`))
	if fbRes := pFallback.Result(); fbRes.FinalMessage != "Final answer" || fbRes.ProviderSessionID != "conv-fb" {
		t.Fatalf("unexpected fallback result: %+v", fbRes)
	}
	if res.Stats == nil || res.Stats.InputTokens != 80 || res.Stats.OutputTokens != 20 {
		t.Fatalf("unexpected stats: %+v", res.Stats)
	}
	if err := p.CheckResume("conv-1"); err != nil {
		t.Fatalf("CheckResume same ID failed: %v", err)
	}
	if err := p.CheckResume("conv-other"); err == nil {
		t.Fatal("CheckResume mismatched ID should fail")
	}

	// status == ERROR populates ErrorDetail without falling back to streamed deltas.
	pErr := a.NewParser()
	pErr.Feed([]byte(`{"event":"step_update","step_update":{"conversation_id":"conv-1","step_index":1,"step_type":"agent_response","text_delta":"partial"}}`))
	pErr.Feed([]byte(`{"event":"result","result":{"conversation_id":"conv-1","status":"ERROR","error":"RESOURCE_EXHAUSTED"}}`))
	errRes := pErr.Result()
	if errRes.ErrorDetail != "RESOURCE_EXHAUSTED" || errRes.FinalMessage != "" {
		t.Fatalf("unexpected error result: %+v", errRes)
	}

	// Early termination before result falls back to streamed agent_response deltas.
	pPartial := a.NewParser()
	pPartial.Feed([]byte(`{"event":"init","conversation_id":"conv-partial"}`))
	pPartial.Feed([]byte(`{"event":"step_update","step_update":{"conversation_id":"conv-partial","step_index":1,"step_type":"agent_response","text_delta":"Partial "}}`))
	pPartial.Feed([]byte(`{"event":"step_update","step_update":{"conversation_id":"conv-partial","step_index":1,"step_type":"agent_response","text_delta":"text"}}`))
	partialRes := pPartial.Result()
	if partialRes.FinalMessage != "Partial text" || partialRes.ProviderSessionID != "conv-partial" {
		t.Fatalf("unexpected partial result: %+v", partialRes)
	}

	// ClassifyFailure.
	if got := a.ClassifyFailure(1, []byte(`conversation "abc" not found`), provider.Result{}); got != errs.ReasonResumeBroken {
		t.Errorf("broken resume: got %q", got)
	}
	if got := a.ClassifyFailure(1, []byte("conversation abc created\nmodel \"x\" not found"), provider.Result{}); got != errs.ReasonCLIError {
		t.Errorf("cross-line conversation+not found should be cli_error, got %q", got)
	}
	if got := a.ClassifyFailure(1, []byte("Not signed in, run agy login"), provider.Result{}); got != errs.ReasonAuthFailed {
		t.Errorf("auth failed: got %q", got)
	}
	if got := a.ClassifyFailure(0, nil, provider.Result{ErrorDetail: "RESOURCE_EXHAUSTED"}); got != errs.ReasonRateLimited {
		t.Errorf("rate limited: got %q", got)
	}
	if got := a.ClassifyFailure(1, nil, provider.Result{ErrorDetail: "Your AI credits balance is too low to continue."}); got != errs.ReasonRateLimited {
		t.Errorf("agy credits limit: got %q", got)
	}
	if got := a.ClassifyFailure(1, []byte("other error"), provider.Result{}); got != errs.ReasonCLIError {
		t.Errorf("cli error: got %q", got)
	}
}

func TestAgyParserMultiStepAndEdgeCases(t *testing.T) {
	a := NewAgy()

	// Multi-step turn with system_message, tool, text-free DONE, and trailing-delta DONE.
	p := a.NewParser()
	lines := []string{
		`{"event":"init","conversation_id":"conv-m"}`,
		`{"event":"step_update","step_update":{"conversation_id":"conv-m","step_index":1,"step_type":"agent_response","state":"ACTIVE","text_delta":"First update"}}`,
		`{"event":"step_update","step_update":{"conversation_id":"conv-m","step_index":1,"step_type":"agent_response","state":"DONE","text_delta":"."}}`,
		`{"event":"step_update","step_update":{"conversation_id":"conv-m","step_index":2,"step_type":"system_message","state":"DONE"}}`,
		`{"event":"step_update","step_update":{"conversation_id":"conv-m","step_index":3,"step_type":"tool","tool_name":"read_file","state":"DONE"}}`,
		`{"event":"step_update","step_update":{"conversation_id":"conv-m","step_index":4,"step_type":"agent_response","state":"DONE"}}`,
		`{"event":"step_update","step_update":{"conversation_id":"conv-m","step_index":5,"step_type":"agent_response","state":"ACTIVE","text_delta":"Second update."}}`,
		`{"event":"step_update","step_update":{"conversation_id":"conv-m","step_index":6,"step_type":"system_message","state":"DONE"}}`,
		`{"event":"step_update","step_update":{"conversation_id":"conv-m","step_index":7,"step_type":"agent_response","state":"ACTIVE","text_delta":"Final report"}}`,
		`{"event":"step_update","step_update":{"conversation_id":"conv-m","step_index":7,"step_type":"agent_response","state":"DONE","text_delta":"\n"}}`,
		`{"event":"result","result":{"conversation_id":"conv-m","status":"SUCCESS","response":"First update.Second update.Final report\n"}}`,
	}
	for _, l := range lines {
		p.Feed([]byte(l))
	}
	res := p.Result()
	if res.FinalMessage != "Final report\n" {
		t.Fatalf("FinalMessage = %q, want %q", res.FinalMessage, "Final report\n")
	}
	var msgs []string
	for _, act := range p.(provider.ActivitySource).DrainActivity() {
		if act.Kind == provider.ActivityMessage {
			msgs = append(msgs, act.Target)
		}
	}
	if len(msgs) != 3 || msgs[0] != "First update." || msgs[1] != "Second update." || msgs[2] != "Final report\n" {
		t.Fatalf("messages = %+v", msgs)
	}

	// Early exit after completed message + text-free DONE step preserves completed message.
	pEarly := a.NewParser()
	pEarly.Feed([]byte(`{"event":"step_update","step_update":{"conversation_id":"c","step_index":1,"step_type":"agent_response","state":"DONE","text_delta":"Completed step"}}`))
	pEarly.Feed([]byte(`{"event":"step_update","step_update":{"conversation_id":"c","step_index":2,"step_type":"agent_response","state":"DONE"}}`))
	if got := pEarly.Result().FinalMessage; got != "Completed step" {
		t.Fatalf("early FinalMessage = %q, want %q", got, "Completed step")
	}

	// agent_response state == ERROR followed by non-error result discards errored step.
	pStepErr := a.NewParser()
	pStepErr.Feed([]byte(`{"event":"step_update","step_update":{"conversation_id":"c","step_index":1,"step_type":"agent_response","state":"DONE","text_delta":"Good step"}}`))
	pStepErr.Feed([]byte(`{"event":"step_update","step_update":{"conversation_id":"c","step_index":2,"step_type":"agent_response","state":"ACTIVE","text_delta":"Bad step"}}`))
	pStepErr.Feed([]byte(`{"event":"step_update","step_update":{"conversation_id":"c","step_index":2,"step_type":"agent_response","state":"ERROR"}}`))
	pStepErr.Feed([]byte(`{"event":"result","result":{"conversation_id":"c","status":"SUCCESS","response":"Good stepBad step"}}`))
	if got := pStepErr.Result().FinalMessage; got != "Good step" {
		t.Fatalf("step error FinalMessage = %q, want %q", got, "Good step")
	}

	// Whitespace-only agent_response does not clobber fallback to result.response.
	pBlank := a.NewParser()
	pBlank.Feed([]byte(`{"event":"step_update","step_update":{"conversation_id":"c","step_index":1,"step_type":"agent_response","state":"DONE","text_delta":"  \n "}}`))
	pBlank.Feed([]byte(`{"event":"result","result":{"conversation_id":"c","status":"SUCCESS","response":"Fallback"}}`))
	if got := pBlank.Result().FinalMessage; got != "Fallback" {
		t.Fatalf("blank step FinalMessage = %q, want %q", got, "Fallback")
	}
}
