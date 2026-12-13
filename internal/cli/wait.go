package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"strings"
	"time"

	"github.com/kshitijskumar/dom/internal/engine"
	"github.com/kshitijskumar/dom/internal/errs"
	"github.com/kshitijskumar/dom/internal/policy"
	"github.com/kshitijskumar/dom/internal/provider"
	"github.com/kshitijskumar/dom/internal/store"
)

type waitRow struct {
	SessionID       string             `json:"session_id"`
	TurnID          string             `json:"turn_id"`
	TurnNumber      int                `json:"turn_number"`
	Provider        string             `json:"provider"`
	EffectiveModel  string             `json:"effective_model"`
	EffectiveEffort policy.Effort      `json:"effective_effort"`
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
	_ = fs.Bool("all", false, "wait for all targets (default)")
	anyMode := fs.Bool("any", false, "return as soon as any target reaches a terminal status")
	timeout := fs.Duration("timeout", 0, "maximum time to wait (0 = no timeout)")
	asJSON := fs.Bool("json", false, "print JSON")

	pos, err := parseArgsRange(fs, args, 1, -1)
	if err != nil {
		return parseExit(err)
	}
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	if set["all"] && set["any"] {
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

	results, err := eng.WaitTurns(ctx, targets, *anyMode)
	if err != nil {
		switch {
		case errors.Is(err, context.DeadlineExceeded):
			return failure("wait timed out")
		case errors.Is(err, context.Canceled):
			return failure("interrupted")
		default:
			return failure("%v", err)
		}
	}

	if *asJSON {
		rows := make([]waitRow, 0, len(results))
		for _, res := range results {
			rows = append(rows, toWaitRow(res))
		}
		return printJSON(rows)
	}

	for _, res := range results {
		turnCopy := res.Turn
		if !turnCopy.Status.Terminal() {
			turnCopy.DurationMs = waitDurationMs(turnCopy)
		}
		fmt.Printf("\nsession: %s  provider: %s", turnCopy.SessionID, turnCopy.Provider)
		printTurnHeader(eng, turnCopy)
		if turnCopy.Status.Terminal() && res.Output.Content != "" {
			fmt.Print(res.Output.Content)
			if !strings.HasSuffix(res.Output.Content, "\n") {
				fmt.Println()
			}
		}
		if res.Output.Truncated {
			fmt.Printf("[output truncated: showing %d/%d bytes; read the rest with: %s]\n",
				len(res.Output.Content), res.Output.TotalBytes,
				logsPointer(turnCopy.SessionID, turnCopy.TurnNumber, res.Output.NextOffset))
		}
	}
	return exitOK
}

func parseTarget(arg string) (sessionID, turnID string, err error) {
	if sid, _, perr := store.ParseTurnID(arg); perr == nil {
		return sid, arg, nil
	}
	if store.ValidSessionID(arg) {
		return arg, "", nil
	}
	return "", "", fmt.Errorf("%q is neither a session id nor a turn id", arg)
}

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

func toWaitRow(res engine.WaitResult) waitRow {
	t := res.Turn
	row := waitRow{
		SessionID:       t.SessionID,
		TurnID:          t.TurnID,
		TurnNumber:      t.TurnNumber,
		Provider:        t.Provider,
		EffectiveModel:  t.EffectiveModel,
		EffectiveEffort: t.EffectiveEffort,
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

func logsPointer(sid string, turn int, offset int64) string {
	return fmt.Sprintf("dom logs %s --turn %d --offset %d or MCP get_session", sid, turn, offset)
}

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
