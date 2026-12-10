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

// WaitTurn blocks until the turn is terminal or wait_seconds elapse, in
// which case it returns the running turn with its latest progress.
func (e *Engine) WaitTurn(ctx context.Context, r WaitRequest) (WaitResult, error) {
	secs := r.WaitSeconds
	if secs <= 0 {
		secs = e.cfg.DefaultWaitSeconds
	}
	deadline := time.NewTimer(config.Seconds(secs))
	defer deadline.Stop()
	tick := time.NewTicker(e.opts.PollInterval)
	defer tick.Stop()
	for {
		e.reconcile(r.SessionID)
		t, err := e.resolveTurn(r.SessionID, r.TurnID)
		if err != nil {
			return WaitResult{}, err
		}
		if t.Status.Terminal() {
			return e.waitResult(t)
		}
		select {
		case <-ctx.Done():
			return WaitResult{}, ctx.Err()
		case <-deadline.C:
			return e.waitResult(t)
		case <-tick.C:
		}
	}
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
