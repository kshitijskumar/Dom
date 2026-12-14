package engine

import (
	"context"
	"errors"
	"time"

	"github.com/kshitijskumar/dom/internal/config"
	"github.com/kshitijskumar/dom/internal/errs"
	"github.com/kshitijskumar/dom/internal/store"
)

// OutputSlice is a byte range of a turn's clean output.
type OutputSlice = store.OutputSlice

// WaitRequest waits for a turn. An empty TurnID means the latest turn.
type WaitRequest struct {
	SessionID   string
	TurnID      string
	WaitSeconds int // 0 = config default
}

// WaitTarget identifies a turn to wait on. An empty TurnID means the session's latest turn.
type WaitTarget struct {
	SessionID string
	TurnID    string
}

// WaitResult is a turn plus progress and the first slice of its output.
type WaitResult struct {
	Turn     store.Turn
	Progress string
	Output   OutputSlice // empty while running
}

// resolveTurn finds the turn a request refers to.
func (e *Engine) resolveTurn(sid, turnID string) (store.Turn, error) {
	sess, err := e.loadSession(sid)
	if err != nil {
		return store.Turn{}, err
	}
	n := sess.TurnCount
	if turnID != "" {
		tsid, tn, err := store.ParseTurnID(turnID)
		if err != nil || tsid != sid {
			return store.Turn{}, errs.New(errs.CodeNotFound, "turn not found")
		}
		n = tn
	}
	t, err := e.st.LoadTurn(sid, n)
	if errors.Is(err, store.ErrNotFound) {
		return t, errs.New(errs.CodeNotFound, "turn not found")
	}
	return t, err
}

// WaitTurns blocks until targets satisfy the completion condition (all targets
// terminal when untilAny is false; at least one target terminal when untilAny is true),
// or until ctx is cancelled. Results are returned in the same order as targets;
// under untilAny==true, unfinished targets carry StatusRunning and latest Progress.
func (e *Engine) WaitTurns(ctx context.Context, targets []WaitTarget, untilAny bool) ([]WaitResult, error) {
	if len(targets) == 0 {
		return nil, errs.New(errs.CodeInvalidRequest, "at least one target is required")
	}
	results := make([]WaitResult, len(targets))
	turns := make([]store.Turn, len(targets))
	done := make([]bool, len(targets))
	doneCount := 0

	tick := time.NewTicker(e.opts.PollInterval)
	defer tick.Stop()
	for {
		reconciled := make(map[string]struct{}, len(targets))
		for i, target := range targets {
			if done[i] {
				continue
			}
			if _, ok := reconciled[target.SessionID]; !ok {
				e.reconcile(target.SessionID)
				reconciled[target.SessionID] = struct{}{}
			}
			t, err := e.resolveTurn(target.SessionID, target.TurnID)
			if err != nil {
				return nil, err
			}
			turns[i] = t
			if t.Status.Terminal() {
				res, err := e.waitResult(t)
				if err != nil {
					return nil, err
				}
				results[i] = res
				done[i] = true
				doneCount++
			}
		}
		if (untilAny && doneCount > 0) || doneCount == len(targets) {
			for i := range targets {
				if done[i] {
					continue
				}
				res, err := e.waitResult(turns[i])
				if err != nil {
					return nil, err
				}
				results[i] = res
			}
			return results, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-tick.C:
		}
	}
}

// WaitTurn blocks until the turn is terminal or wait_seconds elapse, in
// which case it returns the running turn with its latest progress.
func (e *Engine) WaitTurn(ctx context.Context, r WaitRequest) (WaitResult, error) {
	secs := r.WaitSeconds
	if secs <= 0 {
		secs = e.cfg.DefaultWaitSeconds
	}
	waitCtx, cancel := context.WithTimeout(ctx, config.Seconds(secs))
	defer cancel()
	res, err := e.WaitTurns(waitCtx, []WaitTarget{{SessionID: r.SessionID, TurnID: r.TurnID}}, false)
	if err == nil {
		return res[0], nil
	}
	if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
		t, rerr := e.resolveTurn(r.SessionID, r.TurnID)
		if rerr != nil {
			return WaitResult{}, rerr
		}
		return e.waitResult(t)
	}
	return WaitResult{}, err
}

func (e *Engine) waitResult(t store.Turn) (WaitResult, error) {
	res := WaitResult{Turn: t, Progress: e.st.LoadProgress(t.SessionID, t.TurnNumber)}
	if t.Status.Terminal() {
		out, err := e.st.ReadOutput(t.SessionID, t.TurnNumber, 0, e.cfg.MaxInlineOutputBytes)
		if err != nil {
			return WaitResult{}, err
		}
		res.Output = out
	}
	return res, nil
}
