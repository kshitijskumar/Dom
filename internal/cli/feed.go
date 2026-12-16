package cli

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/kshitijskumar/dom/internal/engine"
	"github.com/kshitijskumar/dom/internal/provider"
	"github.com/kshitijskumar/dom/internal/store"
)

const (
	// foldEvery caps how often a folded summary line is printed.
	foldEvery = 15 * time.Second
	// heartbeatEvery is the silence after which "still running" is printed.
	heartbeatEvery = 2 * time.Minute
)

type childState int

const (
	childNone childState = iota
	childRunning
	childTerminal
)

type testOutcome string

const (
	testNone   testOutcome = ""
	testPassed testOutcome = "passed"
	testFailed testOutcome = "failed"
)

// cmdClass is how a command is classified by its leading words.
type cmdClass struct {
	words []string
	test  bool
}

// cmdClasses is matched in order, so test rows come before their bare build counterparts.
var cmdClasses = func() []cmdClass {
	var out []cmdClass
	add := func(test bool, prefixes ...string) {
		for _, p := range prefixes {
			out = append(out, cmdClass{words: strings.Fields(p), test: test})
		}
	}
	add(true, "go test")
	add(false, "go build", "go vet", "golangci-lint")
	add(true, "npm test", "npm run test", "pnpm test", "pnpm run test", "yarn test", "yarn run test")
	add(false, "npm run build", "npm run lint", "pnpm run build", "pnpm run lint",
		"yarn build", "yarn lint", "yarn run build", "yarn run lint")
	add(false, "npx tsc", "tsc", "npx eslint", "eslint")
	add(true, "pytest", "python -m pytest", "python3 -m pytest")
	add(false, "ruff", "mypy")
	add(true, "cargo test")
	add(false, "cargo build", "cargo check", "cargo clippy")
	add(true, "make test", "./gradlew test", "gradle test", "mvn test")
	add(false, "make", "./gradlew", "gradle", "mvn")
	return out
}()

// classifyCommand reports whether a command is a test, build or lint run, and whether it is a test.
func classifyCommand(cmd string) (matched, test bool) {
	words := strings.Fields(cmd)
	for _, c := range cmdClasses {
		if len(words) < len(c.words) {
			continue
		}
		ok := true
		for i, w := range c.words {
			if words[i] != w {
				ok = false
				break
			}
		}
		if ok {
			return true, c.test
		}
	}
	return false, false
}

// foldState is the routine activity not yet printed.
type foldState struct {
	reads      int
	readDirs   []string
	searches   int
	commands   int
	edits      int
	editPaths  []string
	other      int
	lastAt     time.Time
	hasContent bool
}

// activityFeed turns a turn's activity into low-noise lines. It does no I/O.
type activityFeed struct {
	turnID      string
	identity    string
	prefix      string
	start       time.Time
	running     bool
	toolUses    int
	edited      map[string]bool
	testResult  testOutcome
	fold        foldState
	lastFold    time.Time
	lastPrinted time.Time
	children    map[string]childState
}

func newActivityFeed(t store.Turn, identity, prefix string) *activityFeed {
	return &activityFeed{
		turnID:   t.TurnID,
		identity: identity,
		prefix:   prefix,
		start:    t.StartedAt,
		running:  !t.Status.Terminal(),
		edited:   map[string]bool{},
		children: map[string]childState{},
	}
}

func (f *activityFeed) header() string {
	return fmt.Sprintf("%s▶ %s · turn %s", f.prefix, f.identity, f.turnID)
}

// baseline absorbs existing activity and children silently. If the turn is running and acts is non-empty,
// it returns a single catch-up line.
func (f *activityFeed) baseline(now time.Time, acts []provider.Activity, kids []engine.ChildTurn) []string {
	f.lastPrinted = now
	for _, a := range acts {
		if !a.End && a.Kind != provider.ActivityMessage {
			f.toolUses++
		}
		if a.Kind == provider.ActivityEdit && !a.Failed && a.Target != "" {
			f.edited[a.Target] = true
		}
		if a.Kind == provider.ActivityCommand {
			f.recordTest(a)
		}
	}
	for _, c := range kids {
		f.children[c.Turn.TurnID] = childStateOf(c.Turn)
	}
	if f.running && len(acts) > 0 {
		return []string{fmt.Sprintf("%sresumed at %s · %s", f.prefix, f.elapsed(now), toolUsesText(f.toolUses)+" so far")}
	}
	return nil
}

func childStateOf(t store.Turn) childState {
	if t.Status.Terminal() {
		return childTerminal
	}
	return childRunning
}

// recordTest updates the test result when a is a test command.
func (f *activityFeed) recordTest(a provider.Activity) {
	if matched, test := classifyCommand(a.Target); matched && test {
		if a.Failed {
			f.testResult = testFailed
		} else {
			f.testResult = testPassed
		}
	}
}

// step consumes new activity plus the current children and returns the lines to print now.
// terminal is true for a turn's final drain: no heartbeat is emitted then.
func (f *activityFeed) step(now time.Time, acts []provider.Activity, kids []engine.ChildTurn, terminal bool) []string {
	var lines []string
	emit := func(at time.Time, text string) {
		lines = append(lines, f.line(at, text))
		f.lastPrinted = now
	}
	flush := func() {
		if f.fold.hasContent {
			emit(f.fold.lastAt, f.fold.text())
			f.fold = foldState{}
			f.lastFold = now
		}
	}
	milestone := func(at time.Time, text string) {
		flush()
		emit(at, text)
	}

	for _, a := range acts {
		if !a.End && a.Kind != provider.ActivityMessage {
			f.toolUses++
		}
		switch {
		case a.Kind == provider.ActivityMessage:
			if a.Target != "" {
				milestone(a.At, "› "+a.Target)
			}
		case a.Kind == provider.ActivitySubagent:
			state := "started"
			if a.End {
				state = "finished"
				if a.Failed {
					state = "failed"
				}
			}
			milestone(a.At, joinWords("↳ subagent", a.Target, state))
		case a.Kind == provider.ActivityCommand && isClassified(a.Target):
			f.recordTest(a)
			milestone(a.At, "ran "+a.Target+" "+mark(a.Failed))
		case a.Failed:
			if a.Kind == provider.ActivityCommand {
				milestone(a.At, joinWords("ran", a.Target, "✗"))
			} else {
				milestone(a.At, joinWords(a.Tool, a.Target, "✗"))
			}
		case a.Kind == provider.ActivityEdit && a.Target != "" && !f.edited[a.Target]:
			f.edited[a.Target] = true
			milestone(a.At, "edited "+a.Target)
		default:
			f.fold.add(a)
		}
	}

	for _, c := range kids {
		id := c.Turn.TurnID
		prev := f.children[id]
		cur := childStateOf(c.Turn)
		if prev == childNone {
			milestone(c.Turn.StartedAt, "↳ child "+c.Identity+" started")
		}
		if cur == childTerminal && prev != childTerminal {
			end := now
			if c.Turn.EndedAt != nil {
				end = *c.Turn.EndedAt
			}
			name := c.Label
			if name == "" {
				name = c.Turn.Provider
			}
			milestone(end, fmt.Sprintf("↳ child %s %s (%s)", name, c.Turn.Status, formatDuration(end.Sub(c.Turn.StartedAt))))
		}
		f.children[id] = cur
	}

	if f.fold.hasContent && (terminal || f.lastFold.IsZero() || now.Sub(f.lastFold) >= foldEvery) {
		flush()
	}
	if !terminal && now.Sub(f.lastPrinted) >= heartbeatEvery {
		emit(now, "still running · "+toolUsesText(f.toolUses))
	}
	return lines
}

// footer is the closing line of a terminal turn.
func (f *activityFeed) footer(t store.Turn) string {
	icon := "✗"
	if t.Status == store.StatusCompleted {
		icon = "✓"
	}
	parts := []string{
		fmt.Sprintf("%s%s %s in %s", f.prefix, icon, t.Status, formatDuration(time.Duration(t.DurationMs)*time.Millisecond)),
		toolUsesText(f.toolUses),
	}
	if n := len(f.edited); n > 0 {
		parts = append(parts, fmt.Sprintf("%d %s edited", n, plural(n, "file", "files")))
	}
	if f.testResult != testNone {
		parts = append(parts, "tests "+string(f.testResult))
	}
	if t.FailureReason != "" {
		parts = append(parts, strings.TrimSuffix(fmt.Sprintf("%s: %s", t.FailureReason, t.FailureDetail), ": "))
	}
	return strings.Join(parts, " · ")
}

// stillRunning is the closing line of a target that was still running when the wait ended.
func (f *activityFeed) stillRunning(now time.Time) string {
	return fmt.Sprintf("%s▶ %s · turn %s · still running (%s · %s)", f.prefix, f.identity, f.turnID, f.elapsed(now), toolUsesText(f.toolUses))
}

func (f *activityFeed) line(at time.Time, text string) string {
	return f.prefix + f.elapsed(at) + " " + text
}

// elapsed formats at relative to the turn start as mm:ss, or h:mm:ss from one hour.
func (f *activityFeed) elapsed(at time.Time) string {
	d := at.Sub(f.start)
	if d < 0 {
		d = 0
	}
	secs := int(d.Seconds())
	if secs >= 3600 {
		return fmt.Sprintf("%d:%02d:%02d", secs/3600, secs/60%60, secs%60)
	}
	return fmt.Sprintf("%02d:%02d", secs/60, secs%60)
}

func (s *foldState) add(a provider.Activity) {
	s.hasContent = true
	s.lastAt = a.At
	switch a.Kind {
	case provider.ActivityRead:
		s.reads++
		if d := filepath.Dir(a.Target); a.Target != "" && d != "." && !slices.Contains(s.readDirs, d) {
			s.readDirs = append(s.readDirs, d)
		}
	case provider.ActivitySearch:
		s.searches++
	case provider.ActivityCommand:
		s.commands++
	case provider.ActivityEdit:
		s.edits++
		if a.Target != "" && !slices.Contains(s.editPaths, a.Target) {
			s.editPaths = append(s.editPaths, a.Target)
		}
	default:
		s.other++
	}
}

func (s *foldState) text() string {
	var parts []string
	if s.reads > 0 {
		p := fmt.Sprintf("explored %d %s", s.reads, plural(s.reads, "file", "files"))
		if len(s.readDirs) > 0 {
			dirs := s.readDirs
			if len(dirs) > 2 {
				dirs = dirs[:2]
			}
			p += " (" + strings.Join(dirs, ", ") + ")"
		}
		parts = append(parts, p)
	}
	if s.searches > 0 {
		parts = append(parts, fmt.Sprintf("%d %s", s.searches, plural(s.searches, "search", "searches")))
	}
	if s.commands > 0 {
		parts = append(parts, fmt.Sprintf("ran %d %s", s.commands, plural(s.commands, "command", "commands")))
	}
	if s.edits > 0 {
		more := fmt.Sprintf("%d more %s", s.edits, plural(s.edits, "edit", "edits"))
		if len(s.editPaths) == 1 {
			more = "edited " + s.editPaths[0] + " (+" + more + ")"
		}
		parts = append(parts, more)
	}
	if s.other > 0 {
		parts = append(parts, fmt.Sprintf("%d other tool %s", s.other, plural(s.other, "use", "uses")))
	}
	return strings.Join(parts, " · ")
}

func isClassified(cmd string) bool {
	m, _ := classifyCommand(cmd)
	return m
}

func mark(failed bool) string {
	if failed {
		return "✗"
	}
	return "✓"
}

func toolUsesText(n int) string {
	return fmt.Sprintf("%d tool %s", n, plural(n, "use", "uses"))
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

func joinWords(words ...string) string {
	var out []string
	for _, w := range words {
		if w != "" {
			out = append(out, w)
		}
	}
	return strings.Join(out, " ")
}

// formatDuration renders 45s, 7m, 2m20s, 1h5m.
func formatDuration(d time.Duration) string {
	secs := int(d.Round(time.Second).Seconds())
	if secs < 0 {
		secs = 0
	}
	switch {
	case secs < 60:
		return fmt.Sprintf("%ds", secs)
	case secs < 3600:
		if s := secs % 60; s != 0 {
			return fmt.Sprintf("%dm%ds", secs/60, s)
		}
		return fmt.Sprintf("%dm", secs/60)
	default:
		if m := secs / 60 % 60; m != 0 {
			return fmt.Sprintf("%dh%dm", secs/3600, m)
		}
		return fmt.Sprintf("%dh", secs/3600)
	}
}
