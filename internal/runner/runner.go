// Package runner implements the detached per-turn process (_run-turn) that
// runs a provider CLI, enforces timeout and cancellation, and records the
// final turn state.
package runner

import (
	"bufio"
	"bytes"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"sync"
	"time"

	"github.com/kshitijskumar/dom/internal/config"
	"github.com/kshitijskumar/dom/internal/platform"
	"github.com/kshitijskumar/dom/internal/provider"
	"github.com/kshitijskumar/dom/internal/store"
)

const (
	stderrTailMax    = 64 << 10
	failureDetailMax = 2 << 10
	progressEvery    = time.Second
	drainTimeout     = 2 * time.Second
	killWait         = 2 * time.Second
	pollEvery        = 50 * time.Millisecond
)

// Inherited lock descriptors: the session lock and, for write turns, the
// cwd lock. They must not leak into the CLI.
const (
	sessionLockFd = 3
	cwdLockFd     = 4
)

// Main runs one turn and returns the process exit code.
func Main(args []string, reg provider.Registry) int {
	fs := flag.NewFlagSet("_run-turn", flag.ContinueOnError)
	dataDir := fs.String("data-dir", "", "data directory")
	sid := fs.String("session", "", "session id")
	turnNo := fs.Int("turn", 0, "turn number")
	if err := fs.Parse(args); err != nil || *dataDir == "" || *sid == "" || *turnNo < 1 {
		fmt.Fprintln(os.Stderr, "usage: _run-turn --data-dir D --session S --turn N")
		return 2
	}

	cancelCh := make(chan os.Signal, 1)
	platform.NotifyCancel(cancelCh)
	platform.SetCloseOnExec(sessionLockFd)
	platform.SetCloseOnExec(cwdLockFd)

	st, err := store.Open(*dataDir)
	if err != nil {
		fmt.Fprintln(os.Stderr, "runner:", err)
		return 1
	}
	turn, err := st.LoadTurn(*sid, *turnNo)
	if err != nil {
		fmt.Fprintln(os.Stderr, "runner:", err)
		return 1
	}
	r := &run{st: st, reg: reg, turn: turn, cancelCh: cancelCh}
	if err := r.execute(); err != nil {
		fmt.Fprintln(os.Stderr, "runner:", err)
		return 1
	}
	return 0
}

type run struct {
	st       *store.Store
	reg      provider.Registry
	turn     store.Turn
	cancelCh chan os.Signal

	mu         sync.Mutex // guards parser and stderrTail
	parser     provider.OutputParser
	stderrTail []byte
}

func (r *run) execute() error {
	t := &r.turn
	t.RunnerPID = os.Getpid()
	if err := r.st.SaveTurn(*t); err != nil {
		return err
	}
	// Order matters: the pid is recorded before the marker is checked, and
	// cancellation writes the marker before reading the pid.
	if r.st.Cancelled(t.SessionID, t.TurnNumber) {
		return r.finish(store.StatusCancelled, "", "")
	}
	adapter, ok := r.reg[t.Provider]
	if !ok || len(t.Command) == 0 {
		return r.finish(store.StatusFailed, "unknown_provider", "no adapter registered for "+t.Provider)
	}
	r.parser = adapter.NewParser()

	cli := exec.Command(t.Command[0], t.Command[1:]...)
	cli.Dir = t.Cwd
	cli.Env = os.Environ()
	if t.StdinFromPrompt {
		in, err := os.Open(r.st.PromptPath(t.SessionID, t.TurnNumber))
		if err != nil {
			return r.finish(store.StatusFailed, "cli_start_failed", err.Error())
		}
		defer in.Close()
		cli.Stdin = in
	}
	platform.NewProcessGroup(cli)

	outR, outW, err := os.Pipe()
	if err != nil {
		return err
	}
	errR, errW, err := os.Pipe()
	if err != nil {
		return err
	}
	// *os.File writers are connected directly, so Wait does not block on
	// a grandchild that keeps the pipe open.
	cli.Stdout, cli.Stderr = outW, errW
	rawLog, err := os.OpenFile(r.st.RawLogPath(t.SessionID, t.TurnNumber), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer rawLog.Close()

	if err := cli.Start(); err != nil {
		outW.Close()
		errW.Close()
		outR.Close()
		errR.Close()
		return r.finish(store.StatusFailed, "cli_start_failed", err.Error())
	}
	outW.Close()
	errW.Close()
	pgid := cli.Process.Pid
	t.CLIPgid = pgid
	if err := r.st.SaveTurn(*t); err != nil {
		platform.SignalGroup(pgid, true)
		cli.Wait()
		return err
	}

	var rawMu sync.Mutex
	logLine := func(b []byte) {
		rawMu.Lock()
		rawLog.Write(b)
		rawMu.Unlock()
	}
	var readers sync.WaitGroup
	readers.Add(2)
	go func() {
		defer readers.Done()
		br := bufio.NewReader(outR)
		for {
			line, err := br.ReadBytes('\n')
			if len(line) > 0 {
				logLine(line)
				r.mu.Lock()
				r.parser.Feed(bytes.TrimRight(line, "\r\n"))
				r.mu.Unlock()
			}
			if err != nil {
				return
			}
		}
	}()
	go func() {
		defer readers.Done()
		buf := make([]byte, 8192)
		for {
			n, err := errR.Read(buf)
			if n > 0 {
				logLine(buf[:n])
				r.mu.Lock()
				r.stderrTail = append(r.stderrTail, buf[:n]...)
				if len(r.stderrTail) > stderrTailMax {
					r.stderrTail = append([]byte(nil), r.stderrTail[len(r.stderrTail)-stderrTailMax:]...)
				}
				r.mu.Unlock()
			}
			if err != nil {
				return
			}
		}
	}()

	grace := time.Duration(t.GraceMillis) * time.Millisecond
	waitCh := make(chan error, 1)
	go func() { waitCh <- cli.Wait() }()
	timer := time.NewTimer(config.Seconds(t.TimeoutSeconds))
	defer timer.Stop()
	ticker := time.NewTicker(progressEvery)
	defer ticker.Stop()

	var (
		status   store.TurnStatus
		waitErr  error
		lastProg string
	)
loop:
	for {
		select {
		case waitErr = <-waitCh:
			break loop
		case <-timer.C:
			teardown(pgid, grace)
			waitErr = <-waitCh
			status = store.StatusTimedOut
			break loop
		case <-r.cancelCh:
			teardown(pgid, grace)
			waitErr = <-waitCh
			status = store.StatusCancelled
			break loop
		case <-ticker.C:
			r.mu.Lock()
			p := r.parser.Progress()
			r.mu.Unlock()
			if p != lastProg {
				lastProg = p
				r.st.SaveProgress(t.SessionID, t.TurnNumber, store.Progress{Snapshot: p, UpdatedAt: time.Now()})
			}
		}
	}
	if platform.GroupAlive(pgid) {
		teardown(pgid, grace)
	}
	// A holder outside the group cannot keep the turn open.
	deadline := time.Now().Add(drainTimeout)
	outR.SetReadDeadline(deadline)
	errR.SetReadDeadline(deadline)
	readers.Wait()
	outR.Close()
	errR.Close()

	if status != "" {
		return r.finish(status, "", "")
	}
	code := exitCode(waitErr)
	if code == 0 {
		return r.finish(store.StatusCompleted, "", "")
	}
	r.mu.Lock()
	tail := append([]byte(nil), r.stderrTail...)
	res := r.parser.Result()
	r.mu.Unlock()
	reason := adapter.ClassifyFailure(code, tail, res)
	if len(tail) > failureDetailMax {
		tail = tail[len(tail)-failureDetailMax:]
	}
	return r.finish(store.StatusFailed, reason, fmt.Sprintf("exit code %d: %s", code, tail))
}

func exitCode(err error) int {
	if err == nil {
		return 0
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode()
	}
	return -1
}

// teardown sends SIGTERM to the group, waits up to grace, then SIGKILLs.
func teardown(pgid int, grace time.Duration) {
	platform.SignalGroup(pgid, false)
	if !waitGone(pgid, grace) {
		platform.SignalGroup(pgid, true)
		waitGone(pgid, killWait)
	}
}

func waitGone(pgid int, d time.Duration) bool {
	end := time.Now().Add(d)
	for platform.GroupAlive(pgid) {
		if time.Now().After(end) {
			return false
		}
		time.Sleep(pollEvery)
	}
	return true
}

// finish persists the final state: output, session, then the turn record.
func (r *run) finish(status store.TurnStatus, reason, detail string) error {
	t := &r.turn
	var res provider.Result
	if r.parser != nil {
		r.mu.Lock()
		res = r.parser.Result()
		r.mu.Unlock()
	}
	if res.FinalMessage != "" {
		if err := store.WriteFileAtomic(r.st.OutputPath(t.SessionID, t.TurnNumber), []byte(res.FinalMessage), 0o600); err != nil {
			return err
		}
	}
	now := time.Now()
	sess, err := r.st.LoadSession(t.SessionID)
	if err != nil {
		return err
	}
	if sess.ProviderSessionID == "" && res.ProviderSessionID != "" {
		sess.ProviderSessionID = res.ProviderSessionID
	}
	sess.LastActivityAt = now
	if err := r.st.SaveSession(sess); err != nil {
		return err
	}
	t.Status = status
	t.FailureReason = reason
	t.FailureDetail = detail
	t.EndedAt = &now
	t.DurationMs = now.Sub(t.StartedAt).Milliseconds()
	t.Stats = res.Stats
	return r.st.SaveTurn(*t)
}
