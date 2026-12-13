package engine

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/kshitijskumar/dom/internal/store"
)

const leftoverAge = time.Hour

// PruneRequest narrows Prune. The zero value is the TTL prune lazyPrune uses.
type PruneRequest struct {
	OlderThan time.Duration // 0 = retention_days
	SessionID string        // only this session, whatever its age
	DryRun    bool          // report, remove nothing
}

// PruneResult lists what was (or, on DryRun, would be) removed, and the
// sessions that qualified but were skipped because a turn is running.
type PruneResult struct {
	Removed []string
	Skipped []string
}

// Prune removes sessions idle longer than the request's age (retention_days
// by default), never touching a session with an active turn. With DryRun it
// only reports; it still settles a crashed runner's turn, as every read of a
// session does.
func (e *Engine) Prune(ctx context.Context, r PruneRequest) (PruneResult, error) {
	var res PruneResult
	var errAll error
	ttl := r.OlderThan
	if ttl <= 0 {
		ttl = e.cfg.RetentionTTL()
	}
	var ids []string
	if r.SessionID != "" {
		if _, err := e.loadSession(r.SessionID); err != nil {
			return res, err
		}
		ids = []string{r.SessionID}
	} else {
		var err error
		if ids, err = e.st.ListSessionIDs(); err != nil {
			return res, err
		}
	}
	for _, id := range ids {
		if ctx.Err() != nil {
			return res, ctx.Err()
		}
		if _, err := e.st.LoadSession(id); err != nil {
			// Only a missing session.json marks a leftover; an unreadable or
			// undecodable one belongs to a real session and is left alone.
			if errors.Is(err, store.ErrNotFound) && e.pruneLeftover(id, r.DryRun) {
				res.Removed = append(res.Removed, id)
			}
			continue
		}
		lock, ok, err := e.st.TryLockSession(id)
		if err != nil {
			errAll = errors.Join(errAll, fmt.Errorf("lock session %s: %w", id, err))
			continue
		}
		if !ok {
			if e.qualifies(id, ttl, r.SessionID != "") {
				res.Skipped = append(res.Skipped, id)
			}
			continue
		}
		e.reconcileLocked(id)
		sess, err := e.st.LoadSession(id)
		if err != nil || (r.SessionID == "" && e.opts.Now().Sub(sess.LastActivityAt) <= ttl) {
			lock.Close()
			continue
		}
		if t, terr := e.latestTurn(id); terr == nil && t.Status == store.StatusRunning {
			res.Skipped = append(res.Skipped, id)
		} else if r.DryRun {
			res.Removed = append(res.Removed, id)
		} else if err := e.st.RemoveSession(sess); err != nil {
			errAll = errors.Join(errAll, fmt.Errorf("remove session %s: %w", id, err))
		} else {
			res.Removed = append(res.Removed, id)
		}
		lock.Close()
	}
	if !r.DryRun {
		e.st.RemoveDanglingCwdMarkers()
	}
	return res, errAll
}

// qualifies reports whether a session whose lock is held would otherwise be
// pruned: it is old enough (or was named explicitly).
func (e *Engine) qualifies(id string, ttl time.Duration, explicit bool) bool {
	sess, err := e.st.LoadSession(id)
	return err == nil && (explicit || e.opts.Now().Sub(sess.LastActivityAt) > ttl)
}

// pruneLeftover removes a session directory that never got a session.json,
// the remains of a StartSession that died early. A start in progress locks
// before it writes session.json and finishes within moments, so an unlocked
// directory older than an hour is dead. With dryRun it only reports.
func (e *Engine) pruneLeftover(id string, dryRun bool) bool {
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
	return dryRun || e.st.RemoveSessionDir(id) == nil
}
