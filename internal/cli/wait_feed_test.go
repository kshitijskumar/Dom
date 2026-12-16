package cli_test

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kshitijskumar/dom/internal/engine"
	"github.com/kshitijskumar/dom/internal/provider"
	"github.com/kshitijskumar/dom/internal/store"
	"github.com/kshitijskumar/dom/internal/testutil"
)

// bgWait runs `domtest wait args...` in the background.
type bgWait struct {
	cmd      *exec.Cmd
	out, err bytes.Buffer
}

func (s *sess) bgWait(args ...string) *bgWait {
	s.t.Helper()
	w := &bgWait{cmd: exec.Command(s.e.Domtest, append([]string{"wait"}, args...)...)}
	w.cmd.Dir = s.e.Cwd
	w.cmd.Stdout, w.cmd.Stderr = &w.out, &w.err
	if err := w.cmd.Start(); err != nil {
		s.t.Fatal(err)
	}
	return w
}

func (w *bgWait) finish(t *testing.T) string {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- w.cmd.Wait() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("dom wait: %v\nstdout:\n%s\nstderr:\n%s", err, w.out.String(), w.err.String())
		}
	case <-time.After(30 * time.Second):
		_ = w.cmd.Process.Kill()
		t.Fatalf("dom wait did not finish:\n%s", w.out.String())
	}
	return w.out.String()
}

// appendActivity writes lines to a turn's activity.jsonl as the runner would.
func appendActivity(t *testing.T, s *sess, turn store.Turn, acts ...provider.Activity) {
	t.Helper()
	path := filepath.Join(s.e.Data, "sessions", turn.SessionID, "turns", "1", "activity.jsonl")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	for _, a := range acts {
		a.At = time.Now()
		b, _ := json.Marshal(a)
		if _, err := f.Write(append(b, '\n')); err != nil {
			t.Fatal(err)
		}
	}
}

func indexes(t *testing.T, out string, parts ...string) {
	t.Helper()
	last := -1
	for _, p := range parts {
		i := strings.Index(out, p)
		if i < 0 || i < last {
			t.Fatalf("%q missing or out of order in:\n%s", p, out)
		}
		last = i
	}
}

func TestWaitLiveFeedOrder(t *testing.T) {
	s := newSess(t)
	r := s.start("", script{SleepMs: 3500, Final: "the-response", Out: nil})
	w := s.bgWait(r.Turn.TurnID)
	time.Sleep(400 * time.Millisecond)
	appendActivity(t, s, r.Turn,
		provider.Activity{Kind: provider.ActivityEdit, Tool: "Edit", Target: "internal/a.go"},
		provider.Activity{Kind: provider.ActivityCommand, Tool: "Bash", Target: "go test ./...", Failed: true},
	)
	out := w.finish(t)
	indexes(t, out, "▶ fake fake-model-fast medium", "· turn "+r.Turn.TurnID, "edited internal/a.go", "ran go test ./... ✗", "✓ completed in", "2 tool uses", "1 file edited", "tests failed")
	if !strings.HasSuffix(out, "\nthe-response\n") {
		t.Fatalf("response not last:\n%s", out)
	}
	if strings.Contains(out, "tests passed") {
		t.Fatalf("unexpected test result:\n%s", out)
	}
}

func TestWaitCatchUpFromRealRunner(t *testing.T) {
	s := newSess(t)
	lines := []string{
		`{"type":"activity","activity":{"kind":"read","tool":"Read","target":"a.go"}}`,
		`{"type":"activity","activity":{"kind":"read","tool":"Read","target":"b.go"}}`,
	}
	r := s.start("", script{Out: lines, SleepMs: 2500, Final: "done"})
	// Wait until the runner has written both lines.
	deadline := time.Now().Add(10 * time.Second)
	for {
		acts, _, _ := s.e.Engine.ReadActivity(r.Turn, 0)
		if len(acts) == 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("runner never wrote activity")
		}
		time.Sleep(20 * time.Millisecond)
	}
	out := s.domtest("wait", r.Turn.TurnID).expect(t, 0).out
	indexes(t, out, "▶ ", "resumed at ", "· 2 tool uses so far", "✓ completed")
	if strings.Contains(out, "explored") {
		t.Fatalf("activity was replayed:\n%s", out)
	}
}

func TestWaitCompletedBeforeStartHasNoHeartbeat(t *testing.T) {
	s := newSess(t)
	done := s.done("", script{Final: "early"})
	slow := s.start("", script{SleepMs: 2500, Final: "late"})
	out := s.domtest("wait", done.Turn.TurnID, slow.Turn.TurnID).expect(t, 0).out
	if strings.Contains(out, "still running") {
		t.Fatalf("heartbeat printed:\n%s", out)
	}
	indexes(t, out, "early")
	indexes(t, out, "late")
	if strings.Count(out, "✓ completed") != 2 || strings.Count(out, "▶ ") != 2 {
		t.Fatalf("expected two headers and footers:\n%s", out)
	}
}

func TestWaitJSONHasIdentityAndNoFeed(t *testing.T) {
	s := newSess(t)
	r, err := s.e.Engine.StartSession(context.Background(), engine.StartRequest{
		Prompt: script{Final: "j"}.JSON(), Cwd: s.e.Cwd, Model: "fake-fast", Label: "Dev",
	})
	if err != nil {
		t.Fatal(err)
	}
	s.wait(r.Session.ID, r.Turn.TurnID)
	out := s.domtest("wait", "--json", r.Turn.TurnID).expect(t, 0).out
	if strings.Contains(out, "▶") || strings.Contains(out, "tool uses") {
		t.Fatalf("live lines in JSON output:\n%s", out)
	}
	var rows []struct {
		Label    string `json:"label"`
		Identity string `json:"identity"`
	}
	if err := json.Unmarshal([]byte(out), &rows); err != nil || len(rows) != 1 {
		t.Fatalf("%v\n%s", err, out)
	}
	if rows[0].Label != "Dev" || rows[0].Identity != "Dev · fake fake-model-fast medium" {
		t.Fatalf("%+v", rows[0])
	}
}

func TestWaitShowsChildTurns(t *testing.T) {
	s := newSess(t)
	parent := s.start("", script{SleepMs: 20000, Final: "parent"})
	w := s.bgWait(parent.Turn.TurnID)
	time.Sleep(500 * time.Millisecond)

	nested := s.e.NewEngine(testutil.Options{Caller: map[string]string{
		"DOM_DEPTH": "1", "DOM_PARENT_SESSION_ID": parent.Session.ID, "DOM_MAX_CHILD_PERMISSION": "read-only",
	}})
	child, err := nested.StartSession(context.Background(), engine.StartRequest{
		Prompt: script{SleepMs: 1500, Final: "kid"}.JSON(), Cwd: s.e.Cwd, Model: "fake-fast", Label: "Reviewer",
	})
	if err != nil {
		t.Fatal(err)
	}
	s.wait(child.Session.ID, child.Turn.TurnID)
	time.Sleep(1500 * time.Millisecond) // let a poll see the finished child
	if _, err := s.e.Engine.CancelTurn(context.Background(), engine.CancelRequest{SessionID: parent.Session.ID, NoCascade: true}); err != nil {
		t.Fatal(err)
	}
	out := w.finish(t)
	indexes(t, out, "▶ ", "↳ child Reviewer · fake fake-model-fast medium started", "↳ child Reviewer completed (", "✗ cancelled")
}

func TestWaitLiveAssistantMilestones(t *testing.T) {
	s := newSess(t)
	r := s.start("", script{SleepMs: 3500, Final: "final-answer"})
	w := s.bgWait(r.Turn.TurnID)
	time.Sleep(400 * time.Millisecond)
	appendActivity(t, s, r.Turn,
		provider.Activity{Kind: provider.ActivityRead, Tool: "Read", Target: "a/one.go"},
		provider.Activity{Kind: provider.ActivityRead, Tool: "Read", Target: "b/two.go"},
		provider.Activity{Kind: provider.ActivitySearch, Tool: "Grep"},
		provider.Activity{Kind: provider.ActivityMessage, Target: "Found root cause."},
	)
	out := w.finish(t)
	indexes(t, out,
		"▶ fake fake-model-fast medium",
		"explored 2 files (a, b) · 1 search",
		"› Found root cause.",
		"✓ completed in",
		"3 tool uses",
	)
	if !strings.HasSuffix(out, "\nfinal-answer\n") {
		t.Fatalf("final-answer not last:\n%s", out)
	}
}

func TestWaitReattachAbsorbsAssistantMessagesAndDropsBlank(t *testing.T) {
	s := newSess(t)
	lines := []string{
		`{"type":"activity","activity":{"kind":"message","target":"Earlier milestone"}}`,
		`{"type":"activity","activity":{"kind":"message","target":"` + "```go\\nfunc x() {}\\n```" + `"}}`,
		`{"type":"activity","activity":{"kind":"read","tool":"Read","target":"a.go"}}`,
	}
	r := s.start("", script{Out: lines, SleepMs: 2500, Final: "done"})
	deadline := time.Now().Add(10 * time.Second)
	for {
		acts, _, _ := s.e.Engine.ReadActivity(r.Turn, 0)
		if len(acts) == 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("runner never wrote expected 2 activity events")
		}
		time.Sleep(20 * time.Millisecond)
	}
	out := s.domtest("wait", r.Turn.TurnID).expect(t, 0).out
	indexes(t, out, "▶ ", "resumed at ", "· 1 tool use so far", "✓ completed")
	if strings.Contains(out, "› ") {
		t.Fatalf("assistant message replayed on reattach:\n%s", out)
	}
}

func TestWaitMultiTargetAssistantMilestones(t *testing.T) {
	s := newSess(t)
	r1, err := s.e.Engine.StartSession(context.Background(), engine.StartRequest{
		Prompt: script{SleepMs: 3500, Final: "one"}.JSON(), Cwd: s.e.Cwd, Model: "fake-fast", Label: "Alpha",
	})
	if err != nil {
		t.Fatal(err)
	}
	r2, err := s.e.Engine.StartSession(context.Background(), engine.StartRequest{
		Prompt: script{SleepMs: 3500, Final: "two"}.JSON(), Cwd: s.e.Cwd, Model: "fake-fast", Label: "Beta",
	})
	if err != nil {
		t.Fatal(err)
	}
	w := s.bgWait(r1.Turn.TurnID, r2.Turn.TurnID)
	time.Sleep(400 * time.Millisecond)
	appendActivity(t, s, r1.Turn, provider.Activity{Kind: provider.ActivityMessage, Target: "Alpha progress"})
	out := w.finish(t)
	indexes(t, out, "[Alpha] ", "› Alpha progress", "[Alpha] ✓ completed", "[Beta] ✓ completed")
}
