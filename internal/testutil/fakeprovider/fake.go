// Package fakeprovider is a deterministic provider adapter for tests. It
// drives the domtest fake CLI, whose behaviour is scripted through the
// prompt.
package fakeprovider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"

	"github.com/kshitijskumar/dom/internal/errs"
	"github.com/kshitijskumar/dom/internal/policy"
	"github.com/kshitijskumar/dom/internal/provider"
)

// Name is the registered provider name.
const Name = "fake"

// Adapter implements provider.Adapter for the fake CLI.
type Adapter struct {
	// RefuseFullAccess makes BuildCommand reject the full-access tier.
	RefuseFullAccess bool
}

// Registry returns a registry holding only the fake adapter.
func Registry(a *Adapter) provider.Registry {
	return provider.Registry{Name: a}
}

func (a *Adapter) Name() string { return Name }

func (a *Adapter) DefaultAliases() map[string]provider.Alias {
	return map[string]provider.Alias{
		"fake-fast": {Provider: Name, Model: "fake-model-fast"},
		"fake-deep": {Provider: Name, Model: "fake-model-deep", Effort: policy.EffortHigh},
	}
}

// Resolve passes the model through and clamps max to high.
func (a *Adapter) Resolve(model string, e policy.Effort, _ *provider.DiscoveredModel) (string, policy.Effort, error) {
	if e == policy.EffortMax {
		e = policy.EffortHigh
	}
	return model, e, nil
}

func (a *Adapter) FindBinary(override string) (string, error) {
	if override == "" {
		return "", errors.New("fake provider binary not configured")
	}
	return override, nil
}

func (a *Adapter) CheckReady(ctx context.Context, binary string) error { return nil }

// BuildCommand builds `<binary> fakecli start|resume ...`; the prompt (a
// Script as JSON, or plain text) is fed on stdin.
func (a *Adapter) BuildCommand(r provider.CommandRequest) (provider.Command, error) {
	if a.RefuseFullAccess && r.Permissions == policy.FullAccess {
		return provider.Command{}, fmt.Errorf("fake cannot enforce full-access: %w", provider.ErrTierUnsupported)
	}
	args := []string{r.Binary, "fakecli"}
	if r.ProviderSessionID == "" {
		args = append(args, "start")
	} else {
		args = append(args, "resume", r.ProviderSessionID)
	}
	args = append(args,
		"--model", r.Model,
		"--effort", string(r.Effort),
		"--tier", r.Permissions.String(),
		"--delegation", strconv.FormatBool(r.AllowDelegation))
	return provider.Command{Args: args, StdinFromPrompt: true}, nil
}

func (a *Adapter) NewParser() provider.OutputParser { return &parser{} }

// ClassifyFailure reports resume_broken for the fake CLI's resume failure.
func (a *Adapter) ClassifyFailure(exitCode int, stderrTail []byte, r provider.Result) errs.FailureReason {
	if bytes.Contains(stderrTail, []byte("resume_broken")) {
		return errs.ReasonResumeBroken
	}
	return errs.ReasonCLIError
}

type parser struct {
	progress    string
	res         provider.Result
	resumedFrom string
	activity    []provider.Activity
}

type line struct {
	Type  string          `json:"type"`
	ID    string          `json:"id"`
	Text  string          `json:"text"`
	Stats *provider.Stats `json:"stats"`

	Activity *provider.Activity `json:"activity"`

	ResumedFrom string `json:"resumed_from"`
}

func (p *parser) Feed(b []byte) {
	var l line
	if json.Unmarshal(b, &l) != nil {
		return
	}
	switch l.Type {
	case "session":
		p.res.ProviderSessionID = l.ID
	case "progress":
		p.progress = l.Text
	case "activity":
		if l.Activity != nil {
			p.activity = append(p.activity, *l.Activity)
		}
	case "resume":
		p.resumedFrom = l.ResumedFrom
	case "final":
		p.res.FinalMessage = l.Text
		p.res.Stats = l.Stats
	}
}

// DrainActivity implements provider.ActivitySource.
func (p *parser) DrainActivity() []provider.Activity {
	out := p.activity
	p.activity = nil
	return out
}

func (p *parser) Progress() string        { return p.progress }
func (p *parser) Result() provider.Result { return p.res }

// CheckResume accepts the same session id, or a different one only when the
// output carries a resumed_from marker naming the previous id.
func (p *parser) CheckResume(prevID string) error {
	if p.res.ProviderSessionID == "" || p.res.ProviderSessionID == prevID || p.resumedFrom == prevID {
		return nil
	}
	return fmt.Errorf("resume reported session %q instead of %q without a resumed_from marker", p.res.ProviderSessionID, prevID)
}

// Script is the fake CLI's behaviour, sent as the prompt.
type Script struct {
	Out          []string        `json:"out,omitempty"`      // raw stdout lines
	Progress     string          `json:"progress,omitempty"` // progress line text
	SleepMs      int             `json:"sleep_ms,omitempty"` // run time before the final message
	IgnoreTerm   bool            `json:"ignore_term,omitempty"`
	Exit         int             `json:"exit,omitempty"`
	Final        string          `json:"final,omitempty"`
	FinalSize    int             `json:"final_size,omitempty"` // deterministic final of this many bytes
	Stderr       string          `json:"stderr,omitempty"`
	ReportID     string          `json:"report_id,omitempty"`     // provider session id reported when resumed
	ResumeMarker bool            `json:"resume_marker,omitempty"` // on resume, end with a resumed_from line
	BreakResume  bool            `json:"break_resume,omitempty"`  // fail with resume_broken when resumed
	Record       string          `json:"record,omitempty"`        // append an invocation record here
	Heartbeat    string          `json:"heartbeat,omitempty"`     // append a line here every 20ms
	Ready        string          `json:"ready,omitempty"`         // created once the CLI is running
	Grandchild   bool            `json:"grandchild,omitempty"`    // spawn a SIGTERM-ignoring child in the group
	Linger       bool            `json:"linger,omitempty"`        // spawn a child in its own session that keeps stdout open, then exit
	LingerPid    string          `json:"linger_pid,omitempty"`    // file receiving the lingering child's pid
	Delegate     *Delegate       `json:"delegate,omitempty"`
	Stats        *provider.Stats `json:"stats,omitempty"`
}

// Delegate makes the fake CLI call the engine as a nested caller.
type Delegate struct {
	Prompt      string      `json:"prompt"` // a Script as JSON
	Cwd         string      `json:"cwd"`
	Model       string      `json:"model"`
	Permissions policy.Tier `json:"permissions,omitempty"`
	MaxChild    policy.Tier `json:"max_child,omitempty"`
	Async       bool        `json:"async,omitempty"`   // do not wait for the child
	ViaMCP      bool        `json:"via_mcp,omitempty"` // delegate by spawning `domtest mcp` over stdio
}

// JSON encodes the script.
func (s Script) JSON() string {
	b, err := json.Marshal(s)
	if err != nil {
		panic(err)
	}
	return string(b)
}

// Invocation is one record written by the fake CLI.
type Invocation struct {
	Args  []string          `json:"args"`
	Env   map[string]string `json:"env"`
	Cwd   string            `json:"cwd"`
	Start int64             `json:"start_unix_nano"`
	Pgid  int               `json:"pgid"`
}
