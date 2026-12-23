package adapters

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"regexp"
	"sort"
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

func (c *Codex) DefaultAliases() map[string]provider.Alias {
	return map[string]provider.Alias{
		"codex": {Provider: "codex", Model: ""},
	}
}

var codexCodenameRe = regexp.MustCompile(`^gpt-[0-9]+(?:\.[0-9]+)*-([a-z]+)$`)

type codexDebugModelsPayload struct {
	Models []struct {
		Slug                     string `json:"slug"`
		DisplayName              string `json:"display_name"`
		Visibility               string `json:"visibility"`
		Priority                 int    `json:"priority"`
		SupportedReasoningLevels []struct {
			Effort string `json:"effort"`
		} `json:"supported_reasoning_levels"`
	} `json:"models"`
}

// DiscoverModels implements provider.ModelDiscoverer by running `codex debug models`.
func (c *Codex) DiscoverModels(ctx context.Context, binary string) ([]provider.DiscoveredModel, error) {
	stdout, stderr, code, err := runProbeWithTimeout(ctx, defaultDiscoveryProbeTimeout, binary, "debug", "models")
	if err != nil || code != 0 {
		detail := strings.TrimSpace(string(stderr))
		if detail == "" && err != nil {
			detail = err.Error()
		}
		return nil, fmt.Errorf("codex debug models failed (exit %d): %s", code, detail)
	}
	return parseCodexModels(stdout)
}

func parseCodexModels(stdout []byte) ([]provider.DiscoveredModel, error) {
	var payload codexDebugModelsPayload
	if err := json.Unmarshal(stdout, &payload); err != nil {
		return nil, fmt.Errorf("decode codex debug models output: %w", err)
	}
	if payload.Models == nil {
		return nil, fmt.Errorf("codex debug models output missing models list")
	}

	out := make([]provider.DiscoveredModel, 0, len(payload.Models))
	for _, m := range payload.Models {
		if m.Slug == "" {
			continue
		}
		seenEff := map[policy.Effort]bool{}
		var efforts []policy.Effort
		for _, lvl := range m.SupportedReasoningLevels {
			e := policy.Effort(lvl.Effort)
			if e == "" || seenEff[e] {
				continue
			}
			seenEff[e] = true
			efforts = append(efforts, e)
		}
		out = append(out, provider.DiscoveredModel{
			ID:               m.Slug,
			DisplayName:      m.DisplayName,
			SupportedEfforts: efforts,
			Hidden:           m.Visibility != "list",
			Priority:         m.Priority,
		})
	}

	sort.Slice(out, func(i, j int) bool {
		if out[i].Hidden != out[j].Hidden {
			return !out[i].Hidden
		}
		if out[i].Priority != out[j].Priority {
			return out[i].Priority < out[j].Priority
		}
		return out[i].ID < out[j].ID
	})

	assigned := map[string]bool{}
	for i := range out {
		if out[i].Hidden {
			continue
		}
		m := codexCodenameRe.FindStringSubmatch(out[i].ID)
		if m == nil {
			continue
		}
		name := m[1]
		if name == "codex" || name == "latest" || assigned[name] {
			continue
		}
		assigned[name] = true
		out[i].ShortAliases = []string{name}
	}
	return out, nil
}

func (c *Codex) Resolve(model string, e policy.Effort, meta *provider.DiscoveredModel) (string, policy.Effort, error) {
	if meta != nil && len(meta.SupportedEfforts) > 0 {
		return model, clampEffort(e, meta.SupportedEfforts), nil
	}
	return model, e, nil
}

func (c *Codex) FindBinary(override string) (string, error) {
	return findBinary("codex", override)
}

type codexTierSpec struct {
	probeFlags  bool
	sandboxMode string
	ignoreRules bool
}

var codexTiers = map[policy.Tier]codexTierSpec{
	policy.ReadOnly: {
		probeFlags:  true,
		sandboxMode: "read-only",
		ignoreRules: true,
	},
	policy.WorkspaceWrite: {
		probeFlags:  true,
		sandboxMode: "workspace-write",
	},
	policy.FullAccess: {
		sandboxMode: "danger-full-access",
	},
}

func (c *Codex) checkRequiredFlags(ctx context.Context, binary string, tier policy.Tier, allTiers bool) error {
	topHelp, err := c.capCache.probeOutput(ctx, "codex --help", binary, "--help")
	if err != nil {
		return err
	}
	execHelp, err := c.capCache.probeOutput(ctx, "codex exec --help", binary, "exec", "--help")
	if err != nil {
		return err
	}
	resumeHelp, err := c.capCache.probeOutput(ctx, "codex exec resume --help", binary, "exec", "resume", "--help")
	if err != nil {
		return err
	}
	execRequired := []string{"--sandbox", "--json", "--skip-git-repo-check", "--model", "--config"}
	resumeRequired := []string{"--json", "--skip-git-repo-check", "--model", "--config"}
	if allTiers || codexTiers[tier].ignoreRules {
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
		return c.checkRequiredFlags(ctx, bin, policy.TierUnset, true)
	}, "login", "status")
	return err
}

func (c *Codex) BuildCommand(r provider.CommandRequest) (provider.Command, error) {
	spec, ok := codexTiers[r.Permissions]
	if !ok {
		return provider.Command{}, errUnsupportedTier(r.Permissions)
	}
	if spec.probeFlags {
		if err := c.checkRequiredFlags(context.Background(), r.Binary, r.Permissions, false); err != nil {
			return provider.Command{}, err
		}
	}

	effortKV := fmt.Sprintf("model_reasoning_effort=%q", string(r.Effort))
	args := []string{r.Binary, "-a", "never", "exec"}
	if r.ProviderSessionID != "" {
		args = append(args, "resume")
	}
	args = append(args, "--json", "--skip-git-repo-check")
	if spec.ignoreRules {
		args = append(args, "--ignore-rules")
	}
	if r.Model != "" {
		args = append(args, "-m", r.Model)
	}
	args = append(args, "-c", effortKV)
	if r.ProviderSessionID == "" {
		args = append(args, "--sandbox", spec.sandboxMode, "-")
	} else {
		args = append(args, "-c", fmt.Sprintf("sandbox_mode=%q", spec.sandboxMode), r.ProviderSessionID, "-")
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
	activity        []provider.Activity
}

// codexItem is the item of an item.* event.
type codexItem struct {
	Type     string          `json:"type"`
	Text     string          `json:"text"`
	Command  string          `json:"command"`
	Status   string          `json:"status"`
	ExitCode json.RawMessage `json:"exit_code"`
	Server   string          `json:"server"`
	Tool     string          `json:"tool"`
	Changes  []struct {
		Path string `json:"path"`
	} `json:"changes"`
	Content []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"content"`
}

type codexEvent struct {
	Type     string `json:"type"`
	ThreadID string `json:"thread_id"`
	Message  string `json:"message"`
	Error    *struct {
		Message string `json:"message"`
	} `json:"error"`
	Item  *codexItem `json:"item"`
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
		if ev.Type == "item.completed" {
			p.feedItem(ev.Item)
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
		if ev.Type == "item.completed" && strings.TrimSpace(text) != "" {
			p.activity = append(p.activity, provider.Activity{
				Kind:   provider.ActivityMessage,
				Target: text,
			})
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

func (p *codexParser) feedItem(it *codexItem) {
	failed := it.Status == "failed"
	switch it.Type {
	case "command_execution":
		var code int
		if json.Unmarshal(it.ExitCode, &code) == nil && code != 0 {
			failed = true
		}
		p.activity = append(p.activity, provider.Activity{
			Kind: provider.ActivityCommand, Tool: it.Type, Target: unwrapShell(it.Command), Failed: failed,
		})
	case "file_change":
		for _, c := range it.Changes {
			p.activity = append(p.activity, provider.Activity{
				Kind: provider.ActivityEdit, Tool: it.Type, Target: c.Path, Failed: failed,
			})
		}
	case "web_search":
		p.activity = append(p.activity, provider.Activity{Kind: provider.ActivityTool, Tool: "web_search", Failed: failed})
	case "mcp_tool_call":
		p.activity = append(p.activity, provider.Activity{
			Kind: provider.ActivityTool, Tool: it.Server + "/" + it.Tool, Failed: failed,
		})
	}
}

// unwrapShell strips a leading shell wrapper (bash, sh or zsh, bare or by
// path, with -c or -lc) and the quotes around its script.
func unwrapShell(cmd string) string {
	cmd = strings.TrimSpace(cmd)
	exe, rest, ok := strings.Cut(cmd, " ")
	if !ok {
		return cmd
	}
	switch filepath.Base(exe) {
	case "bash", "sh", "zsh":
	default:
		return cmd
	}
	flag, script, ok := strings.Cut(strings.TrimSpace(rest), " ")
	if !ok || (flag != "-c" && flag != "-lc") {
		return cmd
	}
	script = strings.TrimSpace(script)
	if n := len(script); n >= 2 && (script[0] == '\'' || script[0] == '"') && script[n-1] == script[0] {
		script = script[1 : n-1]
	}
	return script
}

// DrainActivity implements provider.ActivitySource.
func (p *codexParser) DrainActivity() []provider.Activity {
	out := p.activity
	p.activity = nil
	return out
}
