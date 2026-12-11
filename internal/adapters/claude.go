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
	}
}

func (c *Claude) Resolve(model string, e policy.Effort) (string, policy.Effort, error) {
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
	helpText, err := c.capCache.helpText(ctx, "claude --help", binary, "--help")
	if err != nil {
		return err
	}
	required := append([]string(nil), claudeBaseRequiredFlags...)
	if allTiers {
		for _, t := range []policy.Tier{policy.ReadOnly, policy.WorkspaceWrite} {
			required = append(required, claudeTiers[t].extraRequiredFlags...)
		}
	} else {
		required = append(required, claudeTiers[tier].extraRequiredFlags...)
	}
	if missing := missingFlags(helpText, required...); len(missing) > 0 {
		return errUnsupportedFlags("claude", binary, missing, "upgrade Claude Code (`claude update`)")
	}
	return nil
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
		return provider.Command{}, fmt.Errorf("unsupported permission tier %q: %w", r.Permissions, provider.ErrTierUnsupported)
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
	Message struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	} `json:"message"`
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
		var parts []string
		for _, block := range ev.Message.Content {
			if block.Type == "text" && block.Text != "" {
				parts = append(parts, block.Text)
			}
		}
		if len(parts) > 0 {
			text := strings.Join(parts, "")
			p.progress = text
			p.fallbackText = text
		}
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
