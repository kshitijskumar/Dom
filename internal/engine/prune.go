package engine

import (
	"context"
	"errors"
	"os"
	"time"

	"github.com/kshitijskumar/dom/internal/store"
)

const leftoverAge = time.Hour

// Prune removes sessions idle longer than retention_days, never touching a
// session with an active turn. It returns the removed session ids.
func (e *Engine) Prune(ctx context.Context) ([]string, error) {
	ids, err := e.st.ListSessionIDs()
	if err != nil {
		return nil, err
	}
	ttl := e.cfg.RetentionTTL()
	var removed []string
	for _, id := range ids {
		if ctx.Err() != nil {
			return removed, ctx.Err()
		}
		if _, err := e.st.LoadSession(id); err != nil {
			// Only a missing session.json marks a leftover; an unreadable or
			// undecodable one belongs to a real session and is left alone.
			if errors.Is(err, store.ErrNotFound) && e.pruneLeftover(id) {
				removed = append(removed, id)
			}
			continue
		}
		lock, ok, err := e.st.TryLockSession(id)
		if err != nil || !ok {
			continue
		}
		e.reconcileLocked(id)
		sess, err := e.st.LoadSession(id)
		if t, terr := e.latestTurn(id); err == nil && (terr != nil || t.Status != store.StatusRunning) &&
			e.opts.Now().Sub(sess.LastActivityAt) > ttl {
			if e.st.RemoveSession(sess) == nil {
				removed = append(removed, id)
			}
		}
		lock.Close()
	}
	e.st.RemoveDanglingCwdMarkers()
	return removed, nil
}

// pruneLeftover removes a session directory that never got a session.json,
// the remains of a StartSession that died early. A start in progress locks
// before it writes session.json and finishes within moments, so an unlocked
// directory older than an hour is dead.
func (e *Engine) pruneLeftover(id string) bool {
	age, err := e.st.SessionDirAge(id)
	if err != nil || age < leftoverAge {
		return false
	}
	lock, ok, err := e.st.TryLockSession(id)
	if err != nil || !ok {
		return false
	}
	defer lock.Close()
	if _, err := e.st.LoadSession(id); !errors.Is(err, store.ErrNotFound) {
		return false
	}
	return os.RemoveAll(e.st.SessionDir(id)) == nil
}
