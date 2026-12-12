package engine

import (
	"context"
	"sort"

	"github.com/kshitijskumar/dom/internal/errs"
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
