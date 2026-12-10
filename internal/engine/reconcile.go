package engine

import (
	"github.com/kshitijskumar/dom/internal/errs"
	"github.com/kshitijskumar/dom/internal/platform"
	"github.com/kshitijskumar/dom/internal/store"
)

// reconcile settles a session whose latest turn says running but whose
// runner is gone. It reports false only when a held session lock shows a
// live runner (or the lock cannot be taken), so there was nothing to settle.
func (e *Engine) reconcile(sid string) bool {
	t, err := e.latestTurn(sid)
	if err != nil || t.Status != store.StatusRunning {
		return true
	}
	lock, ok, err := e.st.TryLockSession(sid)
	if err != nil || !ok {
		return false
	}
	defer lock.Close()
	e.reconcileLocked(sid)
	return true
}

// reconcileLocked is the body of reconcile; the caller holds the session lock.
func (e *Engine) reconcileLocked(sid string) {
	t, err := e.latestTurn(sid)
	if err != nil || t.Status != store.StatusRunning {
		return
	}
	if t.CLIPgid > 0 && platform.GroupAlive(t.CLIPgid) && sameGroup(t) {
		platform.KillGroup(t.CLIPgid)
	}
	now := e.opts.Now()
	if e.st.Cancelled(sid, t.TurnNumber) {
		t.Finish(store.StatusCancelled, "", "", now)
	} else {
		t.Finish(store.StatusFailed, errs.ReasonRunnerCrashed, "", now)
	}
	if err := e.st.SaveTurn(t); err != nil {
		return
	}
	if sess, err := e.st.LoadSession(sid); err == nil {
		sess.LastActivityAt = now
		_ = e.st.SaveSession(sess)
	}
}

// sameGroup reports whether the recorded process group is still the CLI
// group this turn started, so a group id reused after a long outage or a
// reboot is never killed.
func sameGroup(t store.Turn) bool {
	if t.CLIIdentity == "" {
		return false // identity never recorded
	}
	boot, err := platform.BootID()
	if err != nil || boot != platform.IdentityBootPart(t.CLIIdentity) {
		return false // rebooted: every earlier process is gone
	}
	if id, err := platform.ProcessIdentity(t.CLIPgid); err == nil {
		return id == t.CLIIdentity // our leader, or a newcomer that reused the id
	}
	// The leader is gone but the group lives on: a group id is not reused
	// while any member exists, so these are our CLI's orphans.
	return true
}
