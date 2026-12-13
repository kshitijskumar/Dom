package engine_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kshitijskumar/dom/internal/engine"
	"github.com/kshitijskumar/dom/internal/errs"
	"github.com/kshitijskumar/dom/internal/policy"
	"github.com/kshitijskumar/dom/internal/provider"
	"github.com/kshitijskumar/dom/internal/store"
	"github.com/kshitijskumar/dom/internal/testutil"
	"github.com/kshitijskumar/dom/internal/testutil/fakeprovider"
)

func TestStartWaitCompleted(t *testing.T) {
	e := testutil.NewEnv(t)
	r := start(t, e, nil, "", sc{Out: []string{"raw line"}, Final: "hello", Stderr: "warn", SleepMs: 50}, func(q *engine.StartRequest) { q.Label = "my label" })
	if r.Turn.Status != store.StatusRunning && r.Turn.Status != store.StatusCompleted {
		t.Fatalf("status %v", r.Turn.Status)
	}
	w := wait(t, e.Engine, r.Session.ID, r.Turn.TurnID)
	tr := w.Turn
	if tr.Status != store.StatusCompleted || w.Output.Content != "hello" {
		t.Fatalf("turn %+v output %+v", tr, w.Output)
	}
	if tr.SessionID != r.Session.ID || tr.TurnID != r.Session.ID+"-1" || tr.TurnNumber != 1 ||
		tr.Provider != "fake" || tr.EffectiveModel != "fake-model-fast" ||
		tr.RequestedEffort != policy.EffortMedium || tr.EffectiveEffort != policy.EffortMedium ||
		tr.Permissions != policy.ReadOnly || tr.MaxChildPermission != policy.ReadOnly ||
		tr.Depth != 1 || tr.Cwd != e.Cwd || tr.RunnerPID == 0 || tr.CLIPgid == 0 ||
		tr.EndedAt == nil || tr.DurationMs <= 0 || tr.TranscriptPath == "" || tr.OutputPath == "" || tr.StartedAt.IsZero() {
		t.Fatalf("incomplete metadata: %+v", tr)
	}
	raw, err := os.ReadFile(tr.TranscriptPath)
	if err != nil || !strings.Contains(string(raw), "raw line") || !strings.Contains(string(raw), "warn") {
		t.Fatalf("raw log %q %v", raw, err)
	}
	out, _ := os.ReadFile(tr.OutputPath)
	if string(out) != "hello" {
		t.Fatalf("output.txt %q", out)
	}
	if ents, _ := os.ReadDir(e.Cwd); len(ents) != 0 {
		t.Fatalf("files written under cwd: %v", ents)
	}
	if ls, err := e.Engine.ListSessions(ctx(), engine.ListFilter{}); err != nil || len(ls) != 1 || ls[0].Session.Label != "my label" {
		t.Fatalf("ListSessions %+v %v", ls, err)
	}
	sd, err := e.Engine.GetSession(ctx(), r.Session.ID)
	if err != nil || len(sd.Turns) != 1 || sd.Session.ProviderSessionID == "" || sd.Session.Cwd != e.Cwd || sd.Session.Label != "my label" {
		t.Fatalf("GetSession %+v %v", sd, err)
	}
}

func TestWaitShorterThanTurnReturnsRunningWithProgress(t *testing.T) {
	e := testutil.NewEnv(t)
	r := start(t, e, nil, "", sc{Progress: "thinking", SleepMs: 2500, Final: "done"})
	// Progress is flushed about once a second.
	var w engine.WaitResult
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		var err error
		w, err = e.Engine.WaitTurn(ctx(), engine.WaitRequest{SessionID: r.Session.ID, WaitSeconds: 1})
		if err != nil {
			t.Fatal(err)
		}
		if w.Progress != "" {
			break
		}
	}
	if w.Turn.Status != store.StatusRunning || w.Progress != "thinking" || w.Output.TotalBytes != 0 || w.Output.Content != "" {
		t.Fatalf("running wait: %+v", w)
	}
	w = wait(t, e.Engine, r.Session.ID, r.Turn.TurnID)
	if w.Turn.Status != store.StatusCompleted || w.Output.Content != "done" {
		t.Fatalf("second wait: %+v", w)
	}
}

func TestWaitHonoursContext(t *testing.T) {
	e := testutil.NewEnv(t)
	r := start(t, e, nil, "", sc{SleepMs: 3000})
	c, cancel := contextWithTimeout(100 * time.Millisecond)
	defer cancel()
	if _, err := e.Engine.WaitTurn(c, engine.WaitRequest{SessionID: r.Session.ID, WaitSeconds: 30}); err == nil {
		t.Fatal("expected context error")
	}
	e.Engine.CancelTurn(ctx(), engine.CancelRequest{SessionID: r.Session.ID})
}

func TestStartValidation(t *testing.T) {
	e := testutil.NewEnv(t)
	for name, tc := range map[string]struct {
		mut  func(*engine.StartRequest)
		want errs.Code
	}{
		"empty prompt":    {func(r *engine.StartRequest) { r.Prompt = "" }, errs.CodeInvalidRequest},
		"missing cwd":     {func(r *engine.StartRequest) { r.Cwd = "/no/such/dir" }, errs.CodeInvalidRequest},
		"unknown alias":   {func(r *engine.StartRequest) { r.Model = "nope" }, errs.CodeUnknownModel},
		"bare raw model":  {func(r *engine.StartRequest) { r.Model = "fake-model-fast" }, errs.CodeUnknownModel},
		"unknown prov":    {func(r *engine.StartRequest) { r.Provider = "zzz"; r.Model = "m" }, errs.CodeUnknownProvider},
		"bad effort":      {func(r *engine.StartRequest) { r.Effort = "extreme" }, errs.CodeInvalidRequest},
		"full access off": {func(r *engine.StartRequest) { r.Permissions = policy.FullAccess }, errs.CodeFullAccessOff},
	} {
		_, err := tryStart(nil, e, "", sc{}, tc.mut)
		if errs.CodeOf(err) != tc.want {
			t.Errorf("%s: got %v want %s", name, err, tc.want)
		}
	}
	if ids, _ := os.ReadDir(filepath.Join(e.Data, "sessions")); len(ids) != 0 {
		t.Fatalf("rejected starts left sessions behind: %v", ids)
	}
}

func TestFullAccessWhenEnabledAndTierUnsupported(t *testing.T) {
	e := testutil.NewEnv(t, func(o *testutil.Options) { o.ConfigExtra = "allow_full_access = true\n" })
	r := start(t, e, nil, "", sc{Final: "ok"}, perm(policy.FullAccess))
	if w := wait(t, e.Engine, r.Session.ID, r.Turn.TurnID); w.Turn.Permissions != policy.FullAccess {
		t.Fatalf("%+v", w.Turn)
	}
	e.Adapter.RefuseFullAccess = true
	_, err := tryStart(nil, e, e.Dir("other"), sc{}, perm(policy.FullAccess))
	if errs.CodeOf(err) != errs.CodeTierUnsupported {
		t.Fatalf("got %v", err)
	}
}

func TestEffortRecordedAndClamped(t *testing.T) {
	e := testutil.NewEnv(t)
	r := start(t, e, nil, "", sc{}, func(q *engine.StartRequest) { q.Effort = policy.EffortMax })
	w := wait(t, e.Engine, r.Session.ID, r.Turn.TurnID)
	if w.Turn.RequestedEffort != policy.EffortMax || w.Turn.EffectiveEffort != policy.EffortHigh {
		t.Fatalf("%+v", w.Turn)
	}
	// An alias default effort applies when the request gives none.
	r = start(t, e, nil, "", sc{}, func(q *engine.StartRequest) { q.Model = "fake-deep" })
	w = wait(t, e.Engine, r.Session.ID, r.Turn.TurnID)
	if w.Turn.RequestedEffort != policy.EffortHigh || w.Turn.EffectiveModel != "fake-model-deep" {
		t.Fatalf("%+v", w.Turn)
	}
}

func TestContinue(t *testing.T) {
	e := testutil.NewEnv(t, func(o *testutil.Options) { o.ConfigExtra = "allow_full_access = true\n" })
	rec := tempFile(t)
	r := start(t, e, nil, "", sc{Record: rec, Final: "first"}, perm(policy.WorkspaceWrite), func(q *engine.StartRequest) { q.Effort = policy.EffortLow })
	wait(t, e.Engine, r.Session.ID, r.Turn.TurnID)

	// Defaults: previous tier and previous requested effort.
	t2, err := e.Engine.ContinueSession(ctx(), engine.ContinueRequest{SessionID: r.Session.ID, Prompt: sc{Record: rec, Final: "second"}.JSON()})
	if err != nil {
		t.Fatal(err)
	}
	w := wait(t, e.Engine, r.Session.ID, t2.TurnID)
	if w.Output.Content != "second" || w.Turn.TurnNumber != 2 || w.Turn.Permissions != policy.WorkspaceWrite || w.Turn.RequestedEffort != policy.EffortLow {
		t.Fatalf("%+v", w)
	}
	// Explicit overrides apply to that turn only.
	t3, err := e.Engine.ContinueSession(ctx(), engine.ContinueRequest{SessionID: r.Session.ID,
		Prompt: sc{Record: rec}.JSON(), Permissions: policy.ReadOnly, Effort: policy.EffortHigh})
	if err != nil {
		t.Fatal(err)
	}
	w = wait(t, e.Engine, r.Session.ID, t3.TurnID)
	if w.Turn.Permissions != policy.ReadOnly || w.Turn.EffectiveEffort != policy.EffortHigh {
		t.Fatalf("%+v", w.Turn)
	}
	sd, _ := e.Engine.GetSession(ctx(), r.Session.ID)
	if sd.Turns[0].Permissions != policy.WorkspaceWrite || sd.Turns[1].Permissions != policy.WorkspaceWrite {
		t.Fatalf("override leaked into other turns: %+v", sd.Turns)
	}
	if sd.Session.Provider != "fake" || sd.Session.Model != "fake-model-fast" || sd.Session.Cwd != e.Cwd {
		t.Fatalf("identity changed: %+v", sd.Session)
	}
	recs := records(t, rec)
	if len(recs) != 3 || recs[0].Args[2] != "start" || recs[1].Args[2] != "resume" || recs[1].Args[3] != sd.Session.ProviderSessionID {
		t.Fatalf("invocations: %+v", recs)
	}
	// Full access override is gated like a new session.
	if _, err := e.Engine.ContinueSession(ctx(), engine.ContinueRequest{SessionID: r.Session.ID, Prompt: "x", Permissions: policy.FullAccess}); err != nil {
		t.Fatalf("full-access allowed by config: %v", err)
	}
}

func TestContinueErrors(t *testing.T) {
	e := testutil.NewEnv(t)
	if _, err := e.Engine.ContinueSession(ctx(), engine.ContinueRequest{SessionID: "0123456789abcdef01234567", Prompt: "x"}); errs.CodeOf(err) != errs.CodeNotFound {
		t.Fatalf("unknown session: %v", err)
	}
	if _, err := e.Engine.ContinueSession(ctx(), engine.ContinueRequest{SessionID: "../..", Prompt: "x"}); errs.CodeOf(err) != errs.CodeNotFound {
		t.Fatalf("unsafe id: %v", err)
	}
	// A turn that failed before the CLI reported a provider session.
	r := start(t, e, nil, "", sc{Exit: 1})
	w := wait(t, e.Engine, r.Session.ID, r.Turn.TurnID)
	if w.Turn.Status != store.StatusFailed || w.Turn.FailureReason != errs.ReasonCLIError || !strings.Contains(w.Turn.FailureDetail, "exit code 1") {
		t.Fatalf("%+v", w.Turn)
	}
	// The fake reports its session id before failing, so clear it to model a CLI that never did.
	sessPath := filepath.Join(e.Data, "sessions", r.Session.ID, "session.json")
	b, _ := os.ReadFile(sessPath)
	b = []byte(strings.Replace(string(b), `"provider_session_id"`, `"x_provider_session_id"`, 1))
	os.WriteFile(sessPath, b, 0o600)
	if _, err := e.Engine.ContinueSession(ctx(), engine.ContinueRequest{SessionID: r.Session.ID, Prompt: "x"}); errs.CodeOf(err) != errs.CodeNoProviderSession {
		t.Fatalf("got %v", err)
	}
}

func TestContinueWhileRunningIsBusy(t *testing.T) {
	e := testutil.NewEnv(t)
	r := start(t, e, nil, "", sc{Ready: tempFile(t) + "-ready", SleepMs: 1500})
	_, err := e.Engine.ContinueSession(ctx(), engine.ContinueRequest{SessionID: r.Session.ID, Prompt: "x"})
	if errs.CodeOf(err) != errs.CodeSessionBusy && errs.CodeOf(err) != errs.CodeNoProviderSession {
		t.Fatalf("got %v", err)
	}
	// Once the CLI has reported its session id, a second send is busy.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		_, err = e.Engine.ContinueSession(ctx(), engine.ContinueRequest{SessionID: r.Session.ID, Prompt: "x"})
		if errs.CodeOf(err) == errs.CodeSessionBusy {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if errs.CodeOf(err) != errs.CodeSessionBusy {
		t.Fatalf("got %v", err)
	}
	if ee := err.(*errs.Error); ee.Holder == nil || ee.Holder.SessionID != r.Session.ID || ee.Holder.TurnID != r.Turn.TurnID {
		t.Fatalf("busy holder %+v", ee.Holder)
	}
	wait(t, e.Engine, r.Session.ID, r.Turn.TurnID)
}

func TestBrokenResumeFailsWithoutFreshStart(t *testing.T) {
	e := testutil.NewEnv(t)
	rec := tempFile(t)
	r := start(t, e, nil, "", sc{Record: rec, BreakResume: true})
	wait(t, e.Engine, r.Session.ID, r.Turn.TurnID)
	t2, err := e.Engine.ContinueSession(ctx(), engine.ContinueRequest{SessionID: r.Session.ID, Prompt: sc{Record: rec, BreakResume: true}.JSON()})
	if err != nil {
		t.Fatal(err)
	}
	w := wait(t, e.Engine, r.Session.ID, t2.TurnID)
	if w.Turn.Status != store.StatusFailed || w.Turn.FailureReason != errs.ReasonResumeBroken {
		t.Fatalf("%+v", w.Turn)
	}
	for _, inv := range records(t, rec)[1:] {
		if inv.Args[2] != "resume" {
			t.Fatalf("a fresh start was attempted: %v", inv.Args)
		}
	}
	sd, _ := e.Engine.GetSession(ctx(), r.Session.ID)
	if sd.Session.ProviderSessionID == "" || len(sd.Turns) != 2 {
		t.Fatalf("session changed: %+v", sd)
	}
}

func TestContinueAfterTimeout(t *testing.T) {
	e := testutil.NewEnv(t, func(o *testutil.Options) { o.ConfigExtra = "default_timeout_seconds = 1\n" })
	rec := tempFile(t)
	r := start(t, e, nil, "", sc{Record: rec, SleepMs: 20000})
	w := wait(t, e.Engine, r.Session.ID, r.Turn.TurnID)
	if w.Turn.Status != store.StatusTimedOut {
		t.Fatalf("%+v", w.Turn)
	}
	t2, err := e.Engine.ContinueSession(ctx(), engine.ContinueRequest{SessionID: r.Session.ID, Prompt: sc{Record: rec, Final: "back"}.JSON()})
	if err != nil {
		t.Fatal(err)
	}
	w = wait(t, e.Engine, r.Session.ID, t2.TurnID)
	if w.Turn.Status != store.StatusCompleted || w.Output.Content != "back" || records(t, rec)[1].Args[2] != "resume" {
		t.Fatalf("%+v", w)
	}
}

func TestListSessionsFilter(t *testing.T) {
	e := testutil.NewEnv(t)
	other := e.Dir("other")
	a := start(t, e, nil, "", sc{})
	b := start(t, e, nil, other, sc{})
	wait(t, e.Engine, a.Session.ID, a.Turn.TurnID)
	wait(t, e.Engine, b.Session.ID, b.Turn.TurnID)
	all, err := e.Engine.ListSessions(ctx(), engine.ListFilter{})
	if err != nil || len(all) != 2 {
		t.Fatalf("%v %v", all, err)
	}
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(e.Cwd, link); err != nil {
		t.Fatal(err)
	}
	got, err := e.Engine.ListSessions(ctx(), engine.ListFilter{Cwd: link})
	if err != nil || len(got) != 1 || got[0].Session.ID != a.Session.ID || got[0].LatestStatus != store.StatusCompleted {
		t.Fatalf("%+v %v", got, err)
	}
}

func TestOpenNeverCreatesConfig(t *testing.T) {
	e := testutil.NewEnv(t)
	os.Remove(e.Config)
	e.NewEngine(testutil.Options{})
	if _, err := os.Stat(e.Config); err == nil {
		t.Fatal("Open created the config file")
	}
}

func TestOpenRejectsInvalidConfig(t *testing.T) {
	e := testutil.NewEnv(t)
	os.WriteFile(e.Config, []byte("max_depth = 0\n"), 0o600)
	if _, err := engine.Open(engine.Options{Registry: fakeprovider.Registry(e.Adapter)}); err == nil || !strings.Contains(err.Error(), "max_depth") {
		t.Fatalf("got %v", err)
	}
}

func contextWithTimeout(d time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), d)
}

func TestResumeReportingNewProviderSessionID(t *testing.T) {
	e := testutil.NewEnv(t)
	r := start(t, e, nil, "", sc{})
	wait(t, e.Engine, r.Session.ID, r.Turn.TurnID)
	providerID := func() string {
		sd, err := e.Engine.GetSession(ctx(), r.Session.ID)
		if err != nil {
			t.Fatal(err)
		}
		return sd.Session.ProviderSessionID
	}
	first := providerID()

	run := func(s sc) store.Turn {
		turn, err := e.Engine.ContinueSession(ctx(), engine.ContinueRequest{SessionID: r.Session.ID, Prompt: s.JSON()})
		if err != nil {
			t.Fatal(err)
		}
		return wait(t, e.Engine, r.Session.ID, turn.TurnID).Turn
	}
	if tr := run(sc{ReportID: "psid-renewed", ResumeMarker: true}); tr.Status != store.StatusCompleted {
		t.Fatalf("%+v", tr)
	}
	if got := providerID(); got != "psid-renewed" || got == first {
		t.Fatalf("completed turn did not replace the id: %q", got)
	}
	if tr := run(sc{ReportID: "psid-from-failure", Exit: 1}); tr.Status != store.StatusFailed {
		t.Fatalf("%+v", tr)
	}
	if got := providerID(); got != "psid-renewed" {
		t.Fatalf("failed turn replaced the id: %q", got)
	}
}

func TestSilentFreshStartOnResumeFailsExplicitly(t *testing.T) {
	e := testutil.NewEnv(t)
	r := start(t, e, nil, "", sc{})
	wait(t, e.Engine, r.Session.ID, r.Turn.TurnID)
	before, _ := e.Engine.GetSession(ctx(), r.Session.ID)
	// The CLI exits 0 with a brand-new session id and no sign it resumed.
	turn, err := e.Engine.ContinueSession(ctx(), engine.ContinueRequest{SessionID: r.Session.ID, Prompt: sc{ReportID: "psid-fresh", Final: "from scratch"}.JSON()})
	if err != nil {
		t.Fatal(err)
	}
	w := wait(t, e.Engine, r.Session.ID, turn.TurnID)
	if w.Turn.Status != store.StatusFailed || w.Turn.FailureReason != errs.ReasonResumeBroken || !strings.Contains(w.Turn.FailureDetail, "psid-fresh") {
		t.Fatalf("%+v", w.Turn)
	}
	after, _ := e.Engine.GetSession(ctx(), r.Session.ID)
	if after.Session.ProviderSessionID != before.Session.ProviderSessionID {
		t.Fatalf("stored id changed to %q", after.Session.ProviderSessionID)
	}
}

func TestWaitUsesConfiguredDefaultWaitSeconds(t *testing.T) {
	e := testutil.NewEnv(t, func(o *testutil.Options) { o.ConfigExtra = "default_wait_seconds = 1\n" })
	r := start(t, e, nil, "", sc{SleepMs: 6000})
	begin := time.Now()
	w, err := e.Engine.WaitTurn(ctx(), engine.WaitRequest{SessionID: r.Session.ID})
	if err != nil {
		t.Fatal(err)
	}
	if took := time.Since(begin); w.Turn.Status != store.StatusRunning || took < 800*time.Millisecond || took > 3*time.Second {
		t.Fatalf("status %s after %v", w.Turn.Status, took)
	}
}

func TestTurnStatsRecorded(t *testing.T) {
	e := testutil.NewEnv(t)
	want := provider.Stats{InputTokens: 120, OutputTokens: 45, CostUSD: 0.25}
	r := start(t, e, nil, "", sc{Final: "ok", Stats: &want})
	w := wait(t, e.Engine, r.Session.ID, r.Turn.TurnID)
	if w.Turn.Stats == nil || *w.Turn.Stats != want {
		t.Fatalf("stats %+v", w.Turn.Stats)
	}
}

func TestHugeStdoutLineIsLoggedButNotParsed(t *testing.T) {
	e := testutil.NewEnv(t)
	huge := strings.Repeat("x", 3<<20)
	r := start(t, e, nil, "", sc{Out: []string{huge}, Final: "still fine"})
	w := wait(t, e.Engine, r.Session.ID, r.Turn.TurnID)
	if w.Turn.Status != store.StatusCompleted || w.Output.Content != "still fine" {
		t.Fatalf("%+v", w)
	}
	st, err := os.Stat(w.Turn.TranscriptPath)
	if err != nil || st.Size() < int64(len(huge)) {
		t.Fatalf("raw log lost bytes: %v %v", st, err)
	}
}

func TestOpenDefaultsNonPositiveDurations(t *testing.T) {
	e := testutil.NewEnv(t)
	eng, err := engine.Open(engine.Options{Registry: fakeprovider.Registry(e.Adapter), RunnerPath: e.Domtest, PollInterval: -1, Grace: -1})
	if err != nil {
		t.Fatal(err)
	}
	r := start(t, e, eng, "", sc{Final: "ok"})
	if w := wait(t, eng, r.Session.ID, r.Turn.TurnID); w.Output.Content != "ok" {
		t.Fatalf("%+v", w)
	}
}

func TestWaitTurnsSingleAndAlreadyTerminal(t *testing.T) {
	e := testutil.NewEnv(t)
	r := start(t, e, nil, "", sc{SleepMs: 150, Final: "single-ok"})
	res, err := e.Engine.WaitTurns(ctx(), []engine.WaitTarget{{SessionID: r.Session.ID, TurnID: r.Turn.TurnID}}, false)
	if err != nil {
		t.Fatalf("WaitTurns running: %v", err)
	}
	if len(res) != 1 || res[0].Turn.Status != store.StatusCompleted || res[0].Output.Content != "single-ok" {
		t.Fatalf("WaitTurns running = %+v", res)
	}

	// Already terminal returns immediately without waiting for a poll tick.
	engSlowPoll, err := engine.Open(engine.Options{
		Registry:     fakeprovider.Registry(e.Adapter),
		RunnerPath:   e.Domtest,
		PollInterval: 5 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	t0 := time.Now()
	res2, err := engSlowPoll.WaitTurns(ctx(), []engine.WaitTarget{{SessionID: r.Session.ID}}, false)
	if err != nil {
		t.Fatalf("WaitTurns already-terminal: %v", err)
	}
	if took := time.Since(t0); took > 500*time.Millisecond {
		t.Fatalf("WaitTurns already-terminal took %v, expected immediate return", took)
	}
	if len(res2) != 1 || res2[0].Turn.TurnID != r.Turn.TurnID || res2[0].Output.Content != "single-ok" {
		t.Fatalf("WaitTurns by SessionID = %+v", res2)
	}
}

func TestWaitTurnsMultipleAllAndAny(t *testing.T) {
	e := testutil.NewEnv(t)
	slow := start(t, e, nil, "", sc{SleepMs: 2500, Progress: "slow-working", Final: "slow-done"})
	fast := start(t, e, nil, "", sc{SleepMs: 100, Final: "fast-done"})
	defer e.Engine.CancelTurn(ctx(), engine.CancelRequest{SessionID: slow.Session.ID})

	// any=true returns as soon as fast finishes, keeping input order [slow, fast].
	resAny, err := e.Engine.WaitTurns(ctx(), []engine.WaitTarget{
		{SessionID: slow.Session.ID, TurnID: slow.Turn.TurnID},
		{SessionID: fast.Session.ID, TurnID: fast.Turn.TurnID},
	}, true)
	if err != nil {
		t.Fatalf("WaitTurns any: %v", err)
	}
	if len(resAny) != 2 {
		t.Fatalf("len = %d, want 2", len(resAny))
	}
	if resAny[0].Turn.TurnID != slow.Turn.TurnID || resAny[0].Turn.Status != store.StatusRunning {
		t.Fatalf("resAny[0] = %+v, want slow running", resAny[0])
	}
	if resAny[1].Turn.TurnID != fast.Turn.TurnID || resAny[1].Turn.Status != store.StatusCompleted || resAny[1].Output.Content != "fast-done" {
		t.Fatalf("resAny[1] = %+v, want fast completed", resAny[1])
	}

	// any=false waits until both complete, preserving input order.
	resAll, err := e.Engine.WaitTurns(ctx(), []engine.WaitTarget{
		{SessionID: slow.Session.ID, TurnID: slow.Turn.TurnID},
		{SessionID: fast.Session.ID, TurnID: fast.Turn.TurnID},
	}, false)
	if err != nil {
		t.Fatalf("WaitTurns all: %v", err)
	}
	if resAll[0].Turn.Status != store.StatusCompleted || resAll[0].Output.Content != "slow-done" {
		t.Fatalf("resAll[0] = %+v", resAll[0])
	}
	if resAll[1].Turn.Status != store.StatusCompleted || resAll[1].Output.Content != "fast-done" {
		t.Fatalf("resAll[1] = %+v", resAll[1])
	}
}

func TestWaitTurnsAnyMultipleAlreadyTerminal(t *testing.T) {
	e := testutil.NewEnv(t)
	done1 := start(t, e, nil, "", sc{Final: "one"})
	done2 := start(t, e, nil, "", sc{Final: "two"})
	wait(t, e.Engine, done1.Session.ID, done1.Turn.TurnID)
	wait(t, e.Engine, done2.Session.ID, done2.Turn.TurnID)
	running := start(t, e, nil, "", sc{SleepMs: 4000, Final: "three"})
	defer e.Engine.CancelTurn(ctx(), engine.CancelRequest{SessionID: running.Session.ID})

	res, err := e.Engine.WaitTurns(ctx(), []engine.WaitTarget{
		{SessionID: done1.Session.ID, TurnID: done1.Turn.TurnID},
		{SessionID: running.Session.ID, TurnID: running.Turn.TurnID},
		{SessionID: done2.Session.ID, TurnID: done2.Turn.TurnID},
	}, true)
	if err != nil {
		t.Fatalf("WaitTurns: %v", err)
	}
	if len(res) != 3 {
		t.Fatalf("len = %d, want 3", len(res))
	}
	if res[0].Turn.Status != store.StatusCompleted || res[0].Output.Content != "one" {
		t.Fatalf("res[0] = %+v", res[0])
	}
	if res[1].Turn.Status != store.StatusRunning {
		t.Fatalf("res[1] = %+v, want running", res[1])
	}
	if res[2].Turn.Status != store.StatusCompleted || res[2].Output.Content != "two" {
		t.Fatalf("res[2] = %+v", res[2])
	}
}

func TestWaitTurnsErrorsAndCancellation(t *testing.T) {
	e := testutil.NewEnv(t)
	if _, err := e.Engine.WaitTurns(ctx(), nil, false); errs.CodeOf(err) != errs.CodeInvalidRequest {
		t.Fatalf("empty targets err = %v, want invalid_request", err)
	}
	if _, err := e.Engine.WaitTurns(ctx(), []engine.WaitTarget{{SessionID: "sess_missing"}}, false); errs.CodeOf(err) != errs.CodeNotFound {
		t.Fatalf("missing session err = %v, want not_found", err)
	}

	r := start(t, e, nil, "", sc{SleepMs: 3000, Final: "survived"})
	defer e.Engine.CancelTurn(ctx(), engine.CancelRequest{SessionID: r.Session.ID})

	if _, err := e.Engine.WaitTurns(ctx(), []engine.WaitTarget{{SessionID: r.Session.ID, TurnID: r.Session.ID + "-99"}}, false); errs.CodeOf(err) != errs.CodeNotFound {
		t.Fatalf("missing turn err = %v, want not_found", err)
	}

	cctx, cancel := context.WithCancel(ctx())
	cancel()
	if _, err := e.Engine.WaitTurns(cctx, []engine.WaitTarget{{SessionID: r.Session.ID}}, false); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled err = %v, want context.Canceled", err)
	}

	dctx, dcancel := contextWithTimeout(80 * time.Millisecond)
	defer dcancel()
	if _, err := e.Engine.WaitTurns(dctx, []engine.WaitTarget{{SessionID: r.Session.ID}}, false); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("deadline err = %v, want context.DeadlineExceeded", err)
	}

	// Verify the running turn was not disturbed by WaitTurns cancellation/timeout.
	sd, err := e.Engine.GetSession(ctx(), r.Session.ID)
	if err != nil || sd.Turns[0].Status != store.StatusRunning {
		t.Fatalf("turn disturbed: %+v %v", sd, err)
	}
}
