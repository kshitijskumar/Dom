package mcpserver_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/kshitijskumar/dom/internal/adapters/testdata/mockcli/wire"
	"github.com/kshitijskumar/dom/internal/errs"
	"github.com/kshitijskumar/dom/internal/mcpserver"
	"github.com/kshitijskumar/dom/internal/policy"
	"github.com/kshitijskumar/dom/internal/provider"
	"github.com/kshitijskumar/dom/internal/store"
	"github.com/kshitijskumar/dom/internal/testutil"
	"github.com/kshitijskumar/dom/internal/testutil/fakeprovider"
)

func TestMain(m *testing.M) {
	code := m.Run()
	testutil.Cleanup()
	os.Exit(code)
}

type sc = fakeprovider.Script

type mcpEnv struct {
	t       *testing.T
	root    string
	cwd     string
	bin     string
	session *mcp.ClientSession
	stderr  *bytes.Buffer
}

func newFakeMCPEnv(t *testing.T, extraConfig string, envExtra ...string) *mcpEnv {
	t.Helper()
	bin := testutil.BuildDomtest(t)
	root, cwd := testutil.IsolateXDG(t)
	testutil.WriteProviderConfig(t, root, extraConfig, map[string]string{"fake": bin})
	return connectMCP(t, bin, root, cwd, envExtra...)
}

func newRealDomMCPEnv(t *testing.T, extraConfig string, envExtra ...string) *mcpEnv {
	t.Helper()
	domBin := testutil.BuildBinary(t, "dom", "github.com/kshitijskumar/dom/cmd/dom")
	mockBin := testutil.BuildBinary(t, "mockcli", "github.com/kshitijskumar/dom/internal/adapters/testdata/mockcli")
	root, cwd := testutil.IsolateXDG(t)

	binDir := filepath.Join(root, "bins")
	if err := os.MkdirAll(binDir, 0o700); err != nil {
		t.Fatal(err)
	}
	bins := map[string]string{}
	for _, name := range []string{"claude", "agy", "codex"} {
		dst := filepath.Join(binDir, name)
		data, err := os.ReadFile(mockBin)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dst, data, 0o755); err != nil {
			t.Fatal(err)
		}
		bins[name] = dst
	}
	testutil.WriteProviderConfig(t, root, extraConfig, bins)
	return connectMCP(t, domBin, root, cwd, envExtra...)
}

func connectMCP(t *testing.T, bin, root, cwd string, envExtra ...string) *mcpEnv {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)

	cmd := exec.Command(bin, "mcp")
	cmd.Dir = cwd
	cmd.Env = append(os.Environ(), envExtra...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr

	client := mcp.NewClient(&mcp.Implementation{Name: "dom-test-client", Version: "0.1.0"}, nil)
	session, err := client.Connect(ctx, &mcp.CommandTransport{Command: cmd}, nil)
	if err != nil {
		t.Fatalf("connect %s mcp: %v (stderr: %s)", bin, err, stderr.String())
	}
	t.Cleanup(func() {
		_ = session.Close()
	})
	return &mcpEnv{
		t:       t,
		root:    root,
		cwd:     cwd,
		bin:     bin,
		session: session,
		stderr:  &stderr,
	}
}

func (e *mcpEnv) dir(name string) string {
	e.t.Helper()
	p := filepath.Join(e.root, name)
	if err := os.MkdirAll(p, 0o700); err != nil {
		e.t.Fatal(err)
	}
	real, err := filepath.EvalSymlinks(p)
	if err != nil {
		e.t.Fatal(err)
	}
	return real
}

func callTool(t *testing.T, session *mcp.ClientSession, name string, args map[string]any) *mcp.CallToolResult {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      name,
		Arguments: args,
	})
	if err != nil {
		t.Fatalf("CallTool(%s): %v", name, err)
	}
	return res
}

func decodeText[T any](t *testing.T, res *mcp.CallToolResult) T {
	t.Helper()
	if len(res.Content) == 0 {
		t.Fatalf("empty Content in CallToolResult")
	}
	tc, ok := res.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("expected TextContent, got %T", res.Content[0])
	}
	var out T
	if err := json.Unmarshal([]byte(tc.Text), &out); err != nil {
		t.Fatalf("unmarshal %T from %q: %v", out, tc.Text, err)
	}
	return out
}

func waitFile(t *testing.T, path string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(path); err == nil {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("file %s never appeared", path)
}

// 1. Initialization & schema advertisement.
func TestInitAndToolSchemas(t *testing.T) {
	env := newFakeMCPEnv(t, "")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	initRes := env.session.InitializeResult()
	if initRes == nil {
		t.Fatal("InitializeResult is nil")
	}
	if !strings.Contains(initRes.Instructions, "Claude Code") || !strings.Contains(initRes.Instructions, "Antigravity") {
		t.Fatalf("server Instructions missing routing guidance: %q", initRes.Instructions)
	}
	for _, phrase := range []string{"never notifies", "keep calling wait_turn", "before you end your turn"} {
		if !strings.Contains(initRes.Instructions, phrase) {
			t.Fatalf("server Instructions lack %q: %q", phrase, initRes.Instructions)
		}
	}
	domPath := expectedDomPath(t, env)
	if !filepath.IsAbs(domPath) || !strings.Contains(initRes.Instructions, domPath+" wait ") {
		t.Fatalf("server Instructions lack absolute dom wait command (%q): %q", domPath, initRes.Instructions)
	}

	listed, err := env.session.ListTools(ctx, &mcp.ListToolsParams{})
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	gotNames := make([]string, 0, len(listed.Tools))
	byName := map[string]*mcp.Tool{}
	for _, tool := range listed.Tools {
		gotNames = append(gotNames, tool.Name)
		byName[tool.Name] = tool
	}
	slices.Sort(gotNames)
	wantNames := []string{"cancel_turn", "continue_session", "get_session", "list_models", "list_sessions", "start_session", "wait_turn"}
	if !slices.Equal(gotNames, wantNames) {
		t.Fatalf("tools = %v, want %v", gotNames, wantNames)
	}

	startTool := byName["start_session"]
	if !strings.Contains(startTool.Description, "Claude Code") || !strings.Contains(startTool.Description, "Antigravity") {
		t.Fatalf("start_session description missing routing guidance: %q", startTool.Description)
	}
	if !strings.Contains(startTool.Description, "list_models") || !strings.Contains(startTool.Description, "provider:model") {
		t.Fatalf("start_session description missing list_models/provider:model guidance: %q", startTool.Description)
	}

	// Verify InputSchema required fields and clean scalar types for pointer fields (no ["null", "integer"]).
	type rawSchema struct {
		Type       string `json:"type"`
		Required   []string `json:"required"`
		Properties map[string]struct {
			Type any `json:"type"`
		} `json:"properties"`
	}
	checkSchema := func(toolName string, wantReq []string, scalarProps map[string]string) {
		t.Helper()
		b, err := json.Marshal(byName[toolName].InputSchema)
		if err != nil {
			t.Fatalf("marshal %s schema: %v", toolName, err)
		}
		var s rawSchema
		if err := json.Unmarshal(b, &s); err != nil {
			t.Fatalf("unmarshal %s schema: %v", toolName, err)
		}
		req := append([]string(nil), s.Required...)
		slices.Sort(req)
		slices.Sort(wantReq)
		if !slices.Equal(req, wantReq) {
			t.Errorf("%s required = %v, want %v", toolName, req, wantReq)
		}
		for prop, wantType := range scalarProps {
			p, ok := s.Properties[prop]
			if !ok {
				t.Errorf("%s missing property %q", toolName, prop)
				continue
			}
			gotType, ok := p.Type.(string)
			if !ok || gotType != wantType {
				t.Errorf("%s.%s type = %#v, want scalar string %q", toolName, prop, p.Type, wantType)
			}
		}
	}

	checkSchema("start_session", []string{"model", "prompt"}, map[string]string{
		"wait_seconds":     "integer",
		"timeout_seconds":  "integer",
		"allow_delegation": "boolean",
		"caller_harness":   "string",
	})
	checkSchema("continue_session", []string{"prompt", "session_id"}, map[string]string{
		"wait_seconds":    "integer",
		"timeout_seconds": "integer",
	})
	checkSchema("wait_turn", nil, map[string]string{
		"wait_seconds": "integer",
	})
	checkSchema("cancel_turn", nil, map[string]string{
		"cascade": "boolean",
	})
	checkSchema("list_sessions", nil, map[string]string{
		"limit": "integer",
	})
	checkSchema("get_session", []string{"session_id"}, map[string]string{
		"turn_number": "integer",
		"offset":      "integer",
		"max_bytes":   "integer",
	})
	checkSchema("list_models", nil, map[string]string{
		"refresh": "boolean",
	})
}

// 2. Fast turn (start_session sync path).
func TestFastTurnSync(t *testing.T) {
	env := newFakeMCPEnv(t, "")
	stats := &provider.Stats{InputTokens: 120, OutputTokens: 45, CostUSD: 0.0025}
	res := callTool(t, env.session, "start_session", map[string]any{
		"prompt": sc{Final: "hello from fast turn", Stats: stats}.JSON(),
		"model":  "fake-fast",
		"effort": "high",
		"label":  "fast-check",
	})
	if res.IsError {
		t.Fatalf("unexpected error: %+v", res.Content)
	}
	if res.StructuredContent == nil {
		t.Fatal("expected StructuredContent to be populated")
	}
	tr := decodeText[mcpserver.TurnResponse](t, res)
	if tr.Status != store.StatusCompleted {
		t.Fatalf("status = %s, want completed", tr.Status)
	}
	if tr.Content != "hello from fast turn" {
		t.Fatalf("content = %q, want %q", tr.Content, "hello from fast turn")
	}
	if tr.Provider != fakeprovider.Name || tr.EffectiveModel != "fake-model-fast" || tr.EffectiveEffort != policy.EffortHigh {
		t.Fatalf("unexpected model/effort metadata: %+v", tr)
	}
	if tr.Permissions != policy.ReadOnly || tr.MaxChildPermission != policy.ReadOnly || tr.Depth != 1 {
		t.Fatalf("unexpected policy metadata: %+v", tr)
	}
	if tr.Cwd != env.cwd {
		t.Fatalf("cwd = %q, want %q", tr.Cwd, env.cwd)
	}
	if tr.TranscriptPath == "" {
		t.Fatal("transcript_path is empty")
	}
	if tr.RunningHint != "" {
		t.Fatalf("completed turn carries running_hint %q", tr.RunningHint)
	}
	if tr.Stats == nil || tr.Stats.InputTokens != 120 || tr.Stats.OutputTokens != 45 {
		t.Fatalf("stats = %+v, want %+v", tr.Stats, stats)
	}
}

// 3. Slow turn & wait_seconds: 0 fan-out & wait_seconds validation.
func TestSlowTurnAndAsyncFanOut(t *testing.T) {
	env := newFakeMCPEnv(t, "")

	// Negative wait_seconds rejected.
	negRes := callTool(t, env.session, "start_session", map[string]any{
		"prompt":       sc{Final: "no"}.JSON(),
		"model":        "fake-fast",
		"wait_seconds": -1,
	})
	if !negRes.IsError {
		t.Fatal("expected negative wait_seconds to fail")
	}
	ep := decodeText[mcpserver.ErrorPayload](t, negRes)
	if ep.Code != errs.CodeInvalidRequest {
		t.Fatalf("code = %s, want invalid_request", ep.Code)
	}

	// Slow turn with wait_seconds=2 returns running + progress + elapsed duration_ms.
	ready := filepath.Join(env.root, "slow-ready")
	res := callTool(t, env.session, "start_session", map[string]any{
		"prompt":       sc{Ready: ready, Progress: "working on step 2", SleepMs: 3500, Final: "done slow"}.JSON(),
		"model":        "fake-fast",
		"wait_seconds": 2,
	})
	if res.IsError {
		t.Fatalf("unexpected error: %+v", res.Content)
	}
	tr := decodeText[mcpserver.TurnResponse](t, res)
	if tr.Status != store.StatusRunning {
		t.Fatalf("status = %s, want running", tr.Status)
	}
	if tr.Progress != "working on step 2" {
		t.Fatalf("progress = %q, want %q", tr.Progress, "working on step 2")
	}
	if tr.DurationMs <= 0 {
		t.Fatalf("duration_ms = %d, want > 0", tr.DurationMs)
	}
	domPath := expectedDomPath(t, env)
	checkRunningHint := func(where string, hint string) {
		t.Helper()
		if !filepath.IsAbs(domPath) || !strings.Contains(hint, domPath+" wait "+tr.TurnID) ||
			!strings.Contains(hint, "interactive session") || !strings.Contains(hint, "print/non-interactive mode") ||
			!strings.Contains(hint, tr.TurnID) || !strings.Contains(hint, "wait_turn") || !strings.Contains(hint, "will not notify") {
			t.Fatalf("%s running_hint = %q", where, hint)
		}
	}
	checkRunningHint("start_session", tr.RunningHint)
	gs := decodeText[mcpserver.GetSessionResponse](t, callTool(t, env.session, "get_session", map[string]any{"session_id": tr.SessionID}))
	if gs.Turn == nil {
		t.Fatalf("get_session returned no turn: %+v", gs)
	}
	checkRunningHint("get_session", gs.Turn.RunningHint)

	// wait_turn with wait_seconds=0 clamps up to 1s floor (does not busy-return in <200ms).
	t0 := time.Now()
	wFloor := callTool(t, env.session, "wait_turn", map[string]any{
		"turn_id":      tr.TurnID,
		"wait_seconds": 0,
	})
	elapsed := time.Since(t0)
	if wFloor.IsError {
		t.Fatalf("wait_turn error: %+v", wFloor.Content)
	}
	wtr := decodeText[mcpserver.TurnResponse](t, wFloor)
	if wtr.Status == store.StatusRunning && elapsed < 700*time.Millisecond {
		t.Fatalf("wait_turn(wait_seconds=0) returned running too fast (%v); expected 1s floor", elapsed)
	}
	if wtr.Status == store.StatusRunning {
		checkRunningHint("wait_turn", wtr.RunningHint)
	}

	// Wait until completed (also tests wait_seconds > 50 clamping without error).
	wDone := callTool(t, env.session, "wait_turn", map[string]any{
		"turn_id":      tr.TurnID,
		"wait_seconds": 999,
	})
	if wDone.IsError {
		t.Fatalf("wait_turn done error: %+v", wDone.Content)
	}
	doneTR := decodeText[mcpserver.TurnResponse](t, wDone)
	if doneTR.Status != store.StatusCompleted || doneTR.Content != "done slow" || doneTR.RunningHint != "" {
		t.Fatalf("done turn = %+v", doneTR)
	}

	// Parallel fan-out with wait_seconds: 0.
	startAsync := time.Now()
	r1 := callTool(t, env.session, "start_session", map[string]any{
		"prompt":       sc{SleepMs: 400, Final: "fan-1"}.JSON(),
		"model":        "fake-fast",
		"wait_seconds": 0,
	})
	r2 := callTool(t, env.session, "start_session", map[string]any{
		"prompt":       sc{SleepMs: 400, Final: "fan-2"}.JSON(),
		"model":        "fake-fast",
		"wait_seconds": 0,
	})
	if time.Since(startAsync) > 2*time.Second {
		t.Fatalf("wait_seconds: 0 took too long: %v", time.Since(startAsync))
	}
	t1 := decodeText[mcpserver.TurnResponse](t, r1)
	t2 := decodeText[mcpserver.TurnResponse](t, r2)
	if t1.Status != store.StatusRunning || t2.Status != store.StatusRunning {
		t.Fatalf("expected running handles, got %s and %s", t1.Status, t2.Status)
	}

	// Concurrent wait_turn on both handles.
	var wg sync.WaitGroup
	var out1, out2 mcpserver.TurnResponse
	wg.Add(2)
	go func() {
		defer wg.Done()
		w := callTool(t, env.session, "wait_turn", map[string]any{"session_id": t1.SessionID, "wait_seconds": 10})
		out1 = decodeText[mcpserver.TurnResponse](t, w)
	}()
	go func() {
		defer wg.Done()
		w := callTool(t, env.session, "wait_turn", map[string]any{"session_id": t2.SessionID, "wait_seconds": 10})
		out2 = decodeText[mcpserver.TurnResponse](t, w)
	}()
	wg.Wait()
	if out1.Status != store.StatusCompleted || out1.Content != "fan-1" {
		t.Fatalf("fan-1 = %+v", out1)
	}
	if out2.Status != store.StatusCompleted || out2.Content != "fan-2" {
		t.Fatalf("fan-2 = %+v", out2)
	}
}

// 4. Multi-turn continue_session & broken resume.
func TestContinueSessionAndBrokenResume(t *testing.T) {
	env := newFakeMCPEnv(t, "")
	rec := filepath.Join(env.root, "invocations.jsonl")

	r1 := callTool(t, env.session, "start_session", map[string]any{
		"prompt": sc{Final: "turn 1", Record: rec}.JSON(),
		"model":  "fake-fast",
		"effort": "low",
	})
	t1 := decodeText[mcpserver.TurnResponse](t, r1)
	if t1.Status != store.StatusCompleted || t1.TurnNumber != 1 {
		t.Fatalf("turn 1 = %+v", t1)
	}

	// Turn 2 with effort and permissions overrides.
	r2 := callTool(t, env.session, "continue_session", map[string]any{
		"session_id":  t1.SessionID,
		"prompt":      sc{Final: "turn 2", Record: rec}.JSON(),
		"effort":      "high",
		"permissions": "workspace-write",
	})
	if r2.IsError {
		t.Fatalf("turn 2 error: %+v", r2.Content)
	}
	t2 := decodeText[mcpserver.TurnResponse](t, r2)
	if t2.Status != store.StatusCompleted || t2.TurnNumber != 2 {
		t.Fatalf("turn 2 = %+v", t2)
	}
	if t2.EffectiveEffort != policy.EffortHigh || t2.Permissions != policy.WorkspaceWrite {
		t.Fatalf("turn 2 overrides not applied: effort=%s perms=%s", t2.EffectiveEffort, t2.Permissions)
	}

	// Turn 3 with per-turn timeout_seconds override causing timed_out.
	r3 := callTool(t, env.session, "continue_session", map[string]any{
		"session_id":      t1.SessionID,
		"prompt":          sc{SleepMs: 5000, Final: "late"}.JSON(),
		"timeout_seconds": 1,
		"wait_seconds":    10,
	})
	if !r3.IsError {
		t.Fatal("expected timed_out turn to return isError: true")
	}
	t3 := decodeText[mcpserver.TurnResponse](t, r3)
	if t3.Status != store.StatusTimedOut || t3.RemediationHint == "" {
		t.Fatalf("turn 3 = %+v", t3)
	}

	// Turn 4: broken resume -> isError: true with full TurnResponse metadata and StructuredContent.
	r4 := callTool(t, env.session, "continue_session", map[string]any{
		"session_id": t1.SessionID,
		"prompt":     sc{BreakResume: true}.JSON(),
	})
	if !r4.IsError {
		t.Fatal("expected broken resume to return isError: true")
	}
	if r4.StructuredContent == nil {
		t.Fatal("expected StructuredContent to be preserved when isError: true")
	}
	t4 := decodeText[mcpserver.TurnResponse](t, r4)
	if t4.Status != store.StatusFailed || t4.FailureReason != errs.ReasonResumeBroken {
		t.Fatalf("turn 4 = %+v", t4)
	}
	if t4.SessionID != t1.SessionID || t4.TurnNumber != 4 || t4.RemediationHint == "" {
		t.Fatalf("turn 4 missing metadata/hint: %+v", t4)
	}
}

// 5. Large UTF-8 output capping & lossless pagination.
func TestLargeUTF8OutputPagination(t *testing.T) {
	env := newFakeMCPEnv(t, "")

	// Construct > 32 KB output with 3-byte CJK and 4-byte emoji placed right across the 32768 byte boundary.
	prefix := strings.Repeat("a", 32765)
	middle := "中🚀é日本語テスト🎉"
	suffix := strings.Repeat("xyz0123456789\n", 300)
	fullText := prefix + middle + suffix

	r := callTool(t, env.session, "start_session", map[string]any{
		"prompt": sc{Final: fullText}.JSON(),
		"model":  "fake-fast",
	})
	if r.IsError {
		t.Fatalf("unexpected error: %+v", r.Content)
	}
	tr := decodeText[mcpserver.TurnResponse](t, r)
	if !tr.Truncated {
		t.Fatalf("expected truncated=true for %d-byte output", len(fullText))
	}
	if tr.TotalBytes != int64(len(fullText)) {
		t.Fatalf("total_bytes = %d, want %d", tr.TotalBytes, len(fullText))
	}
	if !utf8.ValidString(tr.Content) {
		t.Fatal("inline truncated content is not valid UTF-8")
	}
	if tr.TruncationHint == "" || !strings.Contains(tr.TruncationHint, "get_session") {
		t.Fatalf("truncation_hint = %q, want get_session guidance", tr.TruncationHint)
	}

	// Reassemble byte-for-byte via paginated get_session starting from offset 0 with a smaller max_bytes
	// to test multi-page pagination and verify Turn does not duplicate content.
	var reassembled strings.Builder
	var offset int64
	pages := 0
	for {
		gr := callTool(t, env.session, "get_session", map[string]any{
			"session_id":  tr.SessionID,
			"turn_number": 1,
			"offset":      offset,
			"max_bytes":   10000,
		})
		if gr.IsError {
			t.Fatalf("get_session error at offset %d: %+v", offset, gr.Content)
		}
		gs := decodeText[mcpserver.GetSessionResponse](t, gr)
		if !utf8.ValidString(gs.Content) {
			t.Fatalf("page %d at offset %d is not valid UTF-8", pages, offset)
		}
		if gs.Turn == nil || gs.Turn.Content != "" {
			t.Fatalf("expected gs.Turn metadata without duplicated content, got %+v", gs.Turn)
		}
		reassembled.WriteString(gs.Content)
		pages++
		if !gs.Truncated {
			break
		}
		if gs.NextOffset <= offset {
			t.Fatalf("no forward progress at offset %d", offset)
		}
		offset = gs.NextOffset
	}
	if pages < 4 {
		t.Fatalf("expected multiple pages, got %d", pages)
	}
	if reassembled.String() != fullText {
		t.Fatalf("reassembled len=%d differs from original len=%d", reassembled.Len(), len(fullText))
	}
}

// 6. Client disconnect resilience.
func TestClientDisconnectResilience(t *testing.T) {
	bin := testutil.BuildDomtest(t)
	root, cwd := testutil.IsolateXDG(t)
	testutil.WriteProviderConfig(t, root, "", map[string]string{"fake": bin})

	ready := filepath.Join(root, "disconnect-ready")
	env1 := connectMCP(t, bin, root, cwd)
	r := callTool(t, env1.session, "start_session", map[string]any{
		"prompt":       sc{Ready: ready, SleepMs: 1200, Final: "survived disconnect"}.JSON(),
		"model":        "fake-fast",
		"label":        "disconnect-test",
		"wait_seconds": 0,
	})
	tr := decodeText[mcpserver.TurnResponse](t, r)
	waitFile(t, ready)

	// Close client 1's stdio connection mid-turn.
	if err := env1.session.Close(); err != nil {
		t.Fatalf("close client 1: %v", err)
	}

	// Connect client 2 and retrieve the completed result.
	env2 := connectMCP(t, bin, root, cwd)
	lr := callTool(t, env2.session, "list_sessions", map[string]any{"label": "disconnect-test"})
	ls := decodeText[mcpserver.ListSessionsResponse](t, lr)
	if len(ls.Sessions) != 1 || ls.Sessions[0].SessionID != tr.SessionID {
		t.Fatalf("list_sessions after reconnect = %+v", ls)
	}

	wr := callTool(t, env2.session, "wait_turn", map[string]any{"session_id": tr.SessionID, "wait_seconds": 10})
	wtr := decodeText[mcpserver.TurnResponse](t, wr)
	if wtr.Status != store.StatusCompleted || wtr.Content != "survived disconnect" {
		t.Fatalf("wait_turn after reconnect = %+v", wtr)
	}

	gr := callTool(t, env2.session, "get_session", map[string]any{"session_id": tr.SessionID})
	gs := decodeText[mcpserver.GetSessionResponse](t, gr)
	if gs.Content != "survived disconnect" {
		t.Fatalf("get_session content = %q", gs.Content)
	}
}

// 7. 3-hop nested delegation over MCP stdio & cascading cancel_turn.
func TestNestedDelegationAndCascadingCancel(t *testing.T) {
	env := newFakeMCPEnv(t, "")

	// Depth 0 -> 1 -> 2 -> 3 succeeds, depth 3 trying to spawn depth 4 is rejected with depth_exceeded.
	d4 := sc{Final: "unreachable"}.JSON()
	d3 := sc{Delegate: &fakeprovider.Delegate{Prompt: d4, Cwd: env.cwd, Model: "fake-fast", ViaMCP: true}}.JSON()
	d2 := sc{Delegate: &fakeprovider.Delegate{Prompt: d3, Cwd: env.cwd, Model: "fake-fast", ViaMCP: true}}.JSON()
	d1 := sc{Delegate: &fakeprovider.Delegate{Prompt: d2, Cwd: env.cwd, Model: "fake-fast", ViaMCP: true}}.JSON()

	r := callTool(t, env.session, "start_session", map[string]any{
		"prompt":       d1,
		"model":        "fake-fast",
		"wait_seconds": 25,
	})
	if r.IsError {
		t.Fatalf("nested delegation error: %+v", r.Content)
	}
	tr := decodeText[mcpserver.TurnResponse](t, r)
	if tr.Status != store.StatusCompleted {
		t.Fatalf("status = %s", tr.Status)
	}
	if tr.Content != "OK:OK:ERR:depth_exceeded" {
		t.Fatalf("nested result = %q, want %q", tr.Content, "OK:OK:ERR:depth_exceeded")
	}

	// Permission ceiling enforced server-side over MCP stdio.
	childWrite := sc{Final: "should-not-run"}.JSON()
	parentRO := sc{Delegate: &fakeprovider.Delegate{
		Prompt:      childWrite,
		Cwd:         env.cwd,
		Model:       "fake-fast",
		Permissions: policy.WorkspaceWrite,
		ViaMCP:      true,
	}}.JSON()
	rc := callTool(t, env.session, "start_session", map[string]any{
		"prompt":               parentRO,
		"model":                "fake-fast",
		"permissions":          "read-only",
		"max_child_permission": "read-only",
	})
	ct := decodeText[mcpserver.TurnResponse](t, rc)
	if ct.Content != "ERR:above_ceiling" {
		t.Fatalf("ceiling check = %q, want ERR:above_ceiling", ct.Content)
	}

	// Cascading cancel_turn (default cascade: true) cancels parent and running child.
	childReady := filepath.Join(env.root, "cascade-child-ready")
	childScript := sc{Ready: childReady, SleepMs: 30000, Final: "child"}.JSON()
	parentScript := sc{
		SleepMs: 30000,
		Delegate: &fakeprovider.Delegate{
			Prompt: childScript,
			Cwd:    env.cwd,
			Model:  "fake-fast",
			Async:  true,
			ViaMCP: true,
		},
	}.JSON()
	rp := callTool(t, env.session, "start_session", map[string]any{
		"prompt":       parentScript,
		"model":        "fake-fast",
		"wait_seconds": 0,
	})
	pt := decodeText[mcpserver.TurnResponse](t, rp)
	waitFile(t, childReady)

	cr := callTool(t, env.session, "cancel_turn", map[string]any{
		"session_id": pt.SessionID,
	})
	if cr.IsError {
		t.Fatalf("cancel_turn error: %+v", cr.Content)
	}
	cancelResp := decodeText[mcpserver.CancelTurnResponse](t, cr)
	if cancelResp.Turn.Status != store.StatusCancelled {
		t.Fatalf("parent status = %s, want cancelled", cancelResp.Turn.Status)
	}
	if len(cancelResp.CancelledTurnIDs) != 2 || len(cancelResp.Descendants) != 1 {
		t.Fatalf("expected 2 cancelled turns (parent + child), got %+v", cancelResp)
	}

	// Non-cascading cancel_turn (cascade: false) cancels only parent, leaving child running until cancelled.
	childReady2 := filepath.Join(env.root, "nocascade-child-ready")
	childScript2 := sc{Ready: childReady2, SleepMs: 30000, Final: "child2"}.JSON()
	parentScript2 := sc{
		SleepMs: 30000,
		Delegate: &fakeprovider.Delegate{
			Prompt: childScript2,
			Cwd:    env.cwd,
			Model:  "fake-fast",
			Async:  true,
			ViaMCP: true,
		},
	}.JSON()
	rp2 := callTool(t, env.session, "start_session", map[string]any{
		"prompt":       parentScript2,
		"model":        "fake-fast",
		"wait_seconds": 0,
	})
	pt2 := decodeText[mcpserver.TurnResponse](t, rp2)
	waitFile(t, childReady2)

	cr2 := callTool(t, env.session, "cancel_turn", map[string]any{
		"session_id": pt2.SessionID,
		"cascade":    false,
	})
	cancelResp2 := decodeText[mcpserver.CancelTurnResponse](t, cr2)
	if len(cancelResp2.CancelledTurnIDs) != 1 || len(cancelResp2.Descendants) != 0 {
		t.Fatalf("cascade=false expected 1 cancelled turn, got %+v", cancelResp2)
	}
	// Clean up the still-running child via list_sessions + cancel_turn.
	lr := callTool(t, env.session, "list_sessions", map[string]any{"parent_session_id": pt2.SessionID})
	ls := decodeText[mcpserver.ListSessionsResponse](t, lr)
	if len(ls.Sessions) != 1 || ls.Sessions[0].LatestStatus != store.StatusRunning {
		t.Fatalf("expected child still running after cascade=false, got %+v", ls.Sessions)
	}
	callTool(t, env.session, "cancel_turn", map[string]any{"session_id": ls.Sessions[0].SessionID})
}

// 8. list_sessions filters & cursor pagination.
func TestListSessionsFiltersAndPagination(t *testing.T) {
	env := newFakeMCPEnv(t, "")
	dirA := env.dir("dirA")
	dirB := env.dir("dirB")

	var ids []string
	for i, spec := range []struct {
		cwd   string
		label string
		exit  int
	}{
		{dirA, "grp", 0},
		{dirB, "other", 1},
		{dirA, "grp", 0},
		{dirA, "grp", 0},
		{dirB, "grp", 0},
	} {
		r := callTool(t, env.session, "start_session", map[string]any{
			"prompt": sc{Final: "m", Exit: spec.exit}.JSON(),
			"model":  "fake-fast",
			"cwd":    spec.cwd,
			"label":  spec.label,
		})
		tr := decodeText[mcpserver.TurnResponse](t, r)
		ids = append(ids, tr.SessionID)
		if i < 4 {
			time.Sleep(15 * time.Millisecond)
		}
	}

	// Paginate all 5 sessions with limit=2 -> 3 pages, no duplicates, descending order.
	var seen []string
	cursor := ""
	for page := 0; page < 5; page++ {
		args := map[string]any{"limit": 2}
		if cursor != "" {
			args["cursor"] = cursor
		}
		lr := callTool(t, env.session, "list_sessions", args)
		if lr.IsError {
			t.Fatalf("list_sessions page %d error: %+v", page, lr.Content)
		}
		ls := decodeText[mcpserver.ListSessionsResponse](t, lr)
		for _, item := range ls.Sessions {
			seen = append(seen, item.SessionID)
		}
		if ls.NextCursor == "" {
			break
		}
		cursor = ls.NextCursor
	}
	wantDesc := []string{ids[4], ids[3], ids[2], ids[1], ids[0]}
	if !slices.Equal(seen, wantDesc) {
		t.Fatalf("paginated order = %v, want %v", seen, wantDesc)
	}

	// Filter by status=failed.
	fr := callTool(t, env.session, "list_sessions", map[string]any{"status": "failed"})
	fs := decodeText[mcpserver.ListSessionsResponse](t, fr)
	if len(fs.Sessions) != 1 || fs.Sessions[0].SessionID != ids[1] {
		t.Fatalf("status=failed = %+v", fs.Sessions)
	}

	// Filter by cwd + label + provider.
	cr := callTool(t, env.session, "list_sessions", map[string]any{
		"cwd":      dirA,
		"label":    "grp",
		"provider": "fake",
	})
	cs := decodeText[mcpserver.ListSessionsResponse](t, cr)
	if len(cs.Sessions) != 3 {
		t.Fatalf("cwd+label+provider count = %d, want 3", len(cs.Sessions))
	}

	// Empty result encodes [] not null.
	er := callTool(t, env.session, "list_sessions", map[string]any{"label": "nonexistent"})
	tc := er.Content[0].(*mcp.TextContent)
	if !strings.Contains(tc.Text, `"sessions":[]`) {
		t.Fatalf("expected non-nil empty sessions array, got %s", tc.Text)
	}
}

// 9. Advisory routing via real `cmd/dom mcp` + mockcli.
func TestAdvisoryRoutingRealDomBinary(t *testing.T) {
	env := newRealDomMCPEnv(t, "")

	// Same-provider: caller_harness="claude" targeting Claude alias -> executes + attaches advisory.
	r1 := callTool(t, env.session, "start_session", map[string]any{
		"prompt":         wire.Scenario{Final: "claude reply"}.JSON(),
		"model":          "sonnet",
		"caller_harness": "claude",
	})
	if r1.IsError {
		t.Fatalf("claude start_session error: %+v", r1.Content)
	}
	t1 := decodeText[mcpserver.TurnResponse](t, r1)
	if t1.Status != store.StatusCompleted || t1.Content != "claude reply" {
		t.Fatalf("t1 = %+v", t1)
	}
	if t1.Advisory == "" || !strings.Contains(t1.Advisory, "Claude Code") {
		t.Fatalf("expected Claude advisory, got %q", t1.Advisory)
	}

	// Cross-provider: caller_harness="claude" targeting codex -> no advisory.
	r2 := callTool(t, env.session, "start_session", map[string]any{
		"prompt":         wire.Scenario{Final: "codex reply"}.JSON(),
		"model":          "codex",
		"caller_harness": "claude",
	})
	if r2.IsError {
		t.Fatalf("codex start_session error: %+v", r2.Content)
	}
	t2 := decodeText[mcpserver.TurnResponse](t, r2)
	if t2.Status != store.StatusCompleted || t2.Advisory != "" {
		t.Fatalf("expected no advisory for cross-provider, got %+v", t2)
	}
}

// 10. Structured error mapping.
func TestStructuredErrorMapping(t *testing.T) {
	env := newFakeMCPEnv(t, "")

	assertErrCode := func(name string, res *mcp.CallToolResult, want errs.Code) mcpserver.ErrorPayload {
		t.Helper()
		if !res.IsError {
			t.Fatalf("%s: expected isError=true", name)
		}
		if res.StructuredContent == nil {
			t.Fatalf("%s: expected StructuredContent on error", name)
		}
		ep := decodeText[mcpserver.ErrorPayload](t, res)
		if ep.Code != want {
			t.Fatalf("%s: code = %s, want %s (msg=%q)", name, ep.Code, want, ep.Message)
		}
		if ep.RemediationHint == "" {
			t.Fatalf("%s: expected non-empty remediation_hint", name)
		}
		return ep
	}

	// unknown_model
	assertErrCode("unknown_model", callTool(t, env.session, "start_session", map[string]any{
		"prompt": "hi", "model": "does-not-exist",
	}), errs.CodeUnknownModel)

	// full_access_disabled
	assertErrCode("full_access_disabled", callTool(t, env.session, "start_session", map[string]any{
		"prompt": "hi", "model": "fake-fast", "permissions": "full-access",
	}), errs.CodeFullAccessOff)

	// invalid_request: bad tier, negative timeout, negative offset, bad status, bad cursor
	assertErrCode("bad_tier", callTool(t, env.session, "start_session", map[string]any{
		"prompt": "hi", "model": "fake-fast", "permissions": "root",
	}), errs.CodeInvalidRequest)
	assertErrCode("neg_timeout", callTool(t, env.session, "start_session", map[string]any{
		"prompt": "hi", "model": "fake-fast", "timeout_seconds": -5,
	}), errs.CodeInvalidRequest)
	assertErrCode("neg_offset", callTool(t, env.session, "get_session", map[string]any{
		"session_id": "s_123", "offset": -1,
	}), errs.CodeInvalidRequest)
	assertErrCode("bad_status", callTool(t, env.session, "list_sessions", map[string]any{
		"status": "bogus",
	}), errs.CodeInvalidRequest)
	assertErrCode("bad_cursor", callTool(t, env.session, "list_sessions", map[string]any{
		"cursor": "!!!not-base64!!!",
	}), errs.CodeInvalidRequest)

	// write_locked & session_busy with holder
	ready := filepath.Join(env.root, "lock-ready")
	rHold := callTool(t, env.session, "start_session", map[string]any{
		"prompt":       sc{Ready: ready, SleepMs: 15000, Final: "holder"}.JSON(),
		"model":        "fake-fast",
		"permissions":  "workspace-write",
		"wait_seconds": 0,
	})
	holdTR := decodeText[mcpserver.TurnResponse](t, rHold)
	waitFile(t, ready)

	wl := assertErrCode("write_locked", callTool(t, env.session, "start_session", map[string]any{
		"prompt":      sc{Final: "blocked"}.JSON(),
		"model":       "fake-fast",
		"permissions": "workspace-write",
	}), errs.CodeWriteLocked)
	if wl.Holder == nil || wl.Holder.SessionID != holdTR.SessionID || wl.Holder.TurnID != holdTR.TurnID {
		t.Fatalf("write_locked holder = %+v, want %s/%s", wl.Holder, holdTR.SessionID, holdTR.TurnID)
	}

	// Cancel the write-locked holder to clean up, then test session_busy on a completed-then-continued session.
	callTool(t, env.session, "cancel_turn", map[string]any{"session_id": holdTR.SessionID})

	rBase := callTool(t, env.session, "start_session", map[string]any{
		"prompt": sc{Final: "ok"}.JSON(),
		"model":  "fake-fast",
	})
	baseTR := decodeText[mcpserver.TurnResponse](t, rBase)
	busyReady := filepath.Join(env.root, "busy-ready")
	rBusy := callTool(t, env.session, "continue_session", map[string]any{
		"session_id":   baseTR.SessionID,
		"prompt":       sc{Ready: busyReady, SleepMs: 15000, Final: "busy"}.JSON(),
		"wait_seconds": 0,
	})
	busyTR := decodeText[mcpserver.TurnResponse](t, rBusy)
	waitFile(t, busyReady)

	sb := assertErrCode("session_busy", callTool(t, env.session, "continue_session", map[string]any{
		"session_id": baseTR.SessionID,
		"prompt":     sc{Final: "second"}.JSON(),
	}), errs.CodeSessionBusy)
	if sb.Holder == nil || sb.Holder.SessionID != baseTR.SessionID || sb.Holder.TurnID != busyTR.TurnID {
		t.Fatalf("session_busy holder = %+v, want %s/%s", sb.Holder, baseTR.SessionID, busyTR.TurnID)
	}
	callTool(t, env.session, "cancel_turn", map[string]any{"session_id": baseTR.SessionID})

	// binary_not_found via empty config (no fake binary configured)
	bin := testutil.BuildDomtest(t)
	root2, cwd2 := testutil.IsolateXDG(t)
	envNoBin := connectMCP(t, bin, root2, cwd2)
	assertErrCode("binary_not_found", callTool(t, envNoBin.session, "start_session", map[string]any{
		"prompt": "hi", "model": "fake-fast",
	}), errs.CodeBinaryNotFound)

	// auth_failed and rate_limited via real dom + mockcli
	realEnv := newRealDomMCPEnv(t, "")
	for _, tc := range []struct {
		mode string
		want errs.FailureReason
	}{
		{"auth_failed", errs.ReasonAuthFailed},
		{"rate_limited", errs.ReasonRateLimited},
	} {
		r := callTool(t, realEnv.session, "start_session", map[string]any{
			"prompt": wire.Scenario{Mode: tc.mode}.JSON(),
			"model":  "sonnet",
		})
		if !r.IsError {
			t.Fatalf("%s: expected isError=true", tc.mode)
		}
		tr := decodeText[mcpserver.TurnResponse](t, r)
		if tr.Status != store.StatusFailed || tr.FailureReason != tc.want || tr.RemediationHint == "" {
			t.Fatalf("%s: got %+v, want reason=%s with hint", tc.mode, tr, tc.want)
		}
	}
}

// 11. Stdout purity check on real `cmd/dom mcp`.
func TestStdoutPurity(t *testing.T) {
	domBin := testutil.BuildBinary(t, "dom", "github.com/kshitijskumar/dom/cmd/dom")
	_, cwd := testutil.IsolateXDG(t)

	cmd := exec.Command(domBin, "mcp")
	cmd.Dir = cwd
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr

	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}

	sc := bufio.NewScanner(stdout)
	var lines []string
	readOne := func() {
		t.Helper()
		if !sc.Scan() {
			t.Fatalf("unexpected EOF reading JSON-RPC response (err=%v, stderr=%s)", sc.Err(), stderr.String())
		}
		lines = append(lines, strings.TrimSpace(sc.Text()))
	}

	writeMsg := func(m string) {
		t.Helper()
		if _, err := io.WriteString(stdin, m+"\n"); err != nil {
			t.Fatal(err)
		}
	}

	writeMsg(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"purity","version":"0.1"}}}`)
	readOne()
	writeMsg(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	writeMsg(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"list_sessions","arguments":{}}}`)
	readOne()
	writeMsg(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"start_session","arguments":{"prompt":"hi","model":"unknown-model"}}}`)
	readOne()
	_ = stdin.Close()

	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line != "" {
			lines = append(lines, line)
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("dom mcp exited with error: %v (stderr: %s)", err, stderr.String())
	}

	if len(lines) < 3 {
		t.Fatalf("expected at least 3 JSON-RPC responses on stdout, got %d: %v", len(lines), lines)
	}
	for i, line := range lines {
		var obj map[string]any
		if err := json.Unmarshal([]byte(line), &obj); err != nil {
			t.Fatalf("stdout line %d is not valid JSON: %q (%v)", i, line, err)
		}
		if obj["jsonrpc"] != "2.0" {
			t.Fatalf("stdout line %d is not JSON-RPC 2.0: %q", i, line)
		}
	}
}

// 12. allow_delegation mapping and parameter bounds validation.
func TestAllowDelegationAndInputBounds(t *testing.T) {
	env := newFakeMCPEnv(t, "")
	rec := filepath.Join(env.root, "delegation-rec.jsonl")

	// Start with allow_delegation: false -> DisableDelegation=true and --delegation false.
	rDisabled := callTool(t, env.session, "start_session", map[string]any{
		"prompt":           sc{Final: "no-delegate", Record: rec}.JSON(),
		"model":            "fake-fast",
		"allow_delegation": false,
	})
	if rDisabled.IsError {
		t.Fatalf("allow_delegation=false failed: %+v", rDisabled.Content)
	}
	tDisabled := decodeText[mcpserver.TurnResponse](t, rDisabled)
	gsDisabled := decodeText[mcpserver.GetSessionResponse](t, callTool(t, env.session, "get_session", map[string]any{
		"session_id": tDisabled.SessionID,
	}))
	if !gsDisabled.Session.DisableDelegation {
		t.Fatalf("expected DisableDelegation=true, got false")
	}

	// Start with allow_delegation: true -> DisableDelegation=false and --delegation true.
	rEnabled := callTool(t, env.session, "start_session", map[string]any{
		"prompt":           sc{Final: "yes-delegate", Record: rec}.JSON(),
		"model":            "fake-fast",
		"allow_delegation": true,
	})
	if rEnabled.IsError {
		t.Fatalf("allow_delegation=true failed: %+v", rEnabled.Content)
	}
	tEnabled := decodeText[mcpserver.TurnResponse](t, rEnabled)
	gsEnabled := decodeText[mcpserver.GetSessionResponse](t, callTool(t, env.session, "get_session", map[string]any{
		"session_id": tEnabled.SessionID,
	}))
	if gsEnabled.Session.DisableDelegation {
		t.Fatalf("expected DisableDelegation=false, got true")
	}

	// Verify recorded CLI flags for both invocations.
	rawRec, err := os.ReadFile(rec)
	if err != nil {
		t.Fatalf("read record: %v", err)
	}
	recLines := strings.Split(strings.TrimSpace(string(rawRec)), "\n")
	if len(recLines) != 2 {
		t.Fatalf("expected 2 recorded invocations, got %d", len(recLines))
	}
	for i, wantVal := range []string{"false", "true"} {
		var inv fakeprovider.Invocation
		if err := json.Unmarshal([]byte(recLines[i]), &inv); err != nil {
			t.Fatalf("unmarshal record %d: %v", i, err)
		}
		idx := slices.Index(inv.Args, "--delegation")
		if idx < 0 || idx+1 >= len(inv.Args) || inv.Args[idx+1] != wantVal {
			t.Fatalf("invocation %d args = %v, want --delegation %s", i, inv.Args, wantVal)
		}
	}

	// Table-driven bounds and target validation cases.
	for _, tc := range []struct {
		name     string
		tool     string
		args     map[string]any
		wantCode errs.Code
	}{
		{
			name:     "get_session_turn_number_zero",
			tool:     "get_session",
			args:     map[string]any{"session_id": tDisabled.SessionID, "turn_number": 0},
			wantCode: errs.CodeInvalidRequest,
		},
		{
			name:     "get_session_turn_number_out_of_range",
			tool:     "get_session",
			args:     map[string]any{"session_id": tDisabled.SessionID, "turn_number": 99},
			wantCode: errs.CodeNotFound,
		},
		{
			name:     "get_session_negative_max_bytes",
			tool:     "get_session",
			args:     map[string]any{"session_id": tDisabled.SessionID, "max_bytes": -1},
			wantCode: errs.CodeInvalidRequest,
		},
		{
			name:     "list_sessions_limit_zero",
			tool:     "list_sessions",
			args:     map[string]any{"limit": 0},
			wantCode: errs.CodeInvalidRequest,
		},
		{
			name:     "wait_turn_mismatched_session_and_turn_id",
			tool:     "wait_turn",
			args:     map[string]any{"session_id": tDisabled.SessionID, "turn_id": tEnabled.TurnID},
			wantCode: errs.CodeInvalidRequest,
		},
		{
			name:     "wait_turn_malformed_turn_id",
			tool:     "wait_turn",
			args:     map[string]any{"turn_id": "not-a-turn-id"},
			wantCode: errs.CodeInvalidRequest,
		},
		{
			name:     "cancel_turn_missing_target",
			tool:     "cancel_turn",
			args:     map[string]any{},
			wantCode: errs.CodeInvalidRequest,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := callTool(t, env.session, tc.tool, tc.args)
			if !res.IsError {
				t.Fatalf("expected isError=true, got false: %+v", res.Content)
			}
			ep := decodeText[mcpserver.ErrorPayload](t, res)
			if ep.Code != tc.wantCode {
				t.Fatalf("code = %s, want %s (msg=%q)", ep.Code, tc.wantCode, ep.Message)
			}
		})
	}

	// list_sessions limit > 200 clamps silently and succeeds.
	rClamped := callTool(t, env.session, "list_sessions", map[string]any{"limit": 500})
	if rClamped.IsError {
		t.Fatalf("list_sessions limit=500 failed: %+v", rClamped.Content)
	}
	ls := decodeText[mcpserver.ListSessionsResponse](t, rClamped)
	if len(ls.Sessions) != 2 {
		t.Fatalf("expected 2 sessions with limit=500, got %d", len(ls.Sessions))
	}
}

func expectedDomPath(t *testing.T, env *mcpEnv) string {
	t.Helper()
	p, err := filepath.EvalSymlinks(env.bin)
	if err != nil {
		return env.bin
	}
	return p
}

func TestNestedMCPServerOmitsDomWait(t *testing.T) {
	env := newFakeMCPEnv(t, "", "DOM_DEPTH=1")

	initRes := env.session.InitializeResult()
	if initRes == nil {
		t.Fatal("InitializeResult is nil")
	}
	domPath := expectedDomPath(t, env)
	if strings.Contains(initRes.Instructions, domPath+" wait ") || strings.Contains(initRes.Instructions, "dom wait") {
		t.Fatalf("nested server Instructions must not recommend `dom wait`: %q", initRes.Instructions)
	}
	for _, phrase := range []string{"never notifies", "keep calling wait_turn", "before you end your turn"} {
		if !strings.Contains(initRes.Instructions, phrase) {
			t.Fatalf("nested server Instructions lack %q: %q", phrase, initRes.Instructions)
		}
	}

	ready := filepath.Join(env.root, "nested-ready")
	res := callTool(t, env.session, "start_session", map[string]any{
		"prompt":       sc{Ready: ready, SleepMs: 3000, Final: "done"}.JSON(),
		"model":        "fake-fast",
		"wait_seconds": 0,
	})
	if res.IsError {
		t.Fatalf("start_session failed: %+v", res.Content)
	}
	tr := decodeText[mcpserver.TurnResponse](t, res)
	defer callTool(t, env.session, "cancel_turn", map[string]any{"session_id": tr.SessionID})

	if tr.Status != store.StatusRunning {
		t.Fatalf("status = %s, want running", tr.Status)
	}
	if strings.Contains(tr.RunningHint, " wait ") {
		t.Fatalf("nested running_hint must not recommend `dom wait`: %q", tr.RunningHint)
	}
	if !strings.Contains(tr.RunningHint, tr.TurnID) || !strings.Contains(tr.RunningHint, "wait_turn") || !strings.Contains(tr.RunningHint, "will not notify") {
		t.Fatalf("nested running_hint missing wait_turn fallback: %q", tr.RunningHint)
	}

	// Malformed caller env fails closed into wait_turn-only guidance.
	badEnv := newFakeMCPEnv(t, "", "DOM_MAX_CHILD_PERMISSION=bogus")
	badInit := badEnv.session.InitializeResult()
	if strings.Contains(badInit.Instructions, domPath+" wait ") || strings.Contains(badInit.Instructions, "dom wait") {
		t.Fatalf("malformed caller env must fail closed and omit `dom wait`: %q", badInit.Instructions)
	}
	if !strings.Contains(badInit.Instructions, "keep calling wait_turn") {
		t.Fatalf("malformed caller env missing wait_turn fallback: %q", badInit.Instructions)
	}
}

func TestIdentityOnEveryTurnResponse(t *testing.T) {
	env := newFakeMCPEnv(t, "")
	initRes := env.session.InitializeResult()
	for _, phrase := range []string{"identity", "description"} {
		if !strings.Contains(initRes.Instructions, phrase) {
			t.Fatalf("server Instructions lack %q: %q", phrase, initRes.Instructions)
		}
	}

	const want = "Dev · fake fake-model-fast medium"
	res := callTool(t, env.session, "start_session", map[string]any{
		"prompt":       sc{SleepMs: 4000, Final: "x"}.JSON(),
		"model":        "fake-fast",
		"label":        "Dev",
		"wait_seconds": 0,
	})
	if res.IsError {
		t.Fatalf("start_session: %+v", res.Content)
	}
	tr := decodeText[mcpserver.TurnResponse](t, res)
	if tr.Label != "Dev" || tr.Identity != want {
		t.Fatalf("start_session label %q identity %q", tr.Label, tr.Identity)
	}
	if !strings.Contains(tr.RunningHint, `"`+want+`"`) || !strings.Contains(tr.RunningHint, "description") {
		t.Fatalf("running_hint lacks the identity: %q", tr.RunningHint)
	}

	wt := decodeText[mcpserver.TurnResponse](t, callTool(t, env.session, "wait_turn", map[string]any{"turn_id": tr.TurnID, "wait_seconds": 1}))
	if wt.Identity != want {
		t.Fatalf("wait_turn identity %q", wt.Identity)
	}
	gs := decodeText[mcpserver.GetSessionResponse](t, callTool(t, env.session, "get_session", map[string]any{"session_id": tr.SessionID}))
	if gs.Turn == nil || gs.Turn.Identity != want || gs.Turn.Label != "Dev" {
		t.Fatalf("get_session turn %+v", gs.Turn)
	}
	cr := decodeText[mcpserver.CancelTurnResponse](t, callTool(t, env.session, "cancel_turn", map[string]any{"session_id": tr.SessionID}))
	if cr.Turn.Identity != want || cr.Turn.Label != "Dev" {
		t.Fatalf("cancel_turn turn %+v", cr.Turn)
	}

	// Without a label the identity carries a prompt snippet and label is omitted.
	plain := decodeText[mcpserver.TurnResponse](t, callTool(t, env.session, "start_session", map[string]any{
		"prompt": "fix the failing test please", "model": "fake-fast",
	}))
	if plain.Label != "" || plain.Identity != `fake fake-model-fast medium · "fix the failing test please"` {
		t.Fatalf("plain label %q identity %q", plain.Label, plain.Identity)
	}
	// The identity of an unlabelled session contains quotes, so the hint must escape them.
	slow := decodeText[mcpserver.TurnResponse](t, callTool(t, env.session, "start_session", map[string]any{
		"prompt": sc{SleepMs: 4000}.JSON(), "model": "fake-fast", "wait_seconds": 0,
	}))
	defer callTool(t, env.session, "cancel_turn", map[string]any{"session_id": slow.SessionID})
	if !strings.Contains(slow.RunningHint, "to "+strconv.Quote(slow.Identity)+".") {
		t.Fatalf("running_hint does not quote the identity: %q", slow.RunningHint)
	}
}

func TestListModelsTool(t *testing.T) {
	env := newFakeMCPEnv(t, "")
	res := callTool(t, env.session, "list_models", map[string]any{})
	if res.IsError {
		t.Fatalf("list_models error: %+v", res.Content)
	}
	snap := decodeText[provider.CatalogSnapshot](t, res)
	if len(snap.EvergreenAliases) != 2 {
		t.Fatalf("expected 2 fake evergreen aliases, got %+v", snap.EvergreenAliases)
	}
	// With refresh=true, succeeds identically.
	res2 := callTool(t, env.session, "list_models", map[string]any{"refresh": true})
	if res2.IsError {
		t.Fatalf("list_models refresh error: %+v", res2.Content)
	}
}
