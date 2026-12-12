package mcpserver

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/kshitijskumar/dom/internal/errs"
	"github.com/kshitijskumar/dom/internal/store"
	"github.com/kshitijskumar/dom/internal/testutil"
	"github.com/kshitijskumar/dom/internal/testutil/fakeprovider"
)

func decodeHandlerText[T any](t *testing.T, res *mcp.CallToolResult) T {
	t.Helper()
	if len(res.Content) == 0 {
		t.Fatal("empty Content")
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

func TestWaitAndRespondFallbackOnWaitError(t *testing.T) {
	env := testutil.NewEnv(t)
	h := &handlers{eng: env.Engine, now: time.Now}

	waitSecs := 10
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()

	// StartSession succeeds (does not fail on canceledCtx), then WaitTurn immediately
	// returns context.Canceled; waitAndRespond must fall back to the running handle.
	res, _, err := h.startSession(canceledCtx, nil, StartSessionInput{
		Prompt:      fakeprovider.Script{SleepMs: 5000, Final: "late"}.JSON(),
		Model:       "fake-fast",
		Cwd:         env.Cwd,
		WaitSeconds: &waitSecs,
	})
	if err != nil {
		t.Fatalf("startSession returned protocol error: %v", err)
	}
	if res.IsError {
		t.Fatalf("expected isError=false for running fallback handle, got true: %+v", res.Content)
	}
	tr := decodeHandlerText[TurnResponse](t, res)
	if tr.Status != store.StatusRunning {
		t.Fatalf("status = %s, want running", tr.Status)
	}
	if tr.SessionID == "" || tr.TurnID == "" {
		t.Fatalf("expected session_id and turn_id to be preserved, got %+v", tr)
	}
}

func TestCancelTurnPartialResultOnError(t *testing.T) {
	env := testutil.NewEnv(t)
	h := &handlers{eng: env.Engine, now: time.Now}

	waitZero := 0
	startRes, _, err := h.startSession(context.Background(), nil, StartSessionInput{
		Prompt:      fakeprovider.Script{SleepMs: 15000, Final: "slow"}.JSON(),
		Model:       "fake-fast",
		Cwd:         env.Cwd,
		WaitSeconds: &waitZero,
	})
	if err != nil || startRes.IsError {
		t.Fatalf("startSession failed: err=%v res=%+v", err, startRes)
	}
	started := decodeHandlerText[TurnResponse](t, startRes)

	// An already-canceled context causes Engine.CancelTurn to record the target turn
	// and then return (partialResult, context.Canceled) before cascading.
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()

	cancelRes, _, err := h.cancelTurn(canceledCtx, nil, CancelTurnInput{
		SessionID: started.SessionID,
	})
	if err != nil {
		t.Fatalf("cancelTurn returned protocol error: %v", err)
	}
	if !cancelRes.IsError {
		t.Fatalf("expected isError=true on partial cancel error, got false")
	}
	cr := decodeHandlerText[CancelTurnResponse](t, cancelRes)
	if cr.Turn.SessionID != started.SessionID || cr.Turn.TurnID != started.TurnID {
		t.Fatalf("expected partial result for %s/%s, got %+v", started.SessionID, started.TurnID, cr)
	}
}

func TestWaitAndRespondNonContextError(t *testing.T) {
	env := testutil.NewEnv(t)
	h := &handlers{eng: env.Engine, now: time.Now}

	// Non-existent session causes WaitTurn to fail with not_found while ctx is live;
	// waitAndRespond must return domainError instead of a stale running handle.
	missingTurn := store.Turn{
		SessionID:  "s_00000000000000000000000000",
		TurnID:     "s_00000000000000000000000000-1",
		TurnNumber: 1,
		Status:     store.StatusRunning,
	}
	res := h.waitAndRespond(context.Background(), missingTurn, 5, "")
	if !res.IsError {
		t.Fatalf("expected isError=true on non-context WaitTurn error, got false: %+v", res.Content)
	}
	ep := decodeHandlerText[ErrorPayload](t, res)
	if ep.Code != errs.CodeNotFound {
		t.Fatalf("code = %s, want not_found", ep.Code)
	}
}
