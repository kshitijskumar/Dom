package engine

import (
	"context"
	"sync"
	"time"

	"github.com/kshitijskumar/dom/internal/platform"
	"github.com/kshitijskumar/dom/internal/store"
)

// cancelSettleExtra is how long a cancelled runner gets beyond the CLI grace
// period to write its final state.
const (
	cancelSettleExtra = 5 * time.Second
	cancelPollEvery   = 20 * time.Millisecond
)

// CancelRequest cancels a turn; the zero value cascades to descendants.
type CancelRequest struct {
	SessionID string
	TurnID    string // empty = latest turn
	NoCascade bool
}

// CancelResult lists the final state of every turn touched.
type CancelResult struct {
	Turns []store.Turn
}

// CancelTurn cancels a running turn and, by default, every active turn in the
// descendant sessions of its session. The cascade starts only from the
// session's latest turn, running or finished (a timed-out parent's children
// may still run). Cancelling an older finished turn changes nothing.
func (e *Engine) CancelTurn(ctx context.Context, r CancelRequest) (CancelResult, error) {
	// No reconcile first: a crashed runner's turn must settle as cancelled
	// (the marker), not failed.
	target, err := e.resolveTurn(r.SessionID, r.TurnID)
	if err != nil {
		return CancelResult{}, err
	}
	var res CancelResult
	if target.Status == store.StatusRunning {
		res.Turns = append(res.Turns, e.cancelOne(ctx, target))
	} else {
		res.Turns = append(res.Turns, target)
	}
	// An expired context is reported before any cascading work starts.
	if err := ctx.Err(); err != nil {
		return res, err
	}
	if r.NoCascade {
		return res, nil
	}
	if sess, err := e.loadSession(r.SessionID); err != nil || target.TurnNumber != sess.TurnCount {
		return res, err
	}
	seen := map[string]bool{r.SessionID: true}
	frontier := []string{r.SessionID}
	for len(frontier) > 0 {
		parents := map[string]bool{}
		for _, id := range frontier {
			parents[id] = true
		}
		children, err := e.childrenOf(parents)
		if err != nil {
			return res, err
		}
		frontier = frontier[:0]
		var running []store.Turn
		for _, c := range children {
			if seen[c.ID] {
				continue
			}
			seen[c.ID] = true
			frontier = append(frontier, c.ID)
			if t, err := e.latestTurn(c.ID); err == nil && t.Status == store.StatusRunning {
				running = append(running, t)
			}
		}
		// One level at a time, parents first; siblings stop together so
		// their grace periods overlap instead of adding up.
		res.Turns = append(res.Turns, e.cancelAll(ctx, running)...)
		if err := ctx.Err(); err != nil {
			return res, err
		}
	}
	return res, nil
}

// cancelAll cancels turns concurrently and returns their final states.
func (e *Engine) cancelAll(ctx context.Context, turns []store.Turn) []store.Turn {
	out := make([]store.Turn, len(turns))
	var wg sync.WaitGroup
	for i, t := range turns {
		wg.Add(1)
		go func() {
			defer wg.Done()
			out[i] = e.cancelOne(ctx, t)
		}()
	}
	wg.Wait()
	return out
}

func (e *Engine) childrenOf(parents map[string]bool) ([]store.Session, error) {
	ids, err := e.st.ListSessionIDs()
	if err != nil {
		return nil, err
	}
	var out []store.Session
	for _, id := range ids {
		s, err := e.st.LoadSession(id)
		if err == nil && parents[s.ParentSessionID] {
			out = append(out, s)
		}
	}
	return out, nil
}

// cancelOne cancels a running turn and returns its final state.
func (e *Engine) cancelOne(ctx context.Context, t store.Turn) store.Turn {
	sid := t.SessionID
	_ = e.st.SetCancelMarker(sid, t.TurnNumber)
	// A free session lock means the runner is dead: settle the turn
	// without signalling a pid that may have been reused.
	if e.reconcile(sid) {
		return e.reload(t)
	}
	// Signal only the process that is still the runner we recorded; a reused
	// pid is left alone and the loop below settles the turn instead.
	if cur := e.reload(t); cur.RunnerPID > 0 && cur.RunnerIdentity != "" {
		if id, err := platform.ProcessIdentity(cur.RunnerPID); err == nil && id == cur.RunnerIdentity {
			_ = platform.SignalCancel(cur.RunnerPID)
		}
	}
	deadline := time.Now().Add(e.opts.Grace + cancelSettleExtra)
	for time.Now().Before(deadline) && ctx.Err() == nil {
		cur := e.reload(t)
		if cur.Status.Terminal() {
			return cur
		}
		e.reconcile(sid) // the runner may have died on the signal
		time.Sleep(cancelPollEvery)
	}
	return e.reload(t)
}

func (e *Engine) reload(t store.Turn) store.Turn {
	cur, err := e.st.LoadTurn(t.SessionID, t.TurnNumber)
	if err != nil {
		return t
	}
	return cur
}
