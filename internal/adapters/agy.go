package adapters

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/kshitijskumar/dom/internal/errs"
	"github.com/kshitijskumar/dom/internal/platform"
	"github.com/kshitijskumar/dom/internal/policy"
	"github.com/kshitijskumar/dom/internal/provider"
)

// Agy is the provider.Adapter for Antigravity (agy).
type Agy struct {
	capCache capabilityCache
}

// NewAgy returns a new Antigravity provider adapter.
func NewAgy() *Agy { return &Agy{} }

func (a *Agy) Name() string { return "agy" }

const (
	agyModelNeon     = "gemini-4-neon"
	agyModelCarbon   = "gemini-4-carbon"
	agyModelHydrogen = "gemini-4-hydrogen"
)

func (a *Agy) DefaultAliases() map[string]provider.Alias {
	return map[string]provider.Alias{
		"neon":           {Provider: "agy", Model: agyModelNeon},
		agyModelNeon:     {Provider: "agy", Model: agyModelNeon},
		"carbon":         {Provider: "agy", Model: agyModelCarbon},
		agyModelCarbon:   {Provider: "agy", Model: agyModelCarbon},
		"hydrogen":       {Provider: "agy", Model: agyModelHydrogen},
		agyModelHydrogen: {Provider: "agy", Model: agyModelHydrogen},
	}
}

func agyModelEffortSuffix(model string) (policy.Effort, bool) {
	for _, eff := range []policy.Effort{effortXHigh, policy.EffortHigh, policy.EffortMedium, policy.EffortLow} {
		if strings.HasSuffix(model, "-"+string(eff)) {
			return eff, true
		}
	}
	return "", false
}

func (a *Agy) Resolve(model string, e policy.Effort) (string, policy.Effort, error) {
	if suffixEff, ok := agyModelEffortSuffix(model); ok {
		return model, suffixEff, nil
	}
	if e == policy.EffortMax {
		switch model {
		case agyModelCarbon, "claude-opus-5-5", "claude-sonnet-5-5":
			e = policy.EffortHigh
		default:
			e = effortXHigh
		}
	}
	return model, e, nil
}

func (a *Agy) FindBinary(override string) (string, error) {
	return findBinary("agy", override)
}

type agyTierSpec struct {
	probeFlags          bool
	extraRequiredFlags  []string
	args                []string
	baseAllow           []string
	baseDeny            []string
	denyAllMCPOnNoDeleg bool
}

var agyBaseRequiredFlags = []string{
	"--print", "--output-format", "--model", "--effort", "--conversation", "--disable-slash-commands", "--settings",
}

var agyTiers = map[policy.Tier]agyTierSpec{
	policy.ReadOnly: {
		probeFlags:          true,
		baseAllow:           []string{"read_file(*)", "read_url(*)"},
		baseDeny:            []string{"write_file(*)", "command(*)", "execute_url(*)", "download_url(*)"},
		denyAllMCPOnNoDeleg: true,
	},
	policy.WorkspaceWrite: {
		probeFlags:         true,
		extraRequiredFlags: []string{"--mode", "--sandbox"},
		args:               []string{"--mode", "accept-edits", "--sandbox"},
		baseAllow:          []string{"read_file(*)", "read_url(*)", "command(*)"},
	},
	policy.FullAccess: {
		args: []string{"--dangerously-skip-permissions"},
	},
}

func (a *Agy) checkRequiredFlags(ctx context.Context, binary string, tier policy.Tier, allTiers bool) error {
	helpText, err := a.capCache.probeOutput(ctx, "agy --help", binary, "--help")
	if err != nil {
		return err
	}
	required := append([]string(nil), agyBaseRequiredFlags...)
	if allTiers {
		for _, t := range []policy.Tier{policy.ReadOnly, policy.WorkspaceWrite} {
			required = append(required, agyTiers[t].extraRequiredFlags...)
		}
	} else {
		required = append(required, agyTiers[tier].extraRequiredFlags...)
	}
	if missing := missingFlags(helpText, required...); len(missing) > 0 {
		return errUnsupportedFlags("agy", binary, missing, "upgrade Antigravity CLI (`agy update`)")
	}
	return nil
}

var (
	agyMinReadOnlyVersion = semver{1, 5, 8}
	agyMinResumeVersion   = semver{1, 5, 20}
	agyMinReadyVersion    = semver{1, 5, 28}
)

func (a *Agy) checkMinVersion(ctx context.Context, binary string, min semver, purpose string, wrapTierErr bool) error {
	out, err := a.capCache.probeOutput(ctx, "agy --version", binary, "--version")
	if err != nil {
		return err
	}
	ver, ok := parseVersion(out)
	if !ok {
		if wrapTierErr {
			return fmt.Errorf("agy binary %q returned unparseable version %q (requires >= %s for %s); upgrade Antigravity CLI (`agy update`) or select another provider/permission tier: %w",
				binary, strings.TrimSpace(out), min, purpose, provider.ErrTierUnsupported)
		}
		return fmt.Errorf("agy binary %q returned unparseable version %q (requires >= %s for %s); upgrade Antigravity CLI (`agy update`)",
			binary, strings.TrimSpace(out), min, purpose)
	}
	if !ver.atLeast(min) {
		if wrapTierErr {
			return fmt.Errorf("agy binary %q version %s is too old for %s (requires >= %s); upgrade Antigravity CLI (`agy update`) or select another provider/permission tier: %w",
				binary, ver, purpose, min, provider.ErrTierUnsupported)
		}
		return fmt.Errorf("agy binary %q version %s is too old for %s (requires >= %s); upgrade Antigravity CLI (`agy update`)",
			binary, ver, purpose, min)
	}
	return nil
}

func (a *Agy) CheckReady(ctx context.Context, binary string) error {
	_, err := checkReadyAuth(ctx, "agy", binary, "agy login", a.FindBinary, func(ctx context.Context, bin string) error {
		if err := a.checkRequiredFlags(ctx, bin, policy.TierUnset, true); err != nil {
			return err
		}
		return a.checkMinVersion(ctx, bin, agyMinReadyVersion, "readiness check", false)
	}, "login", "--status")
	return err
}

type agySettings struct {
	Permissions agyPermissions `json:"permissions"`
}

type agyPermissions struct {
	Allow []string `json:"allow,omitempty"`
	Deny  []string `json:"deny,omitempty"`
}

func (a *Agy) BuildCommand(r provider.CommandRequest) (provider.Command, error) {
	promptBytes, err := os.ReadFile(r.PromptPath)
	if err != nil {
		return provider.Command{}, fmt.Errorf("read prompt file: %w", err)
	}
	if len(promptBytes) == 0 {
		return provider.Command{}, fmt.Errorf("prompt is empty")
	}
	if bytes.IndexByte(promptBytes, 0) >= 0 {
		return provider.Command{}, fmt.Errorf("agy prompt must not contain NUL bytes")
	}
	if maxArg := platform.MaxArgBytes(); len(promptBytes) > maxArg {
		return provider.Command{}, fmt.Errorf("agy prompt size %d bytes exceeds maximum argv limit of %d bytes", len(promptBytes), maxArg)
	}

	args := []string{
		r.Binary,
		"--output-format", "stream-json",
		"--disable-slash-commands",
		"--model", r.Model,
	}
	if _, suffixed := agyModelEffortSuffix(r.Model); !suffixed {
		args = append(args, "--effort", string(r.Effort))
	}
	if r.ProviderSessionID != "" {
		args = append(args, "--conversation", r.ProviderSessionID)
	}

	spec, ok := agyTiers[r.Permissions]
	if !ok {
		return provider.Command{}, errUnsupportedTier(r.Permissions)
	}
	if spec.probeFlags {
		if err := a.checkRequiredFlags(context.Background(), r.Binary, r.Permissions, false); err != nil {
			return provider.Command{}, err
		}
	}
	if r.Permissions == policy.ReadOnly {
		if err := a.checkMinVersion(context.Background(), r.Binary, agyMinReadOnlyVersion, "read-only enforcement", true); err != nil {
			return provider.Command{}, err
		}
	}
	if r.ProviderSessionID != "" {
		if err := a.checkMinVersion(context.Background(), r.Binary, agyMinResumeVersion, "session resume", false); err != nil {
			return provider.Command{}, err
		}
	}

	args = append(args, spec.args...)
	perms := agyPermissions{
		Allow: append([]string(nil), spec.baseAllow...),
		Deny:  append([]string(nil), spec.baseDeny...),
	}
	if r.AllowDelegation {
		perms.Allow = append(perms.Allow, "mcp(dom/*)")
	} else if spec.denyAllMCPOnNoDeleg {
		perms.Deny = append(perms.Deny, "mcp(*)")
	} else {
		perms.Deny = append(perms.Deny, "mcp(dom/*)")
	}
	settingsJSON, err := json.Marshal(agySettings{Permissions: perms})
	if err != nil {
		return provider.Command{}, err
	}
	args = append(args, "--settings", string(settingsJSON))

	args = append(args, "--print="+string(promptBytes))
	return provider.Command{Args: args, StdinFromPrompt: false}, nil
}

func (a *Agy) NewParser() provider.OutputParser { return &agyParser{} }

func (a *Agy) ClassifyFailure(exitCode int, stderrTail []byte, r provider.Result) errs.FailureReason {
	combined := combineFailureText(stderrTail, r)
	for _, line := range strings.Split(combined, "\n") {
		if (strings.Contains(line, "conversation") && strings.Contains(line, "not found")) ||
			strings.Contains(line, "invalid conversation") ||
			strings.Contains(line, "conversation expired") {
			return errs.ReasonResumeBroken
		}
	}
	return classifyCommon(combined)
}

type agyParser struct {
	conversationID    string
	progress          string
	responseBuf       strings.Builder
	responseStepIndex int
	hasResponseStep   bool
	finalMessage      string
	errorDetail       string
	stats             *provider.Stats
	sawResult         bool
}

type agyEvent struct {
	Event          string `json:"event"`
	ConversationID string `json:"conversation_id"`
	StepUpdate     *struct {
		ConversationID string `json:"conversation_id"`
		StepIndex      int    `json:"step_index"`
		StepType       string `json:"step_type"`
		TextDelta      string `json:"text_delta"`
		ToolName       string `json:"tool_name"`
	} `json:"step_update"`
	Result *struct {
		ConversationID string `json:"conversation_id"`
		Status         string `json:"status"`
		Response       string `json:"response"`
		Error          string `json:"error"`
		Usage          *struct {
			InputTokens  int64 `json:"input_tokens"`
			OutputTokens int64 `json:"output_tokens"`
		} `json:"usage"`
	} `json:"result"`
}

func (p *agyParser) Feed(line []byte) {
	if len(line) == 0 {
		return
	}
	var ev agyEvent
	if err := json.Unmarshal(line, &ev); err != nil {
		return
	}
	switch ev.Event {
	case "init":
		if ev.ConversationID != "" {
			p.conversationID = ev.ConversationID
		}
	case "step_update":
		if ev.StepUpdate == nil {
			return
		}
		su := ev.StepUpdate
		if su.ConversationID != "" {
			p.conversationID = su.ConversationID
		}
		switch su.StepType {
		case "agent_response":
			if su.TextDelta != "" {
				if !p.hasResponseStep || su.StepIndex != p.responseStepIndex {
					p.responseBuf.Reset()
					p.responseStepIndex = su.StepIndex
					p.hasResponseStep = true
				}
				p.responseBuf.WriteString(su.TextDelta)
				p.progress = p.responseBuf.String()
			}
		case "tool":
			if su.ToolName != "" && (!p.hasResponseStep || su.StepIndex != p.responseStepIndex) {
				p.progress = "Running tool: " + su.ToolName
			}
		}
	case "result":
		if ev.Result == nil {
			return
		}
		p.sawResult = true
		res := ev.Result
		if res.ConversationID != "" {
			p.conversationID = res.ConversationID
		}
		if res.Usage != nil && (res.Usage.InputTokens > 0 || res.Usage.OutputTokens > 0) {
			p.stats = &provider.Stats{
				InputTokens:  res.Usage.InputTokens,
				OutputTokens: res.Usage.OutputTokens,
			}
		}
		if res.Status == "ERROR" {
			detail := res.Error
			if detail == "" {
				detail = "agy reported an error"
			}
			p.errorDetail = detail
			p.finalMessage = ""
		} else {
			p.finalMessage = res.Response
		}
	}
}

func (p *agyParser) Progress() string { return p.progress }

func (p *agyParser) Result() provider.Result {
	final := p.finalMessage
	if !p.sawResult && final == "" {
		final = p.responseBuf.String()
	}
	return provider.Result{
		FinalMessage:      final,
		ProviderSessionID: p.conversationID,
		Stats:             p.stats,
		ErrorDetail:       p.errorDetail,
	}
}

func (p *agyParser) CheckResume(prevID string) error {
	return checkSameID("agy conversation", prevID, p.conversationID)
}
