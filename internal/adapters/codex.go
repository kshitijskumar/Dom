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
	capCache capabilityCache
}

// NewCodex returns a new Codex CLI provider adapter.
func NewCodex() *Codex { return &Codex{} }

func (c *Codex) Name() string { return "codex" }

const (
	codexModelSol61         = "gpt-6.1-sol"
	codexModelSol6          = "gpt-6-sol"
	codexModelLuna6         = "gpt-6-luna"
	codexModelTerra56       = "gpt-5.6-terra"
	codexModelAstra6        = "gpt-6-astra"
	codexModelSol56         = "gpt-5.6-sol"
	codexModelLuna56        = "gpt-5.6-luna"
	codexModelDaybreakBlue  = "gpt-daybreak-blue-latest"
	codexModelDaybreakRed   = "gpt-daybreak-red-latest"
	codexModelAutoReview    = "codex-auto-review"
)

func (c *Codex) DefaultAliases() map[string]provider.Alias {
	return map[string]provider.Alias{
		"codex":           {Provider: "codex", Model: codexModelSol61},
		"sol":             {Provider: "codex", Model: codexModelSol61},
		codexModelSol61:   {Provider: "codex", Model: codexModelSol61},
		"sol-6":           {Provider: "codex", Model: codexModelSol6},
		codexModelSol6:    {Provider: "codex", Model: codexModelSol6},
		"luna":            {Provider: "codex", Model: codexModelLuna6},
		codexModelLuna6:   {Provider: "codex", Model: codexModelLuna6},
		"terra":           {Provider: "codex", Model: codexModelTerra56},
		codexModelTerra56: {Provider: "codex", Model: codexModelTerra56},
		"astra":           {Provider: "codex", Model: codexModelAstra6},
		codexModelAstra6:  {Provider: "codex", Model: codexModelAstra6},
	}
}

func (c *Codex) Resolve(model string, e policy.Effort) (string, policy.Effort, error) {
	if e == policy.EffortMax {
		switch model {
		case codexModelSol61, codexModelSol6, codexModelLuna6,
			codexModelSol56, codexModelTerra56, codexModelLuna56,
			codexModelAstra6, codexModelDaybreakBlue, codexModelDaybreakRed,
			codexModelAutoReview:
			// Verified catalog models supporting max.
		default:
			e = effortXHigh
		}
	}
	return model, e, nil
}

func (c *Codex) FindBinary(override string) (string, error) {
	return findBinary("codex", override)
}

func (c *Codex) checkRequiredFlags(ctx context.Context, binary string, tier policy.Tier) error {
	topHelp, err := c.capCache.helpText(ctx, "codex --help", binary, "--help")
	if err != nil {
		return err
	}
	execHelp, err := c.capCache.helpText(ctx, "codex exec --help", binary, "exec", "--help")
	if err != nil {
		return err
	}
	resumeHelp, err := c.capCache.helpText(ctx, "codex exec resume --help", binary, "exec", "resume", "--help")
	if err != nil {
		return err
	}
	execRequired := []string{"--sandbox", "--json", "--skip-git-repo-check", "--model", "--config"}
	resumeRequired := []string{"--json", "--skip-git-repo-check", "--model", "--config"}
	if tier == policy.ReadOnly || tier == probeAllTiers {
		execRequired = append(execRequired, "--ignore-rules")
		resumeRequired = append(resumeRequired, "--ignore-rules")
	}
	missing := missingFlags(topHelp, "--ask-for-approval")
	missing = append(missing, missingFlags(execHelp, execRequired...)...)
	missing = append(missing, missingFlags(resumeHelp, resumeRequired...)...)
	if len(missing) > 0 {
		return errUnsupportedFlags("codex", binary, missing, "upgrade Codex CLI (`codex update`)")
	}
	return nil
}

func (c *Codex) CheckReady(ctx context.Context, binary string) error {
	_, err := checkReadyAuth(ctx, "codex", binary, "codex login", c.FindBinary, func(ctx context.Context, bin string) error {
		return c.checkRequiredFlags(ctx, bin, probeAllTiers)
	}, "login", "status")
	return err
}

func (c *Codex) BuildCommand(r provider.CommandRequest) (provider.Command, error) {
	if r.Permissions == policy.ReadOnly || r.Permissions == policy.WorkspaceWrite {
		if err := c.checkRequiredFlags(context.Background(), r.Binary, r.Permissions); err != nil {
			return provider.Command{}, err
		}
	}
	var sandboxMode string
	switch r.Permissions {
	case policy.ReadOnly:
		sandboxMode = "read-only"
	case policy.WorkspaceWrite:
		sandboxMode = "workspace-write"
	case policy.FullAccess:
		sandboxMode = "danger-full-access"
	default:
		return provider.Command{}, fmt.Errorf("unsupported permission tier %q: %w", r.Permissions, provider.ErrTierUnsupported)
	}

	effortKV := fmt.Sprintf("model_reasoning_effort=%q", string(r.Effort))
	args := []string{r.Binary, "-a", "never", "exec"}
	if r.ProviderSessionID != "" {
		args = append(args, "resume")
	}
	args = append(args, "--json", "--skip-git-repo-check")
	if r.Permissions == policy.ReadOnly {
		args = append(args, "--ignore-rules")
	}
	args = append(args, "-m", r.Model, "-c", effortKV, "-c", "mcp_servers.dom.enabled=false")
	if r.ProviderSessionID == "" {
		args = append(args, "--sandbox", sandboxMode, "-")
	} else {
		args = append(args, "-c", fmt.Sprintf("sandbox_mode=%q", sandboxMode), r.ProviderSessionID, "-")
	}
	return provider.Command{Args: args, StdinFromPrompt: true}, nil
}

func (c *Codex) NewParser() provider.OutputParser { return &codexParser{} }

func (c *Codex) ClassifyFailure(exitCode int, stderrTail []byte, r provider.Result) errs.FailureReason {
	return classifyWithResumePatterns(stderrTail, r,
		"no rollout found",
		"thread/resume failed",
		"thread not found",
		"session not found",
	)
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
		p.finalMessage = ""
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
	return checkSameID("codex thread", prevID, p.threadID)
}
