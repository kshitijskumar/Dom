package adapters

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/kshitijskumar/dom/internal/errs"
	"github.com/kshitijskumar/dom/internal/policy"
	"github.com/kshitijskumar/dom/internal/provider"
)

// Codex is the provider.Adapter for Codex CLI (codex).
type Codex struct {
	capCache  capabilityCache
	extraDirs []string
}

// NewCodex returns a new Codex CLI provider adapter.
func NewCodex() *Codex { return &Codex{} }

func (c *Codex) Name() string { return "codex" }

func (c *Codex) DefaultAliases() map[string]provider.Alias {
	return map[string]provider.Alias{
		"codex":         {Provider: "codex", Model: "gpt-6.2-sol"},
		"sol":           {Provider: "codex", Model: "gpt-6.2-sol"},
		"gpt-6.2-sol":   {Provider: "codex", Model: "gpt-6.2-sol"},
		"sol-6.1":       {Provider: "codex", Model: "gpt-6.1-sol"},
		"gpt-6.1-sol":   {Provider: "codex", Model: "gpt-6.1-sol"},
		"terra":         {Provider: "codex", Model: "gpt-6.1-terra"},
		"gpt-6.1-terra": {Provider: "codex", Model: "gpt-6.1-terra"},
		"luna":          {Provider: "codex", Model: "gpt-6.1-luna"},
		"gpt-6.1-luna":  {Provider: "codex", Model: "gpt-6.1-luna"},
	}
}

func (c *Codex) Resolve(model string, e policy.Effort) (string, policy.Effort, error) {
	if e == policy.EffortMax {
		e = policy.Effort("xhigh")
	}
	return model, e, nil
}

func (c *Codex) FindBinary(override string) (string, error) {
	return findBinary("codex", override, c.extraDirs)
}

func (c *Codex) checkReadOnlyCap(ctx context.Context, binary string) error {
	missing, err := c.capCache.check(ctx, binary, func(ctx context.Context, bin string) ([]string, error) {
		stdout, stderr, code, err := runProbe(ctx, bin, "--help")
		if err != nil || code != 0 {
			return nil, fmt.Errorf("codex --help failed (exit %d): %s: %w", code, strings.TrimSpace(string(stderr)), err)
		}
		topMissing := missingFlags(string(stdout)+"\n"+string(stderr), "--ask-for-approval")

		execOut, execErr, execCode, err := runProbe(ctx, bin, "exec", "--help")
		if err != nil || execCode != 0 {
			return nil, fmt.Errorf("codex exec --help failed (exit %d): %s: %w", execCode, strings.TrimSpace(string(execErr)), err)
		}
		execMissing := missingFlags(string(execOut)+"\n"+string(execErr), "--sandbox", "--json")

		return append(topMissing, execMissing...), nil
	})
	if err != nil {
		return err
	}
	if len(missing) > 0 {
		return fmt.Errorf("codex binary %q lacks required read-only enforcement flags (%s); upgrade Codex CLI or select another provider/permission tier: %w",
			binary, strings.Join(missing, ", "), provider.ErrTierUnsupported)
	}
	return nil
}

func (c *Codex) CheckReady(ctx context.Context, binary string) error {
	bin, err := c.FindBinary(binary)
	if err != nil {
		return err
	}
	if err := c.checkReadOnlyCap(ctx, bin); err != nil {
		return err
	}
	stdout, stderr, code, err := runProbe(ctx, bin, "login", "status")
	if code == -1 && err != nil {
		return fmt.Errorf("codex auth status probe failed: %w", err)
	}
	if err != nil || code != 0 {
		detail := strings.TrimSpace(string(stderr))
		if detail == "" {
			detail = strings.TrimSpace(string(stdout))
		}
		return fmt.Errorf("codex is not authenticated (exit %d: %s); run `codex login`", code, detail)
	}
	return nil
}

func (c *Codex) BuildCommand(r provider.CommandRequest) (provider.Command, error) {
	var sandboxMode string
	switch r.Permissions {
	case policy.ReadOnly:
		if err := c.checkReadOnlyCap(context.Background(), r.Binary); err != nil {
			return provider.Command{}, err
		}
		sandboxMode = "read-only"
	case policy.WorkspaceWrite:
		sandboxMode = "workspace-write"
	case policy.FullAccess:
		sandboxMode = "danger-full-access"
	default:
		return provider.Command{}, fmt.Errorf("unsupported permission tier %q: %w", r.Permissions, provider.ErrTierUnsupported)
	}

	effortKV := fmt.Sprintf("model_reasoning_effort=%q", string(r.Effort))
	var args []string
	if r.ProviderSessionID == "" {
		args = []string{
			r.Binary,
			"-a", "never",
			"exec",
			"--json",
			"--skip-git-repo-check",
			"-m", r.Model,
			"-c", effortKV,
			"--sandbox", sandboxMode,
			"-",
		}
	} else {
		args = []string{
			r.Binary,
			"-a", "never",
			"exec",
			"resume",
			"--json",
			"--skip-git-repo-check",
			"-m", r.Model,
			"-c", effortKV,
			"-c", fmt.Sprintf("sandbox_mode=%q", sandboxMode),
			r.ProviderSessionID,
			"-",
		}
	}
	return provider.Command{Args: args, StdinFromPrompt: true}, nil
}

func (c *Codex) NewParser() provider.OutputParser { return &codexParser{} }

func (c *Codex) ClassifyFailure(exitCode int, stderrTail []byte, r provider.Result) errs.FailureReason {
	combined := combineFailureText(stderrTail, r)
	for _, pat := range []string{
		"no rollout found",
		"thread/resume failed",
		"thread not found",
		"session not found",
	} {
		if strings.Contains(combined, pat) {
			return errs.ReasonResumeBroken
		}
	}
	return classifyCommon(combined)
}

type codexParser struct {
	threadID        string
	progress        string
	finalMessage    string
	turnFailedError string
	fallbackError   string
	stats           *provider.Stats
}

type codexEvent struct {
	Type     string `json:"type"`
	ThreadID string `json:"thread_id"`
	Message  string `json:"message"`
	Error    *struct {
		Message string `json:"message"`
	} `json:"error"`
	Item *struct {
		Type    string `json:"type"`
		Text    string `json:"text"`
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	} `json:"item"`
	Usage *struct {
		InputTokens  int64 `json:"input_tokens"`
		OutputTokens int64 `json:"output_tokens"`
	} `json:"usage"`
}

func (p *codexParser) Feed(line []byte) {
	if len(line) == 0 {
		return
	}
	var ev codexEvent
	if err := json.Unmarshal(line, &ev); err != nil {
		return
	}
	switch ev.Type {
	case "thread.started":
		if ev.ThreadID != "" {
			p.threadID = ev.ThreadID
		}
	case "item.updated", "item.completed":
		if ev.Item == nil {
			return
		}
		if ev.Item.Type != "agent_message" && ev.Item.Type != "message" {
			return
		}
		text := ev.Item.Text
		if text == "" && len(ev.Item.Content) > 0 {
			var parts []string
			for _, c := range ev.Item.Content {
				if c.Text != "" {
					parts = append(parts, c.Text)
				}
			}
			text = strings.Join(parts, "")
		}
		if text != "" {
			p.progress = text
			p.finalMessage = text
		}
	case "turn.completed":
		if ev.Usage != nil && (ev.Usage.InputTokens > 0 || ev.Usage.OutputTokens > 0) {
			p.stats = &provider.Stats{
				InputTokens:  ev.Usage.InputTokens,
				OutputTokens: ev.Usage.OutputTokens,
			}
		}
		p.fallbackError = ""
	case "turn.failed":
		if ev.Error != nil && ev.Error.Message != "" {
			p.turnFailedError = ev.Error.Message
		} else {
			p.turnFailedError = "codex turn failed"
		}
	case "error":
		if ev.Message != "" {
			p.fallbackError = ev.Message
		}
	}
}

func (p *codexParser) Progress() string { return p.progress }

func (p *codexParser) Result() provider.Result {
	errDetail := p.turnFailedError
	if errDetail == "" {
		errDetail = p.fallbackError
	}
	return provider.Result{
		FinalMessage:      p.finalMessage,
		ProviderSessionID: p.threadID,
		Stats:             p.stats,
		ErrorDetail:       errDetail,
	}
}

func (p *codexParser) CheckResume(prevID string) error {
	if p.threadID == "" || p.threadID == prevID {
		return nil
	}
	return fmt.Errorf("expected codex thread %q, got %q", prevID, p.threadID)
}
