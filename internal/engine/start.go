package engine

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"time"

	"github.com/kshitijskumar/dom/internal/errs"
	"github.com/kshitijskumar/dom/internal/platform"
	"github.com/kshitijskumar/dom/internal/policy"
	"github.com/kshitijskumar/dom/internal/provider"
	"github.com/kshitijskumar/dom/internal/store"
)

const (
	lockRetryEvery = 20 * time.Millisecond
	lockRetryFor   = 2 * time.Second
)

// StartRequest begins a new session with its first turn.
type StartRequest struct {
	Prompt             string
	Cwd                string
	Provider           string // optional; with it, Model is a raw provider model id
	Model              string // alias, or raw model id when Provider is set
	Label              string
	Effort             policy.Effort
	Permissions        policy.Tier // zero = read-only
	MaxChildPermission policy.Tier // zero = the session's own tier
	DisableDelegation  bool
	TimeoutSeconds     int // 0 = config default_timeout_seconds
}

// ContinueRequest sends a follow-up turn to an existing session.
type ContinueRequest struct {
	SessionID      string
	Prompt         string
	Effort         policy.Effort // zero = previous turn's requested effort
	Permissions    policy.Tier   // zero = previous turn's tier
	TimeoutSeconds int           // 0 = config default_timeout_seconds
}

// StartResult is the new session and its running first turn.
type StartResult struct {
	Session store.Session
	Turn    store.Turn
}

type launchSpec struct {
	sess           store.Session
	lock           *store.Lock
	adapter        provider.Adapter
	binary         string
	tier           policy.Tier
	requested      policy.Effort
	effective      policy.Effort
	prompt         string
	caller         policy.Caller
	timeoutSeconds int
}

// StartSession creates a session and launches its first turn.
func (e *Engine) StartSession(ctx context.Context, req StartRequest) (StartResult, error) {
	caller, err := e.caller()
	if err != nil {
		return StartResult{}, err
	}
	if req.Prompt == "" {
		return StartResult{}, errNoPrompt()
	}
	if req.TimeoutSeconds < 0 {
		return StartResult{}, errs.New(errs.CodeInvalidRequest, "timeout_seconds must not be negative")
	}
	cwd, err := canonicalDir(req.Cwd)
	if err != nil {
		return StartResult{}, errs.New(errs.CodeInvalidRequest, err.Error())
	}
	adapter, alias, err := e.catalog.Resolve(ctx, req.Provider, req.Model)
	if err != nil {
		return StartResult{}, err
	}
	tier := req.Permissions
	if tier == policy.TierUnset {
		tier = policy.ReadOnly
	}
	if err := policy.CheckTier(tier, caller, e.cfg.AllowFullAccess); err != nil {
		return StartResult{}, err
	}
	if err := e.checkDepth(caller); err != nil {
		return StartResult{}, err
	}
	ceiling, err := policy.ChildCeiling(req.MaxChildPermission, tier, caller, e.cfg.AllowFullAccess)
	if err != nil {
		return StartResult{}, err
	}
	requested := firstEffort(req.Effort, alias.Effort, e.cfg.DefaultEffort)
	if err := checkEffort(requested); err != nil {
		return StartResult{}, err
	}
	model, effective, binary, err := e.prepareProvider(ctx, adapter, alias.Provider, alias.Model, requested)
	if err != nil {
		return StartResult{}, err
	}

	// After validation, so rejected requests do not pay for it.
	e.lazyPrune()

	sid, err := store.NewSessionID()
	if err != nil {
		return StartResult{}, err
	}
	if err := e.st.CreateSession(sid); err != nil {
		return StartResult{}, err
	}
	// Lock before session.json exists so a concurrent prune skips us.
	lock, ok, err := e.st.TryLockSession(sid)
	if err != nil || !ok {
		e.st.RemoveSessionDir(sid)
		if err == nil {
			err = errors.New("new session lock unexpectedly held")
		}
		return StartResult{}, err
	}
	defer lock.Close()
	now := e.opts.Now()
	sess := store.Session{
		ID:                 sid,
		Label:              req.Label,
		Cwd:                cwd,
		Provider:           alias.Provider,
		Model:              model,
		Depth:              caller.Depth + 1,
		ParentSessionID:    caller.ParentSessionID,
		MaxChildPermission: ceiling,
		DisableDelegation:  req.DisableDelegation,
		CreatedAt:          now,
		LastActivityAt:     now,
	}
	if err := e.st.AddCwdIndex(cwd, sid); err != nil {
		e.st.RemoveSessionDir(sid)
		return StartResult{}, err
	}
	turn, err := e.launchTurn(launchSpec{
		sess: sess, lock: lock, adapter: adapter, binary: binary, tier: tier,
		requested: requested, effective: effective, prompt: req.Prompt, caller: caller,
		timeoutSeconds: req.TimeoutSeconds,
	})
	if err != nil {
		e.st.RemoveSession(sess)
		return StartResult{}, err
	}
	sess.TurnCount = turn.TurnNumber
	return StartResult{Session: sess, Turn: turn}, nil
}

// ContinueSession launches a follow-up turn in an existing session.
func (e *Engine) ContinueSession(ctx context.Context, req ContinueRequest) (store.Turn, error) {
	caller, err := e.caller()
	if err != nil {
		return store.Turn{}, err
	}
	if err := e.checkDepth(caller); err != nil {
		return store.Turn{}, err
	}
	if req.Prompt == "" {
		return store.Turn{}, errNoPrompt()
	}
	if req.TimeoutSeconds < 0 {
		return store.Turn{}, errs.New(errs.CodeInvalidRequest, "timeout_seconds must not be negative")
	}
	if req.Effort != "" {
		if err := checkEffort(req.Effort); err != nil {
			return store.Turn{}, err
		}
	}
	sess, err := e.loadSession(req.SessionID)
	if err != nil {
		return store.Turn{}, err
	}
	e.reconcile(sess.ID)
	lock, err := e.lockSession(sess.ID)
	if err != nil {
		return store.Turn{}, err
	}
	defer lock.Close()
	// The runner may have died after the reconcile above and before the lock.
	e.reconcileLocked(sess.ID)
	sess, err = e.loadSession(sess.ID) // pruned while we waited?
	if err != nil {
		return store.Turn{}, err
	}
	if sess.ProviderSessionID == "" {
		return store.Turn{}, errs.New(errs.CodeNoProviderSession, "session has no provider session to resume")
	}
	prev, err := e.st.LoadTurn(sess.ID, sess.TurnCount)
	if err != nil {
		return store.Turn{}, errs.New(errs.CodeNotFound, "previous turn missing")
	}
	tier := req.Permissions
	if tier == policy.TierUnset {
		tier = prev.Permissions
	}
	if err := policy.CheckTier(tier, caller, e.cfg.AllowFullAccess); err != nil {
		return store.Turn{}, err
	}
	adapter, err := e.opts.Registry.Lookup(sess.Provider)
	if err != nil {
		return store.Turn{}, err
	}
	requested := firstEffort(req.Effort, prev.RequestedEffort, e.cfg.DefaultEffort)
	_, effective, binary, err := e.prepareProvider(ctx, adapter, sess.Provider, sess.Model, requested)
	if err != nil {
		return store.Turn{}, err
	}
	return e.launchTurn(launchSpec{
		sess: sess, lock: lock, adapter: adapter, binary: binary, tier: tier,
		requested: requested, effective: effective, prompt: req.Prompt, caller: caller,
		timeoutSeconds: req.TimeoutSeconds,
	})
}

// caller reads the nesting state from the environment, failing closed.
func (e *Engine) caller() (policy.Caller, error) {
	c, err := policy.CallerFromEnv(e.opts.Getenv)
	if err != nil {
		return policy.Caller{}, errs.New(errs.CodeInvalidCallerEnv, err.Error())
	}
	return c, nil
}

func errNoPrompt() error { return errs.New(errs.CodeInvalidRequest, "prompt is required") }

func (e *Engine) checkDepth(c policy.Caller) error {
	if c.Depth >= e.cfg.MaxDepth {
		return errs.New(errs.CodeDepthExceeded, "delegation depth "+strconv.Itoa(c.Depth)+" has reached max_depth "+strconv.Itoa(e.cfg.MaxDepth))
	}
	return nil
}

func checkEffort(eff policy.Effort) error {
	if !policy.ValidEffort(eff) {
		return errs.New(errs.CodeInvalidRequest, "invalid effort "+strconv.Quote(string(eff)))
	}
	return nil
}

// prepareProvider clamps model and effort through the adapter and finds the CLI.
func (e *Engine) prepareProvider(ctx context.Context, a provider.Adapter, providerName, model string, requested policy.Effort) (effModel string, effective policy.Effort, binary string, err error) {
	meta := e.catalog.LookupModel(ctx, providerName, model)
	effModel, effective, err = a.Resolve(model, requested, meta)
	if err != nil {
		return "", "", "", errs.New(errs.CodeInvalidRequest, err.Error())
	}
	binary, err = a.FindBinary(e.cfg.Providers[providerName].Binary)
	if err != nil {
		return "", "", "", errs.New(errs.CodeBinaryNotFound, err.Error())
	}
	return effModel, effective, binary, nil
}

// launchTurn starts the detached runner for the next turn. The caller keeps
// ownership of the session lock; the cwd lock is taken and released here.
func (e *Engine) launchTurn(l launchSpec) (store.Turn, error) {
	sess := l.sess
	n := sess.TurnCount + 1
	tid := store.TurnID(sess.ID, n)

	var cwdLock *store.Lock
	if l.tier >= policy.WorkspaceWrite {
		var err error
		cwdLock, err = e.lockCwd(sess.Cwd)
		if err != nil {
			return store.Turn{}, err
		}
		defer cwdLock.Close()
		prev := e.st.ReadHolder(sess.Cwd)
		if prev.SessionID != "" && prev.SessionID != sess.ID {
			if err := e.settleCrashedHolder(prev); err != nil {
				return store.Turn{}, err
			}
		}
	}

	depth, ceiling := policy.TurnNesting(sess.Depth, sess.MaxChildPermission, l.caller)
	if err := e.st.PrepareTurn(sess.ID, n); err != nil {
		return store.Turn{}, err
	}
	if err := e.st.WritePrompt(sess.ID, n, l.prompt); err != nil {
		return store.Turn{}, err
	}
	cmd, err := l.adapter.BuildCommand(provider.CommandRequest{
		Binary:            l.binary,
		Model:             sess.Model,
		Cwd:               sess.Cwd,
		PromptPath:        e.st.PromptPath(sess.ID, n),
		ProviderSessionID: sess.ProviderSessionID,
		Effort:            l.effective,
		Permissions:       l.tier,
		AllowDelegation:   !sess.DisableDelegation && depth < e.cfg.MaxDepth,
	})
	if err != nil {
		code := errs.CodeSpawnFailed
		if errors.Is(err, provider.ErrTierUnsupported) {
			code = errs.CodeTierUnsupported
		}
		return store.Turn{}, errs.New(code, err.Error())
	}

	timeoutSeconds := l.timeoutSeconds
	if timeoutSeconds <= 0 {
		timeoutSeconds = e.cfg.DefaultTimeoutSeconds
	}
	turn := store.Turn{
		SessionID:          sess.ID,
		TurnID:             tid,
		TurnNumber:         n,
		Status:             store.StatusRunning,
		Provider:           sess.Provider,
		EffectiveModel:     sess.Model,
		RequestedEffort:    l.requested,
		EffectiveEffort:    l.effective,
		Permissions:        l.tier,
		MaxChildPermission: ceiling,
		Depth:              depth,
		ParentSessionID:    sess.ParentSessionID,
		Cwd:                sess.Cwd,
		Command:            cmd.Args,
		StdinFromPrompt:    cmd.StdinFromPrompt,
		TimeoutSeconds:     timeoutSeconds,
		GraceMillis:        int(e.opts.Grace / time.Millisecond),
		StartedAt:          e.opts.Now(),
		TranscriptPath:     e.st.RawLogPath(sess.ID, n),
		OutputPath:         e.st.OutputPath(sess.ID, n),
	}
	if err := e.st.SaveTurn(turn); err != nil {
		return store.Turn{}, err
	}
	sess.TurnCount = n
	if err := e.st.SaveSession(sess); err != nil {
		return store.Turn{}, err
	}

	if cwdLock != nil {
		// Only now does the turn exist for anyone reading the holder.
		if err := e.st.WriteHolder(sess.Cwd, store.LockHolder{SessionID: sess.ID, TurnID: tid}); err != nil {
			return store.Turn{}, err
		}
	}

	runner := exec.Command(e.opts.RunnerPath, "_run-turn",
		"--data-dir", e.st.Root(), "--session", sess.ID, "--turn", strconv.Itoa(n))
	runner.Env = policy.ChildEnv(os.Environ(), depth, sess.ID, ceiling)
	locks := []*os.File{l.lock.File()}
	if cwdLock != nil {
		locks = append(locks, cwdLock.File())
	}
	platform.PassLocks(runner, locks...)
	runner.Args = append(runner.Args, "--locks", strconv.Itoa(len(locks)))
	platform.DetachRunner(runner)
	if err := runner.Start(); err != nil {
		now := e.opts.Now()
		turn.Finish(store.StatusFailed, errs.ReasonSpawnFailed, err.Error(), now)
		_ = e.st.SaveTurn(turn)
		return store.Turn{}, errs.New(errs.CodeSpawnFailed, err.Error())
	}
	go runner.Wait() // reap, so a long-lived engine leaves no zombie
	return turn, nil
}

// retryLock calls try until it gets the lock. A refused lock whose holder's
// turn has already finished is retried briefly, because the OS frees the
// lock a moment after the runner's final write; otherwise busy() is returned.
func retryLock(try func() (*store.Lock, bool, error), holderFinished func() bool, busy func() error) (*store.Lock, error) {
	deadline := time.Now().Add(lockRetryFor)
	for {
		lock, ok, err := try()
		if err != nil {
			return nil, err
		}
		if ok {
			return lock, nil
		}
		if !holderFinished() || time.Now().After(deadline) {
			return nil, busy()
		}
		time.Sleep(lockRetryEvery)
	}
}

// runnerAlive reports whether the turn's runner is still the process we
// recorded. A runner not yet recorded (a launch in progress) counts as alive.
func runnerAlive(t store.Turn) bool {
	if t.RunnerPID == 0 {
		return true
	}
	id, err := platform.ProcessIdentity(t.RunnerPID)
	return err == nil && id == t.RunnerIdentity
}

// settleCrashedHolder makes sure the previous cwd holder's turn is no longer
// running, so its orphaned CLI is dead before ours starts. We hold the cwd
// lock, so that holder's runner is gone; if another process is mid-reconcile
// it keeps the session lock for a moment, so wait it out. When it does not
// settle in time the new turn is refused rather than started beside an orphan.
func (e *Engine) settleCrashedHolder(prev store.LockHolder) error {
	deadline := time.Now().Add(lockRetryFor)
	for {
		pt, err := e.loadTurnByID(prev.TurnID)
		if err != nil || pt.Status != store.StatusRunning {
			return nil
		}
		e.reconcile(prev.SessionID)
		if pt, err = e.loadTurnByID(prev.TurnID); err != nil || pt.Status != store.StatusRunning {
			return nil
		}
		if time.Now().After(deadline) {
			return &errs.Error{Code: errs.CodeWriteLocked, Message: "the previous write turn in this cwd is still being cleaned up", Holder: holder(prev)}
		}
		time.Sleep(lockRetryEvery)
	}
}

// lockSession takes the session lock. It also retries while the holder is
// only settling a crashed runner's turn, which a reconciler does under the lock.
func (e *Engine) lockSession(sid string) (*store.Lock, error) {
	return retryLock(
		func() (*store.Lock, bool, error) {
			l, ok, err := e.st.TryLockSession(sid)
			if errors.Is(err, fs.ErrNotExist) {
				return nil, false, errs.New(errs.CodeNotFound, "session not found")
			}
			return l, ok, err
		},
		func() bool {
			t, _ := e.latestTurn(sid)
			return t.Status.Terminal() || (t.Status == store.StatusRunning && !runnerAlive(t))
		},
		func() error {
			t, _ := e.latestTurn(sid)
			return &errs.Error{Code: errs.CodeSessionBusy, Message: "session has an active turn",
				Holder: holder(store.LockHolder{SessionID: sid, TurnID: t.TurnID})}
		})
}

// lockCwd takes the cwd write lock.
func (e *Engine) lockCwd(cwd string) (*store.Lock, error) {
	var held store.LockHolder
	return retryLock(
		func() (*store.Lock, bool, error) {
			l, ok, h, err := e.st.TryLockCwd(cwd)
			held = h
			return l, ok, err
		},
		func() bool {
			if held.TurnID == "" {
				return true // a first holder that has not recorded itself yet
			}
			t, err := e.loadTurnByID(held.TurnID)
			if errors.Is(err, store.ErrNotFound) {
				return true // the named turn was pruned or never written
			}
			return err == nil && (t.Status.Terminal() || (t.Status == store.StatusRunning && !runnerAlive(t)))
		},
		func() error {
			return &errs.Error{Code: errs.CodeWriteLocked, Message: "another write turn holds this cwd", Holder: holder(held)}
		})
}

func (e *Engine) loadSession(sid string) (store.Session, error) {
	s, err := e.st.LoadSession(sid)
	if errors.Is(err, store.ErrNotFound) {
		return s, errs.New(errs.CodeNotFound, "session not found")
	}
	return s, err
}

func (e *Engine) loadTurnByID(id string) (store.Turn, error) {
	sid, n, err := store.ParseTurnID(id)
	if err != nil {
		return store.Turn{}, err
	}
	return e.st.LoadTurn(sid, n)
}

func (e *Engine) latestTurn(sid string) (store.Turn, error) {
	s, err := e.st.LoadSession(sid)
	if err != nil || s.TurnCount == 0 {
		return store.Turn{}, store.ErrNotFound
	}
	return e.st.LoadTurn(sid, s.TurnCount)
}

func canonicalDir(p string) (string, error) {
	if p == "" {
		return "", errors.New("cwd is required")
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	real, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", errors.New("cwd: " + err.Error())
	}
	st, err := os.Stat(real)
	if err != nil || !st.IsDir() {
		return "", errors.New("cwd " + strconv.Quote(real) + " is not a directory")
	}
	return real, nil
}

func firstEffort(es ...policy.Effort) policy.Effort {
	for _, e := range es {
		if e != "" {
			return e
		}
	}
	return ""
}

// holder converts a store lock holder for an error.
func holder(h store.LockHolder) *errs.Holder {
	e := errs.Holder(h)
	return &e
}
