package platform

import "time"

const (
	groupPoll = 20 * time.Millisecond
	killWait  = 2 * time.Second
)

// WaitGroupGone polls until no process remains in the group or d elapses.
func WaitGroupGone(pgid int, d time.Duration) bool {
	end := time.Now().Add(d)
	for GroupAlive(pgid) {
		if time.Now().After(end) {
			return false
		}
		time.Sleep(groupPoll)
	}
	return true
}

// TerminateGroup sends SIGTERM, waits up to grace, then falls back to KillGroup.
func TerminateGroup(pgid int, grace time.Duration) {
	SignalGroup(pgid, false)
	if !WaitGroupGone(pgid, grace) {
		KillGroup(pgid)
	}
}

// KillGroup sends SIGKILL and waits briefly for the group to vanish.
func KillGroup(pgid int) {
	SignalGroup(pgid, true)
	WaitGroupGone(pgid, killWait)
}
