package cli

import (
	"strings"
	"testing"
	"time"

	"github.com/kshitijskumar/dom/internal/engine"
	"github.com/kshitijskumar/dom/internal/errs"
	"github.com/kshitijskumar/dom/internal/provider"
	"github.com/kshitijskumar/dom/internal/store"
)

var t0 = time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

func at(sec int) time.Time { return t0.Add(time.Duration(sec) * time.Second) }

func runningTurn() store.Turn {
	return store.Turn{SessionID: "abcdef0123456789abcdef01", TurnID: "abcdef0123456789abcdef01-1", TurnNumber: 1, Status: store.StatusRunning, StartedAt: t0, Provider: "agy"}
}

func newFeed() *activityFeed { return newActivityFeed(runningTurn(), "Dev · agy m high", "") }

func act(kind provider.ActivityKind, tool, target string, sec int) provider.Activity {
	return provider.Activity{Kind: kind, Tool: tool, Target: target, At: at(sec)}
}

func failed(a provider.Activity) provider.Activity { a.Failed = true; return a }

func eq(t *testing.T, got []string, want ...string) {
	t.Helper()
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("lines:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestFeedHeader(t *testing.T) {
	if got := newFeed().header(); got != "▶ Dev · agy m high · turn abcdef0123456789abcdef01-1" {
		t.Fatal(got)
	}
}

func TestFeedEditsMilestoneThenFold(t *testing.T) {
	f := newFeed()
	eq(t, f.step(at(5), []provider.Activity{
		act(provider.ActivityEdit, "Edit", "a.go", 4),
		act(provider.ActivityEdit, "Edit", "a.go", 5),
	}, nil, false), "00:04 edited a.go", "00:05 edited a.go (+1 more edit)")
	// Folded repeats then wait for the 15s cap.
	eq(t, f.step(at(6), []provider.Activity{act(provider.ActivityEdit, "Edit", "a.go", 6)}, nil, false))
	eq(t, f.step(at(21), nil, nil, false), "00:06 edited a.go (+1 more edit)")
}

func TestFeedFailedEditAndFooter(t *testing.T) {
	f := newFeed()
	eq(t, f.step(at(3), []provider.Activity{failed(act(provider.ActivityEdit, "Edit", "a.go", 2))}, nil, false), "00:02 Edit a.go ✗")
	done := runningTurn()
	done.Status, done.DurationMs = store.StatusCompleted, 7*60*1000
	if got := f.footer(done); got != "✓ completed in 7m · 1 tool use" {
		t.Fatal(got)
	}
	// A failed edit followed by a successful one prints both, and records the file once.
	eq(t, f.step(at(4), []provider.Activity{act(provider.ActivityEdit, "Edit", "a.go", 4)}, nil, false), "00:04 edited a.go")
	if got := f.footer(done); got != "✓ completed in 7m · 2 tool uses · 1 file edited" {
		t.Fatal(got)
	}
}

func TestFeedSubagents(t *testing.T) {
	f := newFeed()
	start := act(provider.ActivitySubagent, "Agent", "Review", 10)
	end := start
	end.End, end.At = true, at(70)
	bad := end
	bad.Failed, bad.At = true, at(80)
	eq(t, f.step(at(81), []provider.Activity{start, end, bad}, nil, false),
		"00:10 ↳ subagent Review started", "01:10 ↳ subagent Review finished", "01:20 ↳ subagent Review failed")
	if f.toolUses != 1 {
		t.Fatalf("subagent end counted as tool use: %d", f.toolUses)
	}
}

func TestFeedCommandsAndTests(t *testing.T) {
	f := newFeed()
	got := f.step(at(50), []provider.Activity{
		failed(act(provider.ActivityCommand, "Bash", "go test ./...", 10)),
		act(provider.ActivityCommand, "Bash", "go build ./...", 20),
		act(provider.ActivityCommand, "Bash", "go test ./...", 30),
		failed(act(provider.ActivityCommand, "Bash", "rm -rf x", 40)),
		failed(act(provider.ActivityTool, "WebSearch", "", 45)),
		act(provider.ActivityCommand, "Bash", "ls", 46),
	}, nil, false)
	eq(t, got,
		"00:10 ran go test ./... ✗",
		"00:20 ran go build ./... ✓",
		"00:30 ran go test ./... ✓",
		"00:40 ran rm -rf x ✗",
		"00:45 WebSearch ✗",
		"00:46 ran 1 command",
	)
	done := runningTurn()
	done.Status, done.DurationMs = store.StatusFailed, 61*1000
	done.FailureReason, done.FailureDetail = errs.ReasonCLIError, "boom"
	if got := f.footer(done); got != "✗ failed in 1m1s · 6 tool uses · tests passed · cli_error: boom" {
		t.Fatal(got)
	}
	// The last test command decides the result; a build does not.
	f.step(at(60), []provider.Activity{failed(act(provider.ActivityCommand, "Bash", "go vet ./...", 55))}, nil, false)
	if f.testResult != testPassed {
		t.Fatal(f.testResult)
	}
	f.step(at(61), []provider.Activity{failed(act(provider.ActivityCommand, "Bash", "pytest -x", 58))}, nil, false)
	if f.testResult != testFailed {
		t.Fatal(f.testResult)
	}
}

func TestFeedFoldCapAndFlushOrder(t *testing.T) {
	f := newFeed()
	reads := func(n, sec int) []provider.Activity {
		var out []provider.Activity
		for i := 0; i < n; i++ {
			out = append(out, act(provider.ActivityRead, "Read", "internal/engine/x.go", sec))
		}
		return out
	}
	eq(t, f.step(at(1), append(reads(2, 1), act(provider.ActivitySearch, "Grep", "", 1), act(provider.ActivityTool, "Skill", "", 1)), nil, false),
		"00:01 explored 2 files (internal/engine) · 1 search · 1 other tool use")
	// Within 15s of the last fold line nothing is printed.
	eq(t, f.step(at(10), reads(3, 10), nil, false))
	eq(t, f.step(at(15), reads(1, 15), nil, false))
	// At 16s the cap is over.
	eq(t, f.step(at(16), nil, nil, false), "00:15 explored 4 files (internal/engine)")
	// A milestone flushes the pending fold first, even inside the cap.
	f.step(at(17), reads(1, 17), nil, false)
	eq(t, f.step(at(18), []provider.Activity{act(provider.ActivityEdit, "Edit", "b.go", 18)}, nil, false),
		"00:17 explored 1 file (internal/engine)", "00:18 edited b.go")
}

func TestFeedFoldTextVariants(t *testing.T) {
	var s foldState
	for _, p := range []string{"a/x.go", "b/y.go", "c/z.go", "top.go"} {
		s.add(act(provider.ActivityRead, "Read", p, 1))
	}
	s.add(act(provider.ActivityEdit, "Edit", "", 1))
	s.add(act(provider.ActivityEdit, "Edit", "p.go", 1))
	s.add(act(provider.ActivityCommand, "Bash", "ls", 1))
	s.add(act(provider.ActivityCommand, "Bash", "pwd", 1))
	var multi foldState
	multi.add(act(provider.ActivityEdit, "Edit", "p.go", 1))
	multi.add(act(provider.ActivityEdit, "Edit", "q.go", 1))
	if got := multi.text(); got != "2 more edits" {
		t.Fatal(got)
	}
	if got := s.text(); got != "explored 4 files (a, b) · ran 2 commands · edited p.go (+2 more edits)" {
		t.Fatal(got)
	}
}

func TestFeedHeartbeat(t *testing.T) {
	f := newFeed()
	f.baseline(at(0), nil, nil)
	eq(t, f.step(at(119), nil, nil, false))
	eq(t, f.step(at(120), nil, nil, false), "02:00 still running · 0 tool uses")
	eq(t, f.step(at(239), nil, nil, false))
	eq(t, f.step(at(240), nil, nil, false), "04:00 still running · 0 tool uses")
	// A terminal drain after silence prints no heartbeat.
	eq(t, f.step(at(600), nil, nil, true))
}

func TestFeedBaselineCatchUp(t *testing.T) {
	f := newFeed()
	acts := []provider.Activity{act(provider.ActivityEdit, "Edit", "a.go", 5), act(provider.ActivityRead, "Read", "b.go", 6)}
	eq(t, f.baseline(at(90), acts, nil), "resumed at 01:30 · 2 tool uses so far")
	// Absorbed edits are not announced as new files, but are counted.
	eq(t, f.step(at(91), []provider.Activity{act(provider.ActivityEdit, "Edit", "a.go", 91)}, nil, false), "01:31 edited a.go (+1 more edit)")
	done := runningTurn()
	done.Status, done.DurationMs = store.StatusCompleted, 100000
	if got := f.footer(done); got != "✓ completed in 1m40s · 3 tool uses · 1 file edited" {
		t.Fatal(got)
	}
	// No catch-up when nothing happened, or when the turn is already terminal.
	eq(t, newFeed().baseline(at(1), nil, nil))
	term := runningTurn()
	term.Status = store.StatusCompleted
	eq(t, newActivityFeed(term, "x", "").baseline(at(1), acts, nil))
}

func kid(id, label, provName string, status store.TurnStatus, startSec int, endSec int) engine.ChildTurn {
	t := store.Turn{TurnID: id, Provider: provName, Status: status, StartedAt: at(startSec)}
	if endSec > 0 {
		e := at(endSec)
		t.EndedAt = &e
	}
	name := label
	if name == "" {
		name = provName
	}
	return engine.ChildTurn{Turn: t, Label: label, Identity: name + " · " + provName + " m high"}
}

func TestFeedChildren(t *testing.T) {
	f := newFeed()
	// Terminal at baseline: nothing. Running at baseline: only the finish later.
	f.baseline(at(10), nil, []engine.ChildTurn{
		kid("done-1", "Old", "codex", store.StatusCompleted, 1, 5),
		kid("run-1", "Run", "codex", store.StatusRunning, 2, 0),
	})
	eq(t, f.step(at(11), nil, []engine.ChildTurn{
		kid("done-1", "Old", "codex", store.StatusCompleted, 1, 5),
		kid("run-1", "Run", "codex", store.StatusRunning, 2, 0),
	}, false))
	eq(t, f.step(at(200), nil, []engine.ChildTurn{
		kid("done-1", "Old", "codex", store.StatusCompleted, 1, 5),
		kid("run-1", "Run", "codex", store.StatusCompleted, 2, 160),
	}, false), "02:40 ↳ child Run completed (2m38s)")

	// none -> running -> terminal.
	g := newFeed()
	g.baseline(at(0), nil, nil)
	eq(t, g.step(at(130), nil, []engine.ChildTurn{kid("k", "Rev", "codex", store.StatusRunning, 130, 0)}, false),
		"02:10 ↳ child Rev · codex m high started")
	eq(t, g.step(at(300), nil, []engine.ChildTurn{kid("k", "Rev", "codex", store.StatusFailed, 130, 270)}, false),
		"04:30 ↳ child Rev failed (2m20s)")

	// none -> terminal within one step prints both, in order; no label falls back to the provider.
	h := newFeed()
	h.baseline(at(0), nil, nil)
	eq(t, h.step(at(100), nil, []engine.ChildTurn{kid("q", "", "codex", store.StatusCompleted, 20, 90)}, false),
		"00:20 ↳ child codex · codex m high started", "01:30 ↳ child codex completed (1m10s)")
}

func TestFeedStillRunningAndPrefix(t *testing.T) {
	f := newActivityFeed(runningTurn(), "Dev · agy m high", "[Dev] ")
	f.step(at(1), []provider.Activity{act(provider.ActivityEdit, "Edit", "a.go", 1)}, nil, false)
	if got := f.stillRunning(at(3725)); got != "[Dev] ▶ Dev · agy m high · turn abcdef0123456789abcdef01-1 · still running (1:02:05 · 1 tool use)" {
		t.Fatal(got)
	}
	if got := f.header(); !strings.HasPrefix(got, "[Dev] ▶ ") {
		t.Fatal(got)
	}
	if got := f.line(at(3), "x"); got != "[Dev] 00:03 x" {
		t.Fatal(got)
	}
}

func TestWaitPrefixes(t *testing.T) {
	mk := func(sid string, n int, name string) *watched {
		return &watched{turn: store.Turn{SessionID: sid, TurnNumber: n}, name: name}
	}
	ws := []*watched{mk("aaaaaaaa1111", 1, "Dev"), mk("bbbbbbbb2222", 2, "Dev"), mk("cccccccc3333", 1, "codex")}
	got := waitPrefixes(ws)
	if got[0] != "[Dev aaaaaa-1] " || got[1] != "[Dev bbbbbb-2] " || got[2] != "[codex] " {
		t.Fatalf("%q", got)
	}
	if got := waitPrefixes(ws[:1]); got[0] != "" {
		t.Fatalf("single target prefix %q", got[0])
	}
}

func TestClassifyCommand(t *testing.T) {
	cases := []struct {
		cmd           string
		matched, test bool
	}{
		{"go test ./...", true, true},
		{"go build ./...", true, false},
		{"go vet", true, false},
		{"golangci-lint run", true, false},
		{"npm test", true, true},
		{"npm run test", true, true},
		{"npm run build", true, false},
		{"npm run dev", false, false},
		{"yarn lint", true, false},
		{"tsc --noEmit", true, false},
		{"python -m pytest -x", true, true},
		{"pytest", true, true},
		{"ruff check", true, false},
		{"cargo test", true, true},
		{"cargo fmt", false, false},
		{"make test", true, true},
		{"make lint", true, false},
		{"makefoo", false, false},
		{"./gradlew test", true, true},
		{"mvn package", true, false},
		{"go", false, false},
		{"", false, false},
	}
	for _, tc := range cases {
		m, tt := classifyCommand(tc.cmd)
		if m != tc.matched || tt != tc.test {
			t.Errorf("classifyCommand(%q) = %v,%v want %v,%v", tc.cmd, m, tt, tc.matched, tc.test)
		}
	}
}

func TestFormats(t *testing.T) {
	for d, want := range map[time.Duration]string{
		0: "0s", 45 * time.Second: "45s", 60 * time.Second: "1m", 7 * time.Minute: "7m",
		140 * time.Second: "2m20s", 59*time.Minute + 59*time.Second: "59m59s",
		time.Hour: "1h", 65 * time.Minute: "1h5m", -time.Second: "0s",
	} {
		if got := formatDuration(d); got != want {
			t.Errorf("formatDuration(%v) = %q, want %q", d, got, want)
		}
	}
	f := newFeed()
	for sec, want := range map[int]string{-5: "00:00", 5: "00:05", 125: "02:05", 3599: "59:59", 3600: "1:00:00", 3725: "1:02:05"} {
		if got := f.elapsed(at(sec)); got != want {
			t.Errorf("elapsed(%d) = %q, want %q", sec, got, want)
		}
	}
}

func TestFeedTerminalDrainFlushesPendingFold(t *testing.T) {
	f := newFeed()
	eq(t, f.step(at(1), []provider.Activity{act(provider.ActivityRead, "Read", "a/x.go", 1)}, nil, false), "00:01 explored 1 file (a)")
	// Buffered inside the 15s cap, then the turn ends.
	eq(t, f.step(at(5), []provider.Activity{act(provider.ActivityRead, "Read", "b/y.go", 5), act(provider.ActivitySearch, "Grep", "", 5)}, nil, false))
	eq(t, f.step(at(10), nil, nil, true), "00:05 explored 1 file (b) · 1 search")
}

func TestResolvedTargetsPinTheWatchedTurn(t *testing.T) {
	ws := []*watched{{turn: store.Turn{SessionID: "s1", TurnID: "s1-3"}}}
	got := resolvedTargets(ws)
	if len(got) != 1 || got[0].SessionID != "s1" || got[0].TurnID != "s1-3" {
		t.Fatalf("%+v", got)
	}
}

func TestFeedFailedCommandWithEmptyTarget(t *testing.T) {
	eq(t, newFeed().step(at(2), []provider.Activity{failed(act(provider.ActivityCommand, "Bash", "", 2))}, nil, false), "00:02 ran ✗")
}

func TestFeedAssistantMessages(t *testing.T) {
	f := newFeed()
	f.baseline(at(0), nil, nil)
	// First read emits immediately (lastFold was zero); second read is buffered inside 15s.
	eq(t, f.step(at(2), []provider.Activity{act(provider.ActivityRead, "Read", "a/x.go", 2)}, nil, false), "00:02 explored 1 file (a)")
	eq(t, f.step(at(5), []provider.Activity{act(provider.ActivityRead, "Read", "b/y.go", 5)}, nil, false))
	// Assistant message flushes pending fold first, then prints › <text>.
	eq(t, f.step(at(10), []provider.Activity{act(provider.ActivityMessage, "", "Found the bug.", 10)}, nil, false),
		"00:05 explored 1 file (b)",
		"00:10 › Found the bug.",
	)
	// Heartbeat was reset at at(10): no heartbeat at 129s, heartbeat at 130s.
	eq(t, f.step(at(129), nil, nil, false))
	eq(t, f.step(at(130), nil, nil, false), "02:10 still running · 2 tool uses")

	// Empty ActivityMessage.Target produces no output and does not increment toolUses or other count.
	eq(t, f.step(at(131), []provider.Activity{act(provider.ActivityMessage, "", "", 131)}, nil, true))
	done := runningTurn()
	done.Status, done.DurationMs = store.StatusCompleted, 131000
	if got := f.footer(done); got != "✓ completed in 2m11s · 2 tool uses" {
		t.Fatalf("footer = %q", got)
	}

	// Multi-target prefix is prepended to › <text>, and baseline absorbs prior messages silently.
	pf := newActivityFeed(runningTurn(), "Dev · agy m high", "[Dev] ")
	prior := []provider.Activity{
		act(provider.ActivityRead, "Read", "a.go", 1),
		act(provider.ActivityMessage, "", "Earlier update.", 2),
	}
	eq(t, pf.baseline(at(10), prior, nil), "[Dev] resumed at 00:10 · 1 tool use so far")
	eq(t, pf.step(at(15), []provider.Activity{act(provider.ActivityMessage, "", "Live update.", 15)}, nil, false),
		"[Dev] 00:15 › Live update.")
}
