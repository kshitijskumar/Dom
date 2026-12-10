package engine

import (
	"context"
	"errors"
	"time"

	"github.com/kshitijskumar/dom/internal/config"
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

// ReadRequest pages through a turn's clean output.
type ReadRequest struct {
	SessionID string
	TurnID    string
	Offset    int64
	MaxBytes  int // 0 = config max_inline_output_bytes
}

// SessionDetail is a session with all of its turns.
type SessionDetail struct {
	Session store.Session
	Turns   []store.Turn
}

// SessionSummary is a session with the state of its latest turn.
type SessionSummary struct {
	Session      store.Session
	LatestStatus store.TurnStatus
}

// ListFilter narrows ListSessions.
type ListFilter struct {
	Cwd string // optional; canonicalised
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
			return store.Turn{}, errf(CodeNotFound, "turn not found")
		}
		n = tn
	}
	t, err := e.st.LoadTurn(sid, n)
	if errors.Is(err, store.ErrNotFound) {
		return t, errf(CodeNotFound, "turn not found")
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

// ReadOutput returns a byte slice of a turn's clean output.
func (e *Engine) ReadOutput(ctx context.Context, r ReadRequest) (OutputSlice, error) {
	if r.Offset < 0 || r.MaxBytes < 0 {
		return OutputSlice{}, errf(CodeInvalidRequest, "offset and max_bytes must not be negative")
	}
	e.reconcile(r.SessionID)
	t, err := e.resolveTurn(r.SessionID, r.TurnID)
	if err != nil {
		return OutputSlice{}, err
	}
	max := r.MaxBytes
	if max == 0 {
		max = e.cfg.MaxInlineOutputBytes
	}
	return e.st.ReadOutput(t.SessionID, t.TurnNumber, r.Offset, max)
}

// GetSession returns a session and all of its turns.
func (e *Engine) GetSession(ctx context.Context, id string) (SessionDetail, error) {
	if _, err := e.loadSession(id); err != nil {
		return SessionDetail{}, err
	}
	e.reconcile(id)
	sess, err := e.loadSession(id)
	if err != nil {
		return SessionDetail{}, err
	}
	d := SessionDetail{Session: sess}
	for n := 1; n <= sess.TurnCount; n++ {
		t, err := e.st.LoadTurn(id, n)
		if err != nil {
			return SessionDetail{}, err
		}
		d.Turns = append(d.Turns, t)
	}
	return d, nil
}

// ListSessions lists sessions, optionally only those of one cwd.
func (e *Engine) ListSessions(ctx context.Context, f ListFilter) ([]SessionSummary, error) {
	var ids []string
	var err error
	if f.Cwd != "" {
		cwd, cerr := canonicalDir(f.Cwd)
		if cerr != nil {
			return nil, errf(CodeInvalidRequest, cerr.Error())
		}
		ids, err = e.st.SessionIDsByCwd(cwd)
	} else {
		ids, err = e.st.ListSessionIDs()
	}
	if err != nil {
		return nil, err
	}
	var out []SessionSummary
	for _, id := range ids {
		e.reconcile(id)
		s, err := e.st.LoadSession(id)
		if err != nil {
			continue // pruned or still being created
		}
		sum := SessionSummary{Session: s}
		if t, err := e.st.LoadTurn(id, s.TurnCount); err == nil {
			sum.LatestStatus = t.Status
		}
		out = append(out, sum)
	}
	return out, nil
}
