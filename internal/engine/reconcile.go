package engine

import (
	"time"

	"github.com/kshitijskumar/dom/internal/platform"
	"github.com/kshitijskumar/dom/internal/store"
)

const orphanKillWait = 2 * time.Second

// reconcile settles a session whose latest turn says running but whose
// runner is gone. A held session lock means a live runner: nothing to do.
func (e *Engine) reconcile(sid string) {
	t, err := e.latestTurn(sid)
	if err != nil || t.Status != store.StatusRunning {
		return
	}
	lock, ok, err := e.st.TryLockSession(sid)
	if err != nil || !ok {
		return
	}
	defer lock.Close()
	e.reconcileLocked(sid)
}

// reconcileLocked is the body of reconcile; the caller holds the session lock.
func (e *Engine) reconcileLocked(sid string) {
	t, err := e.latestTurn(sid)
	if err != nil || t.Status != store.StatusRunning {
		return
	}
	if t.CLIPgid > 0 && platform.GroupAlive(t.CLIPgid) {
		platform.SignalGroup(t.CLIPgid, true)
		end := time.Now().Add(orphanKillWait)
		for platform.GroupAlive(t.CLIPgid) && time.Now().Before(end) {
			time.Sleep(20 * time.Millisecond)
		}
	}
	now := e.opts.Now()
	if e.st.Cancelled(sid, t.TurnNumber) {
		t.Status = store.StatusCancelled
	} else {
		t.Status = store.StatusFailed
		t.FailureReason = "runner_crashed"
	}
	t.EndedAt = &now
	t.DurationMs = now.Sub(t.StartedAt).Milliseconds()
	if err := e.st.SaveTurn(t); err != nil {
		return
	}
	if sess, err := e.st.LoadSession(sid); err == nil {
		sess.LastActivityAt = now
		_ = e.st.SaveSession(sess)
	}
}
