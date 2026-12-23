package adapters

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/kshitijskumar/dom/internal/errs"
	"github.com/kshitijskumar/dom/internal/policy"
	"github.com/kshitijskumar/dom/internal/provider"
)

// Claude is the provider.Adapter for Claude Code (claude).
type Claude struct {
	capCache capabilityCache
}

// NewClaude returns a new Claude Code provider adapter.
func NewClaude() *Claude { return &Claude{} }

func (c *Claude) Name() string { return "claude" }

func (c *Claude) DefaultAliases() map[string]provider.Alias {
	return map[string]provider.Alias{
		"opus":   {Provider: "claude", Model: "opus"},
		"sonnet": {Provider: "claude", Model: "sonnet"},
		"haiku":  {Provider: "claude", Model: "haiku"},
		"fable":  {Provider: "claude", Model: "fable"},
	}
}

func (c *Claude) Resolve(model string, e policy.Effort, _ *provider.DiscoveredModel) (string, policy.Effort, error) {
	if model == "haiku" ||
		strings.HasPrefix(model, "claude-haiku-4-5") ||
		strings.HasPrefix(model, "claude-sonnet-4-5") ||
		strings.HasPrefix(model, "claude-opus-4-0") ||
		strings.HasPrefix(model, "claude-opus-4-1") ||
		strings.HasPrefix(model, "claude-3-") {
		return model, "", nil
	}
	if e == policy.EffortMax && strings.HasPrefix(model, "claude-opus-4-5") {
		return model, policy.EffortHigh, nil
	}
	return model, e, nil
}

func claudeExtraDirs() []string {
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return []string{filepath.Join(home, ".claude", "local")}
	}
	return nil
}

func (c *Claude) FindBinary(override string) (string, error) {
	return findBinary("claude", override, claudeExtraDirs()...)
}

const claudeDomMCPPattern = "mcp__dom__*"

type claudeTierSpec struct {
	extraRequiredFlags []string
	args               []string
	allowedTools       []string
	strictMCPOnNoDeleg bool
}

var claudeBaseRequiredFlags = []string{
	"--print", "--output-format", "--verbose", "--model", "--effort", "--resume",
	"--disable-slash-commands", "--permission-mode", "--permission-prompts",
	"--allowedTools", "--disallowedTools",
}

var claudeTiers = map[policy.Tier]claudeTierSpec{
	policy.ReadOnly: {
		extraRequiredFlags: []string{"--tools", "--strict-mcp-config"},
		args:               []string{"--permission-mode", "plan", "--permission-prompts", "none", "--tools", "Read,Glob,Grep,WebSearch,WebFetch"},
		allowedTools:       []string{"WebSearch", "WebFetch"},
		strictMCPOnNoDeleg: true,
	},
	policy.WorkspaceWrite: {
		extraRequiredFlags: []string{"--settings"},
		args: []string{
			"--permission-mode", "acceptEdits", "--permission-prompts", "none",
			"--settings", `{"sandbox":{"enabled":true,"autoAllowBashIfSandboxed":true,"allowUnsandboxedCommands":false}}`,
		},
		allowedTools: []string{"Read", "Glob", "Grep", "WebSearch", "WebFetch", "Bash"},
	},
	policy.FullAccess: {
		args: []string{"--dangerously-skip-permissions"},
	},
}

func (c *Claude) checkRequiredFlags(ctx context.Context, binary string, tier policy.Tier, allTiers bool) error {
	required := append([]string(nil), claudeBaseRequiredFlags...)
	if allTiers {
		for _, t := range []policy.Tier{policy.ReadOnly, policy.WorkspaceWrite} {
			required = append(required, claudeTiers[t].extraRequiredFlags...)
		}
	} else {
		required = append(required, claudeTiers[tier].extraRequiredFlags...)
	}
	return c.capCache.checkHelpFlags(ctx, "claude", binary, "upgrade Claude Code (`claude update`)", required)
}

func (c *Claude) CheckReady(ctx context.Context, binary string) error {
	stdout, err := checkReadyAuth(ctx, "claude", binary, "claude auth login", c.FindBinary, func(ctx context.Context, bin string) error {
		return c.checkRequiredFlags(ctx, bin, policy.TierUnset, true)
	}, "auth", "status")
	if err != nil {
		return err
	}
	var status struct {
		LoggedIn bool `json:"loggedIn"`
	}
	if decErr := json.NewDecoder(bytes.NewReader(stdout)).Decode(&status); decErr != nil {
		return fmt.Errorf("claude auth status returned invalid JSON (%v); run `claude auth login`", decErr)
	}
	if !status.LoggedIn {
		return fmt.Errorf("claude is not logged in; run `claude auth login`")
	}
	return nil
}

func (c *Claude) BuildCommand(r provider.CommandRequest) (provider.Command, error) {
	spec, ok := claudeTiers[r.Permissions]
	if !ok {
		return provider.Command{}, errUnsupportedTier(r.Permissions)
	}
	if len(spec.extraRequiredFlags) > 0 {
		if err := c.checkRequiredFlags(context.Background(), r.Binary, r.Permissions, false); err != nil {
			return provider.Command{}, err
		}
	}

	args := []string{
		r.Binary,
		"-p",
		"--output-format", "stream-json",
		"--verbose",
		"--disable-slash-commands",
		"--model", r.Model,
	}
	if r.Effort != "" {
		args = append(args, "--effort", string(r.Effort))
	}
	if r.ProviderSessionID != "" {
		args = append(args, "--resume", r.ProviderSessionID)
	}
	args = append(args, spec.args...)
	if spec.strictMCPOnNoDeleg && !r.AllowDelegation {
		args = append(args, "--strict-mcp-config")
	}
	allowed := append([]string(nil), spec.allowedTools...)
	if r.AllowDelegation && r.Permissions != policy.FullAccess {
		allowed = append(allowed, claudeDomMCPPattern)
	}
	if len(allowed) > 0 {
		args = append(args, "--allowedTools", strings.Join(allowed, ","))
	}
	if !r.AllowDelegation {
		args = append(args, "--disallowedTools", claudeDomMCPPattern)
	}
	return provider.Command{Args: args, StdinFromPrompt: true}, nil
}

func (c *Claude) NewParser() provider.OutputParser { return &claudeParser{} }

func (c *Claude) ClassifyFailure(exitCode int, stderrTail []byte, r provider.Result) errs.FailureReason {
	return classifyWithResumePatterns(stderrTail, r,
		"no conversation found with session id",
		"session not found",
		"invalid session id",
	)
}

type claudeParser struct {
	sessionID    string
	progress     string
	fallbackText string
	finalMessage string
	errorDetail  string
	stats        *provider.Stats
	sawResult    bool
	pending      map[string]claudePending
	activity     []provider.Activity
}

// claudePending is a top-level tool_use waiting for its tool_result.
type claudePending struct {
	kind   provider.ActivityKind
	tool   string
	target string
}

type claudeEvent struct {
	Type         string   `json:"type"`
	Subtype      string   `json:"subtype"`
	SessionID    string   `json:"session_id"`
	Result       string   `json:"result"`
	IsError      bool     `json:"is_error"`
	Errors       []string `json:"errors"`
	TotalCostUSD float64  `json:"total_cost_usd"`
	Usage        struct {
		InputTokens              int64 `json:"input_tokens"`
		CacheCreationInputTokens int64 `json:"cache_creation_input_tokens"`
		CacheReadInputTokens     int64 `json:"cache_read_input_tokens"`
		OutputTokens             int64 `json:"output_tokens"`
	} `json:"usage"`
	ParentToolUseID *string `json:"parent_tool_use_id"`
	Message         struct {
		Content json.RawMessage `json:"content"`
	} `json:"message"`
}

// claudeBlock is one content block of an assistant or user message.
type claudeBlock struct {
	Type      string                     `json:"type"`
	Text      string                     `json:"text"`
	ID        string                     `json:"id"`
	Name      string                     `json:"name"`
	ToolUseID string                     `json:"tool_use_id"`
	IsError   bool                       `json:"is_error"`
	Input     map[string]json.RawMessage `json:"input"`
}

// inStr returns a string input field, "" when absent or not a string.
func (b claudeBlock) inStr(key string) string {
	var v string
	_ = json.Unmarshal(b.Input[key], &v)
	return v
}

// inBool returns a boolean input field, false when absent or not a boolean.
func (b claudeBlock) inBool(key string) bool {
	var v bool
	_ = json.Unmarshal(b.Input[key], &v)
	return v
}

// blocks decodes message content; a plain string (or anything else) yields none.
func (e *claudeEvent) blocks() []claudeBlock {
	var bs []claudeBlock
	if json.Unmarshal(e.Message.Content, &bs) != nil {
		return nil
	}
	return bs
}

func (p *claudeParser) feedTools(ev *claudeEvent, blocks []claudeBlock) {
	if ev.ParentToolUseID != nil {
		return
	}
	for _, b := range blocks {
		switch {
		case ev.Type == "assistant" && b.Type == "tool_use":
			p.toolUse(b)
		case ev.Type == "user" && b.Type == "tool_result":
			if pe, ok := p.pending[b.ToolUseID]; ok {
				delete(p.pending, b.ToolUseID)
				p.activity = append(p.activity, provider.Activity{
					Kind: pe.kind, Tool: pe.tool, Target: pe.target,
					Failed: b.IsError, End: pe.kind == provider.ActivitySubagent,
				})
			}
		}
	}
}

func (p *claudeParser) toolUse(b claudeBlock) {
	pe := claudePending{kind: provider.ActivityTool, tool: b.Name}
	switch b.Name {
	case "Read":
		pe.kind, pe.target = provider.ActivityRead, b.inStr("file_path")
	case "Grep", "Glob":
		pe.kind, pe.target = provider.ActivitySearch, b.inStr("path")
	case "Edit", "Write", "MultiEdit":
		pe.kind, pe.target = provider.ActivityEdit, b.inStr("file_path")
	case "NotebookEdit":
		pe.kind, pe.target = provider.ActivityEdit, b.inStr("notebook_path")
	case "Bash":
		// A background command's result is the launch, not the exit.
		if !b.inBool("run_in_background") {
			pe.kind, pe.target = provider.ActivityCommand, b.inStr("command")
		}
	case "Agent", "Task":
		pe.kind, pe.target = provider.ActivitySubagent, b.inStr("description")
		p.activity = append(p.activity, provider.Activity{Kind: pe.kind, Tool: b.Name, Target: pe.target})
		// A background subagent's result is the launch, so it has no end.
		if b.inBool("run_in_background") {
			return
		}
	}
	if b.ID == "" {
		return
	}
	if p.pending == nil {
		p.pending = map[string]claudePending{}
	}
	p.pending[b.ID] = pe
}

// DrainActivity implements provider.ActivitySource.
func (p *claudeParser) DrainActivity() []provider.Activity {
	out := p.activity
	p.activity = nil
	return out
}

func (p *claudeParser) Feed(line []byte) {
	if len(line) == 0 {
		return
	}
	var ev claudeEvent
	if err := json.Unmarshal(line, &ev); err != nil {
		return
	}
	switch ev.Type {
	case "system":
		if ev.Subtype == "init" && ev.SessionID != "" {
			p.sessionID = ev.SessionID
		}
	case "assistant":
		if ev.SessionID != "" {
			p.sessionID = ev.SessionID
		}
		blocks := ev.blocks()
		var parts []string
		for _, block := range blocks {
			if block.Type == "text" && block.Text != "" {
				parts = append(parts, block.Text)
			}
		}
		if len(parts) > 0 {
			text := strings.Join(parts, "")
			p.progress = text
			p.fallbackText = text
			if ev.ParentToolUseID == nil && strings.TrimSpace(text) != "" {
				p.activity = append(p.activity, provider.Activity{
					Kind:   provider.ActivityMessage,
					Target: text,
				})
			}
		}
		p.feedTools(&ev, blocks)
	case "user":
		p.feedTools(&ev, ev.blocks())
	case "result":
		p.sawResult = true
		if ev.SessionID != "" {
			p.sessionID = ev.SessionID
		}
		inTok := ev.Usage.InputTokens + ev.Usage.CacheCreationInputTokens + ev.Usage.CacheReadInputTokens
		outTok := ev.Usage.OutputTokens
		if inTok > 0 || outTok > 0 || ev.TotalCostUSD > 0 {
			p.stats = &provider.Stats{
				InputTokens:  inTok,
				OutputTokens: outTok,
				CostUSD:      ev.TotalCostUSD,
			}
		}
		if ev.IsError {
			detail := strings.Join(ev.Errors, "; ")
			if detail == "" {
				detail = ev.Result
			}
			if detail == "" {
				detail = "claude reported an error"
			}
			p.errorDetail = detail
			p.finalMessage = ""
		} else {
			p.finalMessage = ev.Result
		}
	}
}

func (p *claudeParser) Progress() string { return p.progress }

func (p *claudeParser) Result() provider.Result {
	final := p.finalMessage
	if !p.sawResult && final == "" {
		final = p.fallbackText
	}
	return provider.Result{
		FinalMessage:      final,
		ProviderSessionID: p.sessionID,
		Stats:             p.stats,
		ErrorDetail:       p.errorDetail,
	}
}

func (p *claudeParser) CheckResume(prevID string) error {
	return checkSameID("claude session", prevID, p.sessionID)
}
