package adapters

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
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

func (a *Agy) DefaultAliases() map[string]provider.Alias { return nil }

var (
	agyShortAliasVersionedRe = regexp.MustCompile(`^gemini-[0-9]+(?:\.[0-9]+)*-([a-z]+)$`)
	agyShortAliasSimpleRe    = regexp.MustCompile(`^gemini-([a-z]+)$`)
	agyDisplayEffortSuffixRe = regexp.MustCompile(`\s+\((Low|Medium|High|XHigh)\)$`)
)

func agyModelEffortSuffix(model string) (policy.Effort, bool) {
	for _, eff := range []policy.Effort{effortXHigh, policy.EffortHigh, policy.EffortMedium, policy.EffortLow} {
		if strings.HasSuffix(model, "-"+string(eff)) {
			return eff, true
		}
	}
	return "", false
}

// DiscoverModels implements provider.ModelDiscoverer by running `agy models`.
func (a *Agy) DiscoverModels(ctx context.Context, binary string) ([]provider.DiscoveredModel, error) {
	stdout, stderr, code, err := runProbeWithTimeout(ctx, defaultDiscoveryProbeTimeout, binary, "models")
	if err != nil || code != 0 {
		detail := strings.TrimSpace(string(stderr))
		if detail == "" && err != nil {
			detail = err.Error()
		}
		return nil, fmt.Errorf("agy models failed (exit %d): %s", code, detail)
	}
	models := parseAgyModels(stdout)
	if len(models) == 0 {
		return nil, fmt.Errorf("agy models returned no recognizable model entries")
	}
	return models, nil
}

func parseAgyModels(stdout []byte) []provider.DiscoveredModel {
	type group struct {
		id          string
		displayName string
		efforts     map[policy.Effort]bool
	}
	groups := map[string]*group{}
	var order []string

	for _, line := range strings.Split(string(stdout), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		id, display, ok := strings.Cut(line, "\t")
		if !ok {
			continue
		}
		id = strings.TrimSpace(id)
		display = strings.TrimSpace(display)
		if id == "" || strings.ContainsAny(id, " \t") {
			continue
		}
		baseID := id
		var eff policy.Effort
		if sufEff, hasSuffix := agyModelEffortSuffix(id); hasSuffix {
			baseID = strings.TrimSuffix(id, "-"+string(sufEff))
			eff = sufEff
			display = strings.TrimSpace(agyDisplayEffortSuffixRe.ReplaceAllString(display, ""))
		}
		g, exists := groups[baseID]
		if !exists {
			g = &group{
				id:          baseID,
				displayName: display,
				efforts:     map[policy.Effort]bool{},
			}
			groups[baseID] = g
			order = append(order, baseID)
		} else if g.displayName == "" && display != "" {
			g.displayName = display
		}
		if eff != "" {
			g.efforts[eff] = true
		}
	}

	out := make([]provider.DiscoveredModel, 0, len(order))
	aliasCounts := map[string]int{}
	derived := make([]string, len(order))

	for i, baseID := range order {
		g := groups[baseID]
		var efforts []policy.Effort
		for _, e := range []policy.Effort{policy.EffortLow, policy.EffortMedium, policy.EffortHigh, effortXHigh} {
			if g.efforts[e] {
				efforts = append(efforts, e)
			}
		}
		out = append(out, provider.DiscoveredModel{
			ID:               g.id,
			DisplayName:      g.displayName,
			SupportedEfforts: efforts,
		})
		if alias := deriveAgyShortAlias(g.id); alias != "" {
			derived[i] = alias
			aliasCounts[alias]++
		}
	}
	for i, alias := range derived {
		if alias != "" && aliasCounts[alias] == 1 {
			out[i].ShortAliases = []string{alias}
		}
	}
	return out
}

func deriveAgyShortAlias(id string) string {
	if !strings.HasPrefix(id, "gemini-") || strings.HasPrefix(id, "gemini-pro-orchestrator") {
		return ""
	}
	if m := agyShortAliasVersionedRe.FindStringSubmatch(id); m != nil {
		return m[1]
	}
	if m := agyShortAliasSimpleRe.FindStringSubmatch(id); m != nil {
		return m[1]
	}
	return ""
}

func (a *Agy) Resolve(model string, e policy.Effort, meta *provider.DiscoveredModel) (string, policy.Effort, error) {
	if suffixEff, ok := agyModelEffortSuffix(model); ok {
		return model, suffixEff, nil
	}
	if meta != nil {
		if len(meta.SupportedEfforts) == 0 {
			return model, "", nil
		}
		return model, clampEffort(e, meta.SupportedEfforts), nil
	}
	if e == policy.EffortMax {
		e = effortXHigh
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
	required := append([]string(nil), agyBaseRequiredFlags...)
	if allTiers {
		for _, t := range []policy.Tier{policy.ReadOnly, policy.WorkspaceWrite} {
			required = append(required, agyTiers[t].extraRequiredFlags...)
		}
	} else {
		required = append(required, agyTiers[tier].extraRequiredFlags...)
	}
	return a.capCache.checkHelpFlags(ctx, "agy", binary, "upgrade Antigravity CLI (`agy update`)", required)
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
	var reason string
	switch {
	case !ok:
		reason = fmt.Sprintf("agy binary %q returned unparseable version %q (requires >= %s for %s)",
			binary, strings.TrimSpace(out), min, purpose)
	case !ver.atLeast(min):
		reason = fmt.Sprintf("agy binary %q version %s is too old for %s (requires >= %s)",
			binary, ver, purpose, min)
	default:
		return nil
	}
	if wrapTierErr {
		return fmt.Errorf("%s; upgrade Antigravity CLI (`agy update`) or select another provider/permission tier: %w",
			reason, provider.ErrTierUnsupported)
	}
	return fmt.Errorf("%s; upgrade Antigravity CLI (`agy update`)", reason)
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
	if _, suffixed := agyModelEffortSuffix(r.Model); !suffixed && r.Effort != "" {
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
	responsePending   bool
	lastResponse      string
	finalMessage      string
	errorDetail       string
	stats             *provider.Stats
	sawResult         bool
	subagentSteps     map[int]bool
	activity          []provider.Activity
}

func (p *agyParser) flushResponse() {
	if !p.responsePending {
		return
	}
	p.responsePending = false
	text := p.responseBuf.String()
	if strings.TrimSpace(text) == "" {
		return
	}
	p.lastResponse = text
	p.activity = append(p.activity, provider.Activity{
		Kind:   provider.ActivityMessage,
		Target: text,
	})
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
		State          string `json:"state"`
		// ToolInfo and SubagentInfo are decoded on demand so an unexpected
		// shape cannot break the rest of the event.
		ToolInfo     json.RawMessage `json:"tool_info"`
		SubagentInfo json.RawMessage `json:"subagent_info"`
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
		if su.StepType != "agent_response" {
			p.flushResponse()
		}
		switch su.StepType {
		case "agent_response":
			if p.hasResponseStep && su.StepIndex != p.responseStepIndex {
				p.flushResponse()
			}
			if su.TextDelta != "" {
				if !p.hasResponseStep || su.StepIndex != p.responseStepIndex {
					p.responseBuf.Reset()
					p.responseStepIndex = su.StepIndex
					p.hasResponseStep = true
				}
				p.responseBuf.WriteString(su.TextDelta)
				p.responsePending = true
				p.progress = p.responseBuf.String()
			}
			switch su.State {
			case "DONE", "COMPLETED":
				p.flushResponse()
			case "ERROR":
				p.responsePending = false
			}
		case "subagent":
			p.feedSubagent(su.StepIndex, su.ToolName, su.State, su.SubagentInfo)
		case "tool":
			p.feedTool(su.ToolName, su.State, su.ToolInfo)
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
			p.responsePending = false
			detail := res.Error
			if detail == "" {
				detail = "agy reported an error"
			}
			p.errorDetail = detail
			p.finalMessage = ""
		} else {
			p.flushResponse()
			p.finalMessage = p.lastResponse
			if p.finalMessage == "" {
				p.finalMessage = res.Response
			}
		}
	}
}

func (p *agyParser) Progress() string { return p.progress }

func (p *agyParser) Result() provider.Result {
	final := p.finalMessage
	if !p.sawResult && final == "" {
		if p.responsePending && strings.TrimSpace(p.responseBuf.String()) != "" {
			final = p.responseBuf.String()
		} else {
			final = p.lastResponse
		}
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

var agyExitCode = regexp.MustCompile(`Command exited with code (\d+)`)

var agyToolKinds = map[string]provider.ActivityKind{
	"read_file":                  provider.ActivityRead,
	"view_file":                  provider.ActivityRead,
	"write_file":                 provider.ActivityEdit,
	"edit_file":                  provider.ActivityEdit,
	"replace_file_content":       provider.ActivityEdit,
	"multi_replace_file_content": provider.ActivityEdit,
	"grep_search":                provider.ActivitySearch,
	"find_by_name":               provider.ActivitySearch,
	"list_dir":                   provider.ActivitySearch,
	"codebase_search":            provider.ActivitySearch,
	"run_command":                provider.ActivityCommand,
}

// agyTargetParams are tried in order for tools without a Path parameter.
var agyTargetParams = []string{"Path", "TargetFile", "AbsolutePath", "SearchPath", "DirectoryPath"}

func (p *agyParser) feedTool(name, state string, raw json.RawMessage) {
	if state != "DONE" && state != "ERROR" {
		return
	}
	var info struct {
		Parameters map[string]json.RawMessage `json:"parameters"`
		Output     json.RawMessage            `json:"output"`
	}
	_ = json.Unmarshal(raw, &info)
	str := func(key string) string {
		var v string
		_ = json.Unmarshal(info.Parameters[key], &v)
		return v
	}
	kind, ok := agyToolKinds[name]
	if !ok {
		kind = provider.ActivityTool
	}
	a := provider.Activity{Kind: kind, Tool: name, Failed: state == "ERROR"}
	switch kind {
	case provider.ActivityCommand:
		a.Target = str("CommandLine")
		if !a.Failed {
			var out string
			_ = json.Unmarshal(info.Output, &out)
			if m := agyExitCode.FindStringSubmatch(out); m != nil && m[1] != "0" {
				a.Failed = true
			}
		}
	case provider.ActivityTool:
	default:
		for _, k := range agyTargetParams {
			if a.Target = str(k); a.Target != "" {
				break
			}
		}
	}
	p.activity = append(p.activity, a)
}

func (p *agyParser) feedSubagent(step int, tool, state string, raw json.RawMessage) {
	if tool != "invoke_subagent" || state != "ACTIVE" || p.subagentSteps[step] {
		return
	}
	var info struct {
		Subagents []struct {
			Role string `json:"role"`
		} `json:"subagents"`
	}
	if json.Unmarshal(raw, &info) != nil || len(info.Subagents) == 0 {
		return
	}
	if p.subagentSteps == nil {
		p.subagentSteps = map[int]bool{}
	}
	p.subagentSteps[step] = true
	for _, sa := range info.Subagents {
		p.activity = append(p.activity, provider.Activity{Kind: provider.ActivitySubagent, Tool: tool, Target: sa.Role})
	}
}

// DrainActivity implements provider.ActivitySource.
func (p *agyParser) DrainActivity() []provider.Activity {
	out := p.activity
	p.activity = nil
	return out
}
