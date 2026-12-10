package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/kshitijskumar/dom/internal/engine"
	"github.com/kshitijskumar/dom/internal/errs"
	"github.com/kshitijskumar/dom/internal/policy"
	"github.com/kshitijskumar/dom/internal/store"
	"github.com/kshitijskumar/dom/internal/testutil/fakeprovider"
)

// openEngine opens an engine that re-executes this binary as its runner.
func openEngine() (*engine.Engine, error) {
	self, err := os.Executable()
	if err != nil {
		return nil, err
	}
	return engine.Open(engine.Options{
		Registry:   fakeprovider.Registry(&fakeprovider.Adapter{}),
		RunnerPath: self,
	})
}

func emit(v map[string]any) {
	b, _ := json.Marshal(v)
	fmt.Println(string(b))
}

func fakeCLI(args []string) int {
	if len(args) < 1 {
		return 2
	}
	mode := args[0]
	args = args[1:]
	psid := ""
	if mode == "resume" {
		if len(args) < 1 {
			return 2
		}
		psid, args = args[0], args[1:]
	}
	fs := flag.NewFlagSet("fakecli", flag.ContinueOnError)
	for _, n := range []string{"model", "effort", "tier", "delegation"} {
		fs.String(n, "", "")
	}
	if err := fs.Parse(args); err != nil {
		return 2
	}
	raw, _ := io.ReadAll(os.Stdin)
	var sc fakeprovider.Script
	if err := json.Unmarshal(raw, &sc); err != nil {
		sc = fakeprovider.Script{Final: "echo: " + string(raw)}
	}
	if sc.IgnoreTerm {
		signal.Ignore(syscall.SIGTERM)
	}
	record(sc, os.Args)

	if mode == "resume" && sc.BreakResume {
		fmt.Fprintln(os.Stderr, "session expired: resume_broken")
		return 3
	}
	if mode == "start" {
		psid = fmt.Sprintf("psid-%d-%d", os.Getpid(), time.Now().UnixNano())
	}
	prevID := psid
	if mode == "resume" && sc.ReportID != "" {
		psid = sc.ReportID
	}
	emit(map[string]any{"type": "session", "id": psid})
	for _, l := range sc.Out {
		fmt.Println(l)
	}
	if sc.Progress != "" {
		emit(map[string]any{"type": "progress", "text": sc.Progress})
	}
	if sc.Heartbeat != "" {
		go heartbeat(sc.Heartbeat)
	}
	self, _ := os.Executable()
	if sc.Grandchild {
		exec.Command(self, "sleeper", "--ignore-term", "--seconds", "120").Start()
	}
	if sc.Linger {
		// Outside the CLI's process group and holding its stdout/stderr, so
		// only the runner's drain deadline can stop it holding the turn open.
		c := exec.Command(self, "sleeper", "--seconds", "120")
		c.Stdout, c.Stderr = os.Stdout, os.Stderr
		c.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		if c.Start() == nil && sc.LingerPid != "" {
			os.WriteFile(sc.LingerPid, []byte(strconv.Itoa(c.Process.Pid)), 0o600)
		}
	}
	if sc.Ready != "" {
		os.WriteFile(sc.Ready, nil, 0o600)
	}
	if sc.Stderr != "" {
		fmt.Fprintln(os.Stderr, sc.Stderr)
	}
	final := sc.Final
	if sc.Delegate != nil {
		final = delegate(sc.Delegate)
	}
	if sc.SleepMs > 0 {
		time.Sleep(time.Duration(sc.SleepMs) * time.Millisecond)
	}
	if sc.FinalSize > 0 {
		var b strings.Builder
		for i := 0; b.Len() < sc.FinalSize; i++ {
			fmt.Fprintf(&b, "line %06d\n", i)
		}
		final = b.String()[:sc.FinalSize]
	}
	if sc.Exit != 0 {
		return sc.Exit
	}
	emit(map[string]any{"type": "final", "text": final, "stats": sc.Stats})
	if mode == "resume" && sc.ResumeMarker {
		// The last line before exiting 0: the runner must see it after draining.
		emit(map[string]any{"type": "resume", "resumed_from": prevID})
	}
	return 0
}

func record(sc fakeprovider.Script, argv []string) {
	if sc.Record == "" {
		return
	}
	inv := fakeprovider.Invocation{
		Args:  argv,
		Env:   map[string]string{},
		Start: time.Now().UnixNano(),
		Pgid:  syscall.Getpgrp(),
	}
	inv.Cwd, _ = os.Getwd()
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "DOM_") {
			k, v, _ := strings.Cut(kv, "=")
			inv.Env[k] = v
		}
	}
	b, _ := json.Marshal(inv)
	f, err := os.OpenFile(sc.Record, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err == nil {
		f.Write(append(b, '\n'))
		f.Close()
	}
}

func heartbeat(path string) {
	for {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err == nil {
			fmt.Fprintf(f, "%d\n", time.Now().UnixNano())
			f.Close()
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// delegate starts a nested session through the engine, as an LLM calling
// dom from inside its CLI would, and returns a summary of the outcome.
func delegate(d *fakeprovider.Delegate) string {
	ctx := context.Background()
	e, err := openEngine()
	if err != nil {
		return "ERR:open:" + err.Error()
	}
	perm, _ := policy.ParseTier(d.Permissions)
	maxChild, _ := policy.ParseTier(d.MaxChild)
	res, err := e.StartSession(ctx, engine.StartRequest{
		Prompt: d.Prompt, Cwd: d.Cwd, Model: d.Model,
		Permissions: perm, MaxChildPermission: maxChild,
	})
	if err != nil {
		if ee, ok := err.(*errs.Error); ok {
			return "ERR:" + string(ee.Code)
		}
		return "ERR:" + err.Error()
	}
	if d.Async {
		return "STARTED:" + res.Session.ID
	}
	for i := 0; i < 20; i++ {
		w, err := e.WaitTurn(ctx, engine.WaitRequest{SessionID: res.Session.ID, TurnID: res.Turn.TurnID, WaitSeconds: 5})
		if err != nil {
			return "ERR:wait:" + err.Error()
		}
		if w.Turn.Status.Terminal() {
			if w.Turn.Status != store.StatusCompleted {
				return "FAIL:" + string(w.Turn.Status) + ":" + string(w.Turn.FailureReason)
			}
			return "OK:" + w.Output.Content
		}
	}
	return "ERR:timeout"
}

// sleeper idles, optionally ignoring SIGTERM, as an orphan or grandchild.
func sleeper(args []string) int {
	fs := flag.NewFlagSet("sleeper", flag.ContinueOnError)
	ignore := fs.Bool("ignore-term", false, "")
	secs := fs.Int("seconds", 60, "")
	if fs.Parse(args) != nil {
		return 2
	}
	if *ignore {
		signal.Ignore(syscall.SIGTERM)
	}
	time.Sleep(time.Duration(*secs) * time.Second)
	return 0
}

// startAndExit starts a session and exits at once, leaving the detached
// runner behind. Usage: start-and-exit <cwd> <script-json>.
func startAndExit(args []string) int {
	if len(args) != 2 {
		return 2
	}
	e, err := openEngine()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	res, err := e.StartSession(context.Background(), engine.StartRequest{Prompt: args[1], Cwd: args[0], Model: "fake-fast"})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	fmt.Println(res.Session.ID, res.Turn.TurnID)
	return 0
}
