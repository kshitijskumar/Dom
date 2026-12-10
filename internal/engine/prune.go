package engine

import (
	"context"
	"time"

	"github.com/kshitijskumar/dom/internal/store"
)

// Prune removes sessions idle longer than retention_days, never touching a
// session with an active turn. It returns the removed session ids.
func (e *Engine) Prune(ctx context.Context) ([]string, error) {
	ids, err := e.st.ListSessionIDs()
	if err != nil {
		return nil, err
	}
	ttl := time.Duration(e.cfg.RetentionDays) * 24 * time.Hour
	var removed []string
	for _, id := range ids {
		if ctx.Err() != nil {
			return removed, ctx.Err()
		}
		if _, err := e.st.LoadSession(id); err != nil {
			continue // not yet created (a start is in progress) or unreadable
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
	return removed, nil
}
