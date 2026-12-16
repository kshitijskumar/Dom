// Package provider defines the adapter contract between the engine and the
// external model CLIs, and alias/model resolution.
package provider

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/kshitijskumar/dom/internal/config"
	"github.com/kshitijskumar/dom/internal/errs"
	"github.com/kshitijskumar/dom/internal/policy"
)

// ErrTierUnsupported is wrapped by BuildCommand when the CLI cannot enforce
// the requested permission tier.
var ErrTierUnsupported = errors.New("permission tier not supported by this provider")

// Adapter encapsulates one provider CLI.
type Adapter interface {
	Name() string
	DefaultAliases() map[string]Alias
	// Resolve clamps a model and effort to the nearest the provider supports.
	Resolve(model string, e policy.Effort) (effectiveModel string, effective policy.Effort, err error)
	// FindBinary locates the CLI, preferring the configured override.
	FindBinary(override string) (string, error)
	// CheckReady verifies the CLI is installed and authenticated.
	CheckReady(ctx context.Context, binary string) error
	// BuildCommand builds a start command, or a resume command when
	// r.ProviderSessionID is set. A tier the CLI cannot enforce is an error.
	BuildCommand(r CommandRequest) (Command, error)
	NewParser() OutputParser
	// ClassifyFailure returns errs.ReasonResumeBroken, errs.ReasonAuthFailed,
	// errs.ReasonRateLimited, or errs.ReasonCLIError.
	ClassifyFailure(exitCode int, stderrTail []byte, r Result) errs.FailureReason
}

// CommandRequest is the input to BuildCommand.
type CommandRequest struct {
	Binary, Model, Cwd, PromptPath, ProviderSessionID string
	Effort                                            policy.Effort
	Permissions                                       policy.Tier
	// AllowDelegation is true when the CLI may itself call dom.
	AllowDelegation bool
}

// Command is the argv for the CLI (Args[0] is the binary).
type Command struct {
	Args            []string
	StdinFromPrompt bool
}

// OutputParser turns the CLI's stdout into progress and a final result.
type OutputParser interface {
	Feed(line []byte)
	Progress() string
	Result() Result
	// CheckResume is called when a resume turn exited 0: nil if the output
	// shows prevID's conversation was continued (the same id, or a new id the
	// CLI documents for a resume); otherwise why it looks like a fresh session.
	CheckResume(prevID string) error
}

// ActivityKind classifies one top-level tool or assistant message event.
type ActivityKind string

const (
	ActivityRead     ActivityKind = "read"
	ActivitySearch   ActivityKind = "search"
	ActivityEdit     ActivityKind = "edit"
	ActivityCommand  ActivityKind = "command"
	ActivitySubagent ActivityKind = "subagent"
	ActivityTool     ActivityKind = "tool"
	ActivityMessage  ActivityKind = "message"
)

// Activity is one top-level tool or assistant message event. It is also the activity.jsonl line schema.
type Activity struct {
	Kind   ActivityKind `json:"kind"`
	Tool   string       `json:"tool"`             // provider tool name (empty for ActivityMessage)
	Target string       `json:"target,omitempty"` // path, command, subagent label, or message text; sanitized by the runner
	Failed bool         `json:"failed,omitempty"`
	End    bool         `json:"end,omitempty"` // subagent finish (Kind == subagent only)
	At     time.Time    `json:"at"`            // stamped by the runner
}

// ActivitySource is optionally implemented by an OutputParser.
type ActivitySource interface {
	// DrainActivity returns the activity parsed since the last call, then forgets it.
	DrainActivity() []Activity
}

// Result is what a parser extracted from a finished turn.
type Result struct {
	FinalMessage      string
	ProviderSessionID string
	Stats             *Stats
	// ErrorDetail holds structured error text parsed from stdout JSON events.
	// It is not written to output.txt.
	ErrorDetail string
}

// Stats is optional usage information.
type Stats struct {
	InputTokens  int64   `json:"input_tokens,omitempty"`
	OutputTokens int64   `json:"output_tokens,omitempty"`
	CostUSD      float64 `json:"cost_usd,omitempty"`
}

// Alias maps a friendly name to a provider model.
type Alias struct {
	Provider string
	Model    string
	Effort   policy.Effort
}

// Registry maps provider names to adapters.
type Registry map[string]Adapter

// Lookup returns the adapter registered under name, or an unknown_provider error.
func (r Registry) Lookup(name string) (Adapter, error) {
	a, ok := r[name]
	if !ok {
		return nil, errs.New(errs.CodeUnknownProvider, fmt.Sprintf("unknown provider %q", name))
	}
	return a, nil
}

// Names returns the registered provider names.
func (r Registry) Names() []string {
	out := make([]string, 0, len(r))
	for n := range r {
		out = append(out, n)
	}
	return out
}

// Resolve picks the adapter and alias for a request. With no provider the
// model must be an alias (config overrides adapter defaults); with a
// provider the model is passed through unchanged.
func Resolve(reg Registry, cfg config.Config, providerName, model string) (Adapter, Alias, error) {
	if model == "" {
		return nil, Alias{}, errs.New(errs.CodeInvalidRequest, "model is required")
	}
	if providerName != "" {
		a, err := reg.Lookup(providerName)
		if err != nil {
			return nil, Alias{}, err
		}
		return a, Alias{Provider: providerName, Model: model}, nil
	}
	if ac, ok := cfg.Aliases[model]; ok {
		if a, ok := reg[ac.Provider]; ok {
			return a, Alias(ac), nil
		}
		return nil, Alias{}, errs.New(errs.CodeUnknownProvider, fmt.Sprintf("alias %q names unknown provider %q", model, ac.Provider))
	}
	var (
		found   Adapter
		alias   Alias
		matches []string
	)
	for _, name := range sortedNames(reg) {
		a := reg[name]
		if al, ok := a.DefaultAliases()[model]; ok {
			if al.Provider == "" {
				al.Provider = name
			}
			found, alias = a, al
			matches = append(matches, name)
		}
	}
	switch len(matches) {
	case 1:
		return found, alias, nil
	case 0:
	default:
		return nil, Alias{}, errs.New(errs.CodeAmbiguousModel, fmt.Sprintf(
			"alias %q is defined by several providers (%s); pass provider or define it in the config", model, strings.Join(matches, ", ")))
	}
	return nil, Alias{}, errs.New(errs.CodeUnknownModel, fmt.Sprintf("unknown alias %q; pass provider with a raw model id", model))
}

func sortedNames(r Registry) []string {
	n := r.Names()
	sort.Strings(n)
	return n
}
