package engine

import (
	"context"
	"sort"

	"github.com/kshitijskumar/dom/internal/errs"
	"github.com/kshitijskumar/dom/internal/provider"
	"github.com/kshitijskumar/dom/internal/store"
)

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
	Cwd             string           // optional; canonicalised
	Status          store.TurnStatus // optional; matches LatestStatus
	Provider        string           // optional
	ParentSessionID string           // optional
	Label           string           // optional; exact match
}

// LoadProgress returns the latest progress snapshot recorded for a turn, or "".
func (e *Engine) LoadProgress(sid string, turnNumber int) string {
	return e.st.LoadProgress(sid, turnNumber)
}

// ReadOutput returns a byte slice of a turn's clean output.
func (e *Engine) ReadOutput(ctx context.Context, r ReadRequest) (OutputSlice, error) {
	if r.Offset < 0 || r.MaxBytes < 0 {
		return OutputSlice{}, errs.New(errs.CodeInvalidRequest, "offset and max_bytes must not be negative")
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
			return nil, errs.New(errs.CodeInvalidRequest, cerr.Error())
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
		if f.Status != "" && sum.LatestStatus != f.Status {
			continue
		}
		if f.Provider != "" && s.Provider != f.Provider {
			continue
		}
		if f.ParentSessionID != "" && s.ParentSessionID != f.ParentSessionID {
			continue
		}
		if f.Label != "" && s.Label != f.Label {
			continue
		}
		out = append(out, sum)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].Session.LastActivityAt.Equal(out[j].Session.LastActivityAt) {
			return out[i].Session.LastActivityAt.After(out[j].Session.LastActivityAt)
		}
		return out[i].Session.ID > out[j].Session.ID
	})
	return out, nil
}

// ResolveTarget returns the turn a wait target refers to (reconciled), with the same errors as WaitTurns.
func (e *Engine) ResolveTarget(t WaitTarget) (store.Turn, error) {
	e.reconcile(t.SessionID)
	return e.resolveTurn(t.SessionID, t.TurnID)
}

// Reload re-reads a turn's record from the store (no reconcile; WaitTurns reconciles its targets).
func (e *Engine) Reload(t store.Turn) (store.Turn, error) {
	return e.st.LoadTurn(t.SessionID, t.TurnNumber)
}

// ReadActivity returns the activity lines of a turn after offset and the offset after the last complete line.
func (e *Engine) ReadActivity(t store.Turn, offset int64) ([]provider.Activity, int64, error) {
	return e.st.ReadActivity(t.SessionID, t.TurnNumber, offset)
}

// ChildTurn is a direct child turn of a watched turn.
type ChildTurn struct {
	Turn     store.Turn
	Label    string
	Identity string
}

// ChildTurns lists the turns of sessions whose ParentSessionID == parent.SessionID that started
// at or after parent.StartedAt (and, when the parent has ended, at or before parent.EndedAt),
// ordered by StartedAt. Direct children only. Reads the store; no reconcile.
func (e *Engine) ChildTurns(parent store.Turn) ([]ChildTurn, error) {
	ids, err := e.st.ListSessionIDs()
	if err != nil {
		return nil, err
	}
	var out []ChildTurn
	for _, id := range ids {
		sess, err := e.st.LoadSession(id)
		if err != nil || sess.ParentSessionID != parent.SessionID {
			continue
		}
		for n := 1; n <= sess.TurnCount; n++ {
			t, err := e.st.LoadTurn(id, n)
			if err != nil {
				continue
			}
			if t.StartedAt.Before(parent.StartedAt) || (parent.EndedAt != nil && t.StartedAt.After(*parent.EndedAt)) {
				continue
			}
			label, identity := e.Identity(t)
			out = append(out, ChildTurn{Turn: t, Label: label, Identity: identity})
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Turn.StartedAt.Before(out[j].Turn.StartedAt) })
	return out, nil
}
