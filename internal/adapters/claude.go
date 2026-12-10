package adapters

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/kshitijskumar/dom/internal/errs"
	"github.com/kshitijskumar/dom/internal/policy"
	"github.com/kshitijskumar/dom/internal/provider"
)

// Claude is the provider.Adapter for Claude Code (claude).
type Claude struct {
	capCache  capabilityCache
	extraDirs []string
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
	return model, e, nil
}

func (c *Claude) FindBinary(override string) (string, error) {
	return findBinary("claude", override, c.extraDirs)
}

func (c *Claude) checkReadOnlyCap(ctx context.Context, binary string) error {
	missing, err := c.capCache.check(ctx, binary, func(ctx context.Context, bin string) ([]string, error) {
		stdout, stderr, code, err := runProbe(ctx, bin, "--help")
		if err != nil || code != 0 {
			return nil, fmt.Errorf("claude --help failed (exit %d): %s: %w", code, strings.TrimSpace(string(stderr)), err)
		}
		helpText := string(stdout) + "\n" + string(stderr)
		return missingFlags(helpText, "--print", "--output-format", "--permission-mode", "--permission-prompts", "--tools"), nil
	})
	if err != nil {
		return err
	}
	if len(missing) > 0 {
		return fmt.Errorf("claude binary %q lacks required read-only flags (%s); upgrade Claude Code (`claude update`) or select another provider/permission tier: %w",
			binary, strings.Join(missing, ", "), provider.ErrTierUnsupported)
	}
	return nil
}

func (c *Claude) CheckReady(ctx context.Context, binary string) error {
	bin, err := c.FindBinary(binary)
	if err != nil {
		return err
	}
	if err := c.checkReadOnlyCap(ctx, bin); err != nil {
		return err
	}
	stdout, stderr, code, err := runProbe(ctx, bin, "auth", "status")
	if code == -1 && err != nil {
		return fmt.Errorf("claude auth status probe failed: %w", err)
	}
	if err != nil || code != 0 {
		detail := strings.TrimSpace(string(stderr))
		if detail == "" {
			detail = strings.TrimSpace(string(stdout))
		}
		return fmt.Errorf("claude is not authenticated (exit %d: %s); run `claude auth login`", code, detail)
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
	args := []string{
		r.Binary,
		"-p",
		"--output-format", "stream-json",
		"--verbose",
		"--model", r.Model,
		"--effort", string(r.Effort),
	}
	if r.ProviderSessionID != "" {
		args = append(args, "--resume", r.ProviderSessionID)
	}
	switch r.Permissions {
	case policy.ReadOnly:
		if err := c.checkReadOnlyCap(context.Background(), r.Binary); err != nil {
			return provider.Command{}, err
		}
		args = append(args, "--permission-mode", "plan", "--permission-prompts", "none", "--tools", "Read,Glob,Grep")
		if r.AllowDelegation {
			args = append(args, "--allowedTools", "mcp__dom__*")
		} else {
			args = append(args, "--disallowedTools", "mcp__dom__*")
		}
	case policy.WorkspaceWrite:
		args = append(args, "--permission-mode", "acceptEdits", "--permission-prompts", "none")
		if r.AllowDelegation {
			args = append(args, "--allowedTools", "Read,Glob,Grep,Edit,Write,Bash,mcp__dom__*")
		} else {
			args = append(args, "--allowedTools", "Read,Glob,Grep,Edit,Write,Bash", "--disallowedTools", "mcp__dom__*")
		}
	case policy.FullAccess:
		args = append(args, "--dangerously-skip-permissions")
		if !r.AllowDelegation {
			args = append(args, "--disallowedTools", "mcp__dom__*")
		}
	default:
		return provider.Command{}, fmt.Errorf("unsupported permission tier %q: %w", r.Permissions, provider.ErrTierUnsupported)
	}
	return provider.Command{Args: args, StdinFromPrompt: true}, nil
}

func (c *Claude) NewParser() provider.OutputParser { return &claudeParser{} }

func (c *Claude) ClassifyFailure(exitCode int, stderrTail []byte, r provider.Result) errs.FailureReason {
	combined := combineFailureText(stderrTail, r)
	for _, pat := range []string{
		"no conversation found with session id",
		"session not found",
		"invalid session id",
	} {
		if strings.Contains(combined, pat) {
			return errs.ReasonResumeBroken
		}
	}
	return classifyCommon(combined)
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
	if p.sessionID == "" || p.sessionID == prevID {
		return nil
	}
	return fmt.Errorf("expected claude session %q, got %q", prevID, p.sessionID)
}
