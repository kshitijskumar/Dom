package cli

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/kshitijskumar/dom/internal/engine"
	"github.com/kshitijskumar/dom/internal/errs"
	"github.com/kshitijskumar/dom/internal/policy"
	"github.com/kshitijskumar/dom/internal/provider"
	"github.com/kshitijskumar/dom/internal/store"
)

// waitRow is the JSON output row for dom wait.
type waitRow struct {
	SessionID       string             `json:"session_id"`
	TurnID          string             `json:"turn_id"`
	TurnNumber      int                `json:"turn_number"`
	Provider        string             `json:"provider"`
	EffectiveModel  string             `json:"effective_model"`
	EffectiveEffort policy.Effort      `json:"effective_effort"`
	Label           string             `json:"label,omitempty"`
	Identity        string             `json:"identity,omitempty"`
	Status          store.TurnStatus   `json:"status"`
	DurationMs      int64              `json:"duration_ms"`
	FailureReason   errs.FailureReason `json:"failure_reason,omitempty"`
	FailureDetail   string             `json:"failure_detail,omitempty"`
	Progress        string             `json:"progress,omitempty"`
	Content         string             `json:"content,omitempty"`
	NextOffset      int64              `json:"next_offset,omitempty"`
	TotalBytes      int64              `json:"total_bytes,omitempty"`
	Truncated       bool               `json:"truncated,omitempty"`
	TruncationHint  string             `json:"truncation_hint,omitempty"`
}

func runWait(args []string, reg provider.Registry) int {
	fs := newFlagSet("wait")
	allMode := fs.Bool("all", false, "wait for all targets (default)")
	anyMode := fs.Bool("any", false, "return as soon as any target reaches a terminal status")
	timeout := fs.Duration("timeout", 0, "maximum time to wait (0 = no timeout)")
	asJSON := fs.Bool("json", false, "print JSON")

	pos, err := parseArgsRange(fs, args, 1, -1)
	if err != nil {
		return parseExit(err)
	}
	if *allMode && *anyMode {
		return usageErr("--all and --any cannot be combined")
	}
	if *timeout < 0 {
		return usageErr("--timeout must not be negative")
	}

	targets, err := parseWaitTargets(pos)
	if err != nil {
		return usageErr("%v", err)
	}

	eng, err := openEngine(reg)
	if err != nil {
		return failure("%v", err)
	}

	ctx, stop := signalContext()
	defer stop()
	if *timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, *timeout)
		defer cancel()
	}

	if *asJSON {
		results, err := eng.WaitTurns(ctx, targets, *anyMode)
		if err != nil {
			return waitFailure(err)
		}
		rows := make([]waitRow, 0, len(results))
		for _, res := range results {
			rows = append(rows, toWaitRow(eng, res))
		}
		return printJSON(rows)
	}
	return waitText(ctx, eng, targets, *anyMode)
}

// waitFailure maps a WaitTurns error to its exit code.
func waitFailure(err error) int {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return failure("wait timed out")
	case errors.Is(err, context.Canceled):
		return failure("interrupted")
	default:
		return failure("%v", err)
	}
}

// waitTick is how often the live feed polls the store.
const waitTick = time.Second

// watched is one wait target with its live feed.
type watched struct {
	turn     store.Turn
	name     string // label, or provider when unlabelled
	identity string
	feed     *activityFeed
	off      int64
	live     bool
}

// waitText waits in text mode, printing a live activity feed per target.
func waitText(ctx context.Context, eng *engine.Engine, targets []engine.WaitTarget, untilAny bool) int {
	ws := make([]*watched, len(targets))
	for i, target := range targets {
		t, err := eng.ResolveTarget(target)
		if err != nil {
			return failure("%v", err)
		}
		label, identity := eng.Identity(t)
		name := label
		if name == "" {
			name = t.Provider
		}
		ws[i] = &watched{turn: t, name: name, identity: identity, live: !t.Status.Terminal()}
	}
	resolved := resolvedTargets(ws)
	prefixes := waitPrefixes(ws)
	now := time.Now()
	for i, w := range ws {
		w.feed = newActivityFeed(w.turn, w.identity, prefixes[i])
		fmt.Println(w.feed.header())
	}
	for _, w := range ws {
		acts, off, _ := eng.ReadActivity(w.turn, 0)
		w.off = off
		kids, _ := eng.ChildTurns(w.turn)
		printLines(w.feed.baseline(now, acts, kids))
	}

	type outcome struct {
		results []engine.WaitResult
		err     error
	}
	done := make(chan outcome, 1)
	go func() {
		res, err := eng.WaitTurns(ctx, resolved, untilAny)
		done <- outcome{res, err}
	}()

	// drain reads new activity for one live target and prints its lines.
	drain := func(w *watched) {
		t, err := eng.Reload(w.turn)
		if err != nil {
			return
		}
		w.turn = t
		acts, off, _ := eng.ReadActivity(t, w.off)
		w.off = off
		kids, _ := eng.ChildTurns(t)
		printLines(w.feed.step(time.Now(), acts, kids, t.Status.Terminal()))
		if t.Status.Terminal() {
			w.live = false // that was its final drain
		}
	}

	ticker := time.NewTicker(waitTick)
	defer ticker.Stop()
	var out outcome
loop:
	for {
		select {
		case out = <-done:
			break loop
		case <-ticker.C:
			for _, w := range ws {
				if w.live {
					drain(w)
				}
			}
		}
	}
	if out.err != nil {
		return waitFailure(out.err)
	}
	for _, w := range ws {
		if w.live {
			drain(w)
		}
	}
	for i, res := range out.results {
		w := ws[i]
		if !res.Turn.Status.Terminal() {
			fmt.Println(w.feed.stillRunning(time.Now()))
			continue
		}
		fmt.Println(w.feed.footer(res.Turn))
		if res.Output.Content != "" {
			fmt.Print(res.Output.Content)
			if !strings.HasSuffix(res.Output.Content, "\n") {
				fmt.Println()
			}
		}
		if res.Output.Truncated {
			fmt.Printf("[output truncated: showing %d/%d bytes; read the rest with: %s]\n",
				len(res.Output.Content), res.Output.TotalBytes,
				logsPointer(res.Turn.SessionID, res.Turn.TurnNumber, res.Output.NextOffset))
		}
	}
	return exitOK
}

// resolvedTargets pins each target to the turn the feed watches, so the feed,
// footer and response always describe the same turn.
func resolvedTargets(ws []*watched) []engine.WaitTarget {
	out := make([]engine.WaitTarget, len(ws))
	for i, w := range ws {
		out[i] = engine.WaitTarget{SessionID: w.turn.SessionID, TurnID: w.turn.TurnID}
	}
	return out
}

func printLines(lines []string) {
	for _, l := range lines {
		fmt.Println(l)
	}
}

// waitPrefixes returns the line prefix per target: none for one target,
// otherwise "[name] ", with a short turn id added when names collide.
func waitPrefixes(ws []*watched) []string {
	out := make([]string, len(ws))
	if len(ws) == 1 {
		return out
	}
	count := map[string]int{}
	for _, w := range ws {
		count[w.name]++
	}
	for i, w := range ws {
		name := w.name
		if count[name] > 1 {
			sid := w.turn.SessionID
			if len(sid) > 6 {
				sid = sid[:6]
			}
			name = fmt.Sprintf("%s %s-%d", name, sid, w.turn.TurnNumber)
		}
		out[i] = "[" + name + "] "
	}
	return out
}

// parseWaitTargets validates and deduplicates session/turn target arguments.
func parseWaitTargets(pos []string) ([]engine.WaitTarget, error) {
	seen := make(map[engine.WaitTarget]struct{}, len(pos))
	targets := make([]engine.WaitTarget, 0, len(pos))
	for _, arg := range pos {
		sid, tid, err := parseTarget(arg)
		if err != nil {
			return nil, err
		}
		target := engine.WaitTarget{SessionID: sid, TurnID: tid}
		if _, ok := seen[target]; ok {
			continue
		}
		seen[target] = struct{}{}
		targets = append(targets, target)
	}
	return targets, nil
}

// toWaitRow converts an engine WaitResult into its JSON row representation.
func toWaitRow(eng *engine.Engine, res engine.WaitResult) waitRow {
	t := res.Turn
	label, identity := eng.Identity(t)
	row := waitRow{
		SessionID:       t.SessionID,
		TurnID:          t.TurnID,
		TurnNumber:      t.TurnNumber,
		Provider:        t.Provider,
		EffectiveModel:  t.EffectiveModel,
		EffectiveEffort: t.EffectiveEffort,
		Label:           label,
		Identity:        identity,
		Status:          t.Status,
		DurationMs:      waitDurationMs(t),
		FailureReason:   t.FailureReason,
		FailureDetail:   t.FailureDetail,
	}
	if !t.Status.Terminal() {
		row.Progress = res.Progress
		return row
	}
	row.Content = res.Output.Content
	row.NextOffset = res.Output.NextOffset
	row.TotalBytes = res.Output.TotalBytes
	row.Truncated = res.Output.Truncated
	if res.Output.Truncated {
		row.TruncationHint = logsPointer(t.SessionID, t.TurnNumber, res.Output.NextOffset)
	}
	return row
}

// logsPointer formats the follow-up command hint for truncated wait output.
func logsPointer(sid string, turn int, offset int64) string {
	return fmt.Sprintf("dom logs %s --turn %d --offset %d or MCP get_session", sid, turn, offset)
}

// waitDurationMs returns the recorded turn duration or elapsed time while running.
func waitDurationMs(t store.Turn) int64 {
	if t.Status.Terminal() {
		return t.DurationMs
	}
	if t.StartedAt.IsZero() {
		return 0
	}
	d := time.Since(t.StartedAt).Milliseconds()
	if d < 0 {
		return 0
	}
	return d
}
