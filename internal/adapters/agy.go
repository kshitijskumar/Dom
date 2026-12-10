package adapters

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/kshitijskumar/dom/internal/errs"
	"github.com/kshitijskumar/dom/internal/policy"
	"github.com/kshitijskumar/dom/internal/provider"
)

const agyMaxPromptBytes = 120 << 10 // stay safely below Linux's 128 KiB MAX_ARG_STRLEN

// Agy is the provider.Adapter for Antigravity (agy).
type Agy struct {
	capCache  capabilityCache
	extraDirs []string
}

// NewAgy returns a new Antigravity provider adapter.
func NewAgy() *Agy { return &Agy{} }

func (a *Agy) Name() string { return "agy" }

func (a *Agy) DefaultAliases() map[string]provider.Alias {
	return map[string]provider.Alias{
		"neon":              {Provider: "agy", Model: "gemini-4-neon"},
		"gemini-4-neon":     {Provider: "agy", Model: "gemini-4-neon"},
		"carbon":            {Provider: "agy", Model: "gemini-4-carbon"},
		"gemini-4-carbon":   {Provider: "agy", Model: "gemini-4-carbon"},
		"hydrogen":          {Provider: "agy", Model: "gemini-4-hydrogen"},
		"gemini-4-hydrogen": {Provider: "agy", Model: "gemini-4-hydrogen"},
	}
}

func (a *Agy) Resolve(model string, e policy.Effort) (string, policy.Effort, error) {
	return model, e, nil
}

func (a *Agy) FindBinary(override string) (string, error) {
	return findBinary("agy", override, a.extraDirs)
}

func (a *Agy) checkReadOnlyCap(ctx context.Context, binary string) error {
	missing, err := a.capCache.check(ctx, binary, func(ctx context.Context, bin string) ([]string, error) {
		stdout, stderr, code, err := runProbe(ctx, bin, "--help")
		if err != nil || code != 0 {
			return nil, fmt.Errorf("agy --help failed (exit %d): %s: %w", code, strings.TrimSpace(string(stderr)), err)
		}
		helpText := string(stdout) + "\n" + string(stderr)
		return missingFlags(helpText, "--print", "--output-format", "--settings"), nil
	})
	if err != nil {
		return err
	}
	if len(missing) > 0 {
		return fmt.Errorf("agy binary %q lacks required --settings flag for runtime read-only enforcement (missing: %s); upgrade Antigravity CLI (`agy update`) or select another provider/permission tier: %w",
			binary, strings.Join(missing, ", "), provider.ErrTierUnsupported)
	}
	return nil
}

func (a *Agy) CheckReady(ctx context.Context, binary string) error {
	bin, err := a.FindBinary(binary)
	if err != nil {
		return err
	}
	if err := a.checkReadOnlyCap(ctx, bin); err != nil {
		return err
	}
	stdout, stderr, code, err := runProbe(ctx, bin, "login", "--status")
	if code == -1 && err != nil {
		return fmt.Errorf("agy auth status probe failed: %w", err)
	}
	if err != nil || code != 0 {
		detail := strings.TrimSpace(string(stderr))
		if detail == "" {
			detail = strings.TrimSpace(string(stdout))
		}
		return fmt.Errorf("agy is not authenticated (exit %d: %s); run `agy login`", code, detail)
	}
	return nil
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
	if len(promptBytes) > agyMaxPromptBytes {
		return provider.Command{}, fmt.Errorf("agy prompt size %d bytes exceeds maximum argv limit of %d bytes", len(promptBytes), agyMaxPromptBytes)
	}

	args := []string{
		r.Binary,
		"--output-format", "stream-json",
		"--model", r.Model,
		"--effort", string(r.Effort),
	}
	if r.ProviderSessionID != "" {
		args = append(args, "--conversation", r.ProviderSessionID)
	}

	var perms agyPermissions
	switch r.Permissions {
	case policy.ReadOnly:
		if err := a.checkReadOnlyCap(context.Background(), r.Binary); err != nil {
			return provider.Command{}, err
		}
		perms.Allow = []string{"read_file(*)"}
		perms.Deny = []string{"write_file(*)", "command(*)", "execute_url(*)", "download_url(*)"}
		if r.AllowDelegation {
			perms.Allow = append(perms.Allow, "mcp(dom)")
		} else {
			perms.Deny = append(perms.Deny, "mcp(dom)")
		}
		settingsJSON, err := json.Marshal(agySettings{Permissions: perms})
		if err != nil {
			return provider.Command{}, err
		}
		args = append(args, "--settings", string(settingsJSON))
	case policy.WorkspaceWrite:
		perms.Allow = []string{"read_file(*)", "command(*)"}
		if r.AllowDelegation {
			perms.Allow = append(perms.Allow, "mcp(dom)")
		} else {
			perms.Deny = []string{"mcp(dom)"}
		}
		settingsJSON, err := json.Marshal(agySettings{Permissions: perms})
		if err != nil {
			return provider.Command{}, err
		}
		args = append(args, "--mode", "accept-edits", "--sandbox", "--settings", string(settingsJSON))
	case policy.FullAccess:
		if r.AllowDelegation {
			perms.Allow = []string{"mcp(dom)"}
		} else {
			perms.Deny = []string{"mcp(dom)"}
		}
		settingsJSON, err := json.Marshal(agySettings{Permissions: perms})
		if err != nil {
			return provider.Command{}, err
		}
		args = append(args, "--dangerously-skip-permissions", "--settings", string(settingsJSON))
	default:
		return provider.Command{}, fmt.Errorf("unsupported permission tier %q: %w", r.Permissions, provider.ErrTierUnsupported)
	}

	args = append(args, "--print="+string(promptBytes))
	return provider.Command{Args: args, StdinFromPrompt: false}, nil
}

func (a *Agy) NewParser() provider.OutputParser { return &agyParser{} }

func (a *Agy) ClassifyFailure(exitCode int, stderrTail []byte, r provider.Result) errs.FailureReason {
	combined := combineFailureText(stderrTail, r)
	if (strings.Contains(combined, "conversation") && strings.Contains(combined, "not found")) ||
		strings.Contains(combined, "invalid conversation") ||
		strings.Contains(combined, "conversation expired") {
		return errs.ReasonResumeBroken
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
	if p.conversationID == "" || p.conversationID == prevID {
		return nil
	}
	return fmt.Errorf("expected agy conversation %q, got %q", prevID, p.conversationID)
}
