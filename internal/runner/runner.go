// Package runner implements the detached per-turn process (_run-turn) that
// runs a provider CLI, enforces timeout and cancellation, and records the
// final turn state.
package runner

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/kshitijskumar/dom/internal/config"
	"github.com/kshitijskumar/dom/internal/errs"
	"github.com/kshitijskumar/dom/internal/platform"
	"github.com/kshitijskumar/dom/internal/provider"
	"github.com/kshitijskumar/dom/internal/store"
)

const (
	maxParseLine     = 1 << 20 // longest stdout line handed to the parser
	stderrTailMax    = 64 << 10
	failureDetailMax = 2 << 10
	progressEvery    = time.Second
	drainTimeout     = 2 * time.Second
)

// Main runs one turn and returns the process exit code.
func Main(args []string, reg provider.Registry) int {
	fs := flag.NewFlagSet("_run-turn", flag.ContinueOnError)
	dataDir := fs.String("data-dir", "", "data directory")
	sid := fs.String("session", "", "session id")
	turnNo := fs.Int("turn", 0, "turn number")
	locks := fs.Int("locks", 0, "number of inherited lock files")
	if err := fs.Parse(args); err != nil || *dataDir == "" || *sid == "" || *turnNo < 1 {
		fmt.Fprintln(os.Stderr, "usage: _run-turn --data-dir D --session S --turn N")
		return 2
	}

	cancelCh := make(chan os.Signal, 1)
	platform.NotifyCancel(cancelCh)
	// Held for the life of the process: the OS drops the locks when it exits.
	held := platform.InheritedLocks(*locks)
	defer runtime.KeepAlive(held)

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
	identity, identErr := platform.ProcessIdentity(t.RunnerPID)
	t.RunnerIdentity = identity // empty when unreadable
	if err := r.st.SaveTurn(*t); err != nil {
		return err
	}
	if identErr != nil {
		// Cancel could never tell this runner from a reused pid.
		return r.finish(store.StatusFailed, errs.ReasonRunnerIdentity, identErr.Error())
	}
	// Order matters: the pid is recorded before the marker is checked, and
	// cancellation writes the marker before reading the pid.
	if r.st.Cancelled(t.SessionID, t.TurnNumber) {
		return r.finish(store.StatusCancelled, "", "")
	}
	adapter, ok := r.reg[t.Provider]
	if !ok || len(t.Command) == 0 {
		return r.finish(store.StatusFailed, errs.ReasonUnknownProvider, "no adapter registered for "+t.Provider)
	}
	r.parser = adapter.NewParser()
	sess, err := r.st.LoadSession(t.SessionID)
	if err != nil {
		return err
	}
	prevID := sess.ProviderSessionID // "" on a first turn

	cli := exec.Command(t.Command[0], t.Command[1:]...)
	cli.Dir = t.Cwd
	cli.Env = os.Environ()
	if t.StdinFromPrompt {
		in, err := os.Open(r.st.PromptPath(t.SessionID, t.TurnNumber))
		if err != nil {
			return r.finish(store.StatusFailed, errs.ReasonCLIStartFailed, err.Error())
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
	rawLog, err := r.st.OpenRawLog(t.SessionID, t.TurnNumber)
	if err != nil {
		return err
	}
	defer rawLog.Close()
	// Activity is best effort: a failure to open the file only skips it.
	actLog, _ := r.st.OpenActivityLog(t.SessionID, t.TurnNumber)
	if actLog != nil {
		defer actLog.Close()
	}
	src, _ := r.parser.(provider.ActivitySource)

	if err := cli.Start(); err != nil {
		outW.Close()
		errW.Close()
		outR.Close()
		errR.Close()
		return r.finish(store.StatusFailed, errs.ReasonCLIStartFailed, err.Error())
	}
	outW.Close()
	errW.Close()
	pgid := cli.Process.Pid
	t.CLIPgid = pgid
	// Empty when unreadable: reconcile then never kills this group.
	t.CLIIdentity, _ = platform.ProcessIdentity(pgid)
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
		var line []byte
		tooLong := false
		for {
			chunk, err := br.ReadSlice('\n')
			logLine(chunk) // the raw log keeps every byte
			if !tooLong {
				line = append(line, chunk...)
				if len(line) > maxParseLine {
					tooLong, line = true, nil // an over-long line is not parsed
				}
			}
			if err == bufio.ErrBufferFull {
				continue
			}
			if !tooLong && len(line) > 0 {
				r.mu.Lock()
				r.parser.Feed(bytes.TrimRight(line, "\r\n"))
				var acts []provider.Activity
				if src != nil {
					acts = src.DrainActivity()
				}
				r.mu.Unlock()
				for _, a := range acts {
					if actLog == nil {
						break
					}
					sa, ok := sanitize(a, t.Cwd)
					if !ok {
						continue
					}
					sa.At = time.Now()
					if b, err := json.Marshal(sa); err == nil {
						actLog.Write(append(b, '\n'))
					}
				}
			}
			line, tooLong = line[:0], false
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
				r.stderrTail = lastN(r.stderrTail, stderrTailMax)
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
			platform.TerminateGroup(pgid, grace)
			waitErr = <-waitCh
			status = store.StatusTimedOut
			break loop
		case <-r.cancelCh:
			platform.TerminateGroup(pgid, grace)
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
		platform.TerminateGroup(pgid, grace)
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
	r.mu.Lock()
	tail := append([]byte(nil), r.stderrTail...)
	res := r.parser.Result()
	var resumeErr error
	if code == 0 && prevID != "" {
		resumeErr = r.parser.CheckResume(prevID)
	}
	r.mu.Unlock()
	classify := func() errs.FailureReason {
		reason := adapter.ClassifyFailure(code, tail, res)
		if reason == errs.ReasonResumeBroken && prevID == "" {
			return errs.ReasonCLIError
		}
		return reason
	}
	if code == 0 {
		if res.ErrorDetail != "" {
			return r.finish(store.StatusFailed, classify(), string(lastN([]byte(res.ErrorDetail), failureDetailMax)))
		}
		if resumeErr != nil {
			return r.finish(store.StatusFailed, errs.ReasonResumeBroken, resumeErr.Error())
		}
		return r.finish(store.StatusCompleted, "", "")
	}
	reason := classify()
	detail := string(tail)
	if res.ErrorDetail != "" {
		if detail == "" {
			detail = res.ErrorDetail
		} else if !strings.Contains(detail, res.ErrorDetail) {
			detail = detail + "\n" + res.ErrorDetail
		}
	}
	detailBytes := lastN([]byte(detail), failureDetailMax)
	return r.finish(store.StatusFailed, reason, fmt.Sprintf("exit code %d: %s", code, detailBytes))
}

// lastN returns the final n bytes of b (all of it when shorter).
func lastN(b []byte, n int) []byte {
	if len(b) <= n {
		return b
	}
	return append([]byte(nil), b[len(b)-n:]...)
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

// finish persists the final state: output, session, then the turn record.
func (r *run) finish(status store.TurnStatus, reason errs.FailureReason, detail string) error {
	t := &r.turn
	var res provider.Result
	if r.parser != nil {
		r.mu.Lock()
		res = r.parser.Result()
		r.mu.Unlock()
	}
	if res.FinalMessage != "" {
		if err := r.st.WriteOutput(t.SessionID, t.TurnNumber, res.FinalMessage); err != nil {
			return err
		}
	}
	now := time.Now()
	sess, err := r.st.LoadSession(t.SessionID)
	if err != nil {
		return err
	}
	// A first id is kept from any end state (so a timed-out first turn can
	// be continued); an existing id is replaced only by a completed turn.
	if res.ProviderSessionID != "" && (sess.ProviderSessionID == "" || status == store.StatusCompleted) {
		sess.ProviderSessionID = res.ProviderSessionID
	}
	sess.LastActivityAt = now
	if err := r.st.SaveSession(sess); err != nil {
		return err
	}
	t.Finish(status, reason, detail, now)
	t.Stats = res.Stats
	return r.st.SaveTurn(*t)
}
