package mcpserver

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/kshitijskumar/dom/internal/engine"
	"github.com/kshitijskumar/dom/internal/errs"
	"github.com/kshitijskumar/dom/internal/policy"
	"github.com/kshitijskumar/dom/internal/provider"
	"github.com/kshitijskumar/dom/internal/store"
)

const (
	maxWaitSeconds     = 50
	minWaitTurnSeconds = 1
	defaultListLimit   = 50
	maxListLimit       = 200
)

type StartSessionInput struct {
	Prompt             string `json:"prompt" jsonschema:"Task prompt to send to the delegated model"`
	Model              string `json:"model" jsonschema:"Model alias, discovered short name, exact model ID, or provider:model shorthand (e.g. sonnet, neon, agy:claude-opus-5-5). Call list_models to see available models and efforts."`
	Provider           string `json:"provider,omitempty" jsonschema:"Optional provider name (claude, agy, codex). Overrides inference; conflicts with a different provider:model prefix return invalid_request."`
	Effort             string `json:"effort,omitempty" jsonschema:"Reasoning effort: low, medium, high, or max"`
	Permissions        string `json:"permissions,omitempty" jsonschema:"Permission tier: read-only (default), workspace-write, or full-access"`
	MaxChildPermission string `json:"max_child_permission,omitempty" jsonschema:"Maximum permission tier allowed for child sessions spawned by this session"`
	AllowDelegation    *bool  `json:"allow_delegation,omitempty" jsonschema:"Allow this session to delegate to child sessions (default true when depth permits)"`
	Cwd                string `json:"cwd,omitempty" jsonschema:"Working directory (defaults to the MCP server working directory)"`
	Label              string `json:"label,omitempty" jsonschema:"Optional human-readable label for session discovery"`
	TimeoutSeconds     *int   `json:"timeout_seconds,omitempty" jsonschema:"Per-turn execution timeout in seconds (defaults to config default_timeout_seconds)"`
	WaitSeconds        *int   `json:"wait_seconds,omitempty" jsonschema:"Seconds to wait before returning running handle (default 25, max 50, 0 for immediate async return)"`
	CallerHarness      string `json:"caller_harness,omitempty" jsonschema:"Optional calling harness identifier (e.g. claude, antigravity) for non-blocking routing advice"`
}

type ContinueSessionInput struct {
	SessionID      string `json:"session_id" jsonschema:"Existing session ID to continue"`
	Prompt         string `json:"prompt" jsonschema:"Follow-up prompt for the next turn"`
	Effort         string `json:"effort,omitempty" jsonschema:"Optional per-turn effort override: low, medium, high, or max"`
	Permissions    string `json:"permissions,omitempty" jsonschema:"Optional per-turn permission tier override: read-only, workspace-write, or full-access"`
	TimeoutSeconds *int   `json:"timeout_seconds,omitempty" jsonschema:"Optional per-turn timeout override in seconds"`
	WaitSeconds    *int   `json:"wait_seconds,omitempty" jsonschema:"Seconds to wait before returning running handle (default 25, max 50, 0 for immediate async return)"`
}

type WaitTurnInput struct {
	SessionID   string `json:"session_id,omitempty" jsonschema:"Session ID (resolves latest turn if turn_id is omitted)"`
	TurnID      string `json:"turn_id,omitempty" jsonschema:"Specific turn ID (<session_id>-<turn_number>)"`
	WaitSeconds *int   `json:"wait_seconds,omitempty" jsonschema:"Seconds to long-poll (default 25, min 1, max 50)"`
}

type CancelTurnInput struct {
	SessionID string `json:"session_id,omitempty" jsonschema:"Session ID (resolves latest turn if turn_id is omitted)"`
	TurnID    string `json:"turn_id,omitempty" jsonschema:"Specific turn ID (<session_id>-<turn_number>)"`
	Cascade   *bool  `json:"cascade,omitempty" jsonschema:"Cancel active descendant turns too (default true)"`
}

type ListSessionsInput struct {
	Cwd             string `json:"cwd,omitempty" jsonschema:"Filter by working directory (canonicalised)"`
	Status          string `json:"status,omitempty" jsonschema:"Filter by latest turn status: running, completed, failed, timed_out, or cancelled"`
	Provider        string `json:"provider,omitempty" jsonschema:"Filter by provider name"`
	ParentSessionID string `json:"parent_session_id,omitempty" jsonschema:"Filter by parent session ID"`
	Label           string `json:"label,omitempty" jsonschema:"Filter by exact session label"`
	Limit           *int   `json:"limit,omitempty" jsonschema:"Maximum sessions to return (default 50, max 200)"`
	Cursor          string `json:"cursor,omitempty" jsonschema:"Opaque pagination cursor from a previous list_sessions response; sessions updated mid-walk move to the front and may be skipped in later pages"`
}

type GetSessionInput struct {
	SessionID  string `json:"session_id" jsonschema:"Session ID to inspect"`
	TurnNumber *int   `json:"turn_number,omitempty" jsonschema:"1-based turn number to read output from (defaults to latest turn)"`
	Offset     *int64 `json:"offset,omitempty" jsonschema:"Byte offset into the turn output (default 0)"`
	MaxBytes   *int   `json:"max_bytes,omitempty" jsonschema:"Maximum bytes to return (defaults to config max_inline_output_bytes)"`
}

type ListModelsInput struct {
	Refresh *bool `json:"refresh,omitempty" jsonschema:"Bypass the cache and re-probe local provider CLIs for available models (default false)"`
}

type TurnResponse struct {
	SessionID          string           `json:"session_id"`
	TurnID             string           `json:"turn_id"`
	TurnNumber         int              `json:"turn_number"`
	Provider           string           `json:"provider"`
	EffectiveModel     string           `json:"effective_model"`
	EffectiveEffort    policy.Effort    `json:"effective_effort"`
	Label              string           `json:"label,omitempty"`
	Identity           string           `json:"identity,omitempty"`
	Permissions        policy.Tier      `json:"permissions"`
	MaxChildPermission policy.Tier      `json:"max_child_permission"`
	Depth              int              `json:"depth"`
	ParentSessionID    string           `json:"parent_session_id,omitempty"`
	Cwd                string           `json:"cwd"`
	Status             store.TurnStatus `json:"status"`
	DurationMs         int64            `json:"duration_ms"`
	TranscriptPath     string           `json:"transcript_path"`
	Stats              *provider.Stats  `json:"stats,omitempty"`
	// Running state:
	Progress string `json:"progress,omitempty"`
	// Terminal output (inline capped):
	Content        string `json:"content,omitempty"`
	NextOffset     int64  `json:"next_offset,omitempty"`
	TotalBytes     int64  `json:"total_bytes,omitempty"`
	Truncated      bool   `json:"truncated,omitempty"`
	TruncationHint string `json:"truncation_hint,omitempty"`
	RunningHint    string `json:"running_hint,omitempty"` // set only while status is running
	// Failure metadata (populated when status is failed or timed_out):
	FailureReason   errs.FailureReason `json:"failure_reason,omitempty"`
	FailureDetail   string             `json:"failure_detail,omitempty"`
	RemediationHint string             `json:"remediation_hint,omitempty"`
	// Non-blocking routing note (start_session only, when caller_harness matches):
	Advisory string `json:"advisory,omitempty"`
}

type CancelTurnResponse struct {
	Turn             TurnResponse   `json:"turn"`
	CancelledTurnIDs []string       `json:"cancelled_turn_ids"`
	Descendants      []TurnResponse `json:"descendants,omitempty"`
}

type SessionSummaryItem struct {
	SessionID          string           `json:"session_id"`
	Label              string           `json:"label,omitempty"`
	Cwd                string           `json:"cwd"`
	Provider           string           `json:"provider"`
	EffectiveModel     string           `json:"effective_model"`
	Depth              int              `json:"depth"`
	ParentSessionID    string           `json:"parent_session_id,omitempty"`
	MaxChildPermission policy.Tier      `json:"max_child_permission"`
	TurnCount          int              `json:"turn_count"`
	LatestTurnID       string           `json:"latest_turn_id,omitempty"`
	LatestStatus       store.TurnStatus `json:"latest_status,omitempty"`
	CreatedAt          time.Time        `json:"created_at"`
	LastActivityAt     time.Time        `json:"last_activity_at"`
}

type ListSessionsResponse struct {
	Sessions   []SessionSummaryItem `json:"sessions"`
	NextCursor string               `json:"next_cursor,omitempty"`
}

type TurnSummaryItem struct {
	TurnID          string             `json:"turn_id"`
	TurnNumber      int                `json:"turn_number"`
	Status          store.TurnStatus   `json:"status"`
	EffectiveModel  string             `json:"effective_model"`
	EffectiveEffort policy.Effort      `json:"effective_effort"`
	Permissions     policy.Tier        `json:"permissions"`
	DurationMs      int64              `json:"duration_ms"`
	FailureReason   errs.FailureReason `json:"failure_reason,omitempty"`
	Stats           *provider.Stats    `json:"stats,omitempty"`
}

type GetSessionResponse struct {
	Session        store.Session     `json:"session"`
	Turns          []TurnSummaryItem `json:"turns"`
	Turn           *TurnResponse     `json:"turn,omitempty"`
	Content        string            `json:"content"`
	NextOffset     int64             `json:"next_offset"`
	TotalBytes     int64             `json:"total_bytes"`
	Truncated      bool              `json:"truncated"`
	TruncationHint string            `json:"truncation_hint,omitempty"`
	TranscriptPath string            `json:"transcript_path,omitempty"`
}

type listCursor struct {
	LastActivityAtUnixNano int64  `json:"t"`
	SessionID              string `json:"id"`
}

type handlers struct {
	eng    *engine.Engine
	now    func() time.Time
	domCmd string
	nested bool
}

func (h *handlers) register(s *mcp.Server) {
	mcp.AddTool(s, &mcp.Tool{
		Name: "start_session",
		Description: "Start a new delegated model session and run its first turn. " +
			"Accepts aliases, discovered short names, exact model IDs, or provider:model shorthand (call list_models to discover available models and supported efforts). " +
			"Waits up to wait_seconds (default 25, max 50; 0 for immediate parallel fan-out) and returns completed output or a running handle. " +
			"Advisory routing: in Claude Code prefer native subagents for Claude models; in Antigravity prefer native subagents only when active model and effort match. " +
			"All valid requests for any configured provider execute unconditionally.",
		InputSchema: inputSchema[StartSessionInput](),
	}, h.startSession)

	mcp.AddTool(s, &mcp.Tool{
		Name: "continue_session",
		Description: "Send a follow-up prompt to an existing session, reusing its cwd, provider, and model with optional per-turn effort, permissions, and timeout overrides. " +
			"Waits up to wait_seconds (default 25, max 50; 0 for immediate async return).",
		InputSchema: inputSchema[ContinueSessionInput](),
	}, h.continueSession)

	mcp.AddTool(s, &mcp.Tool{
		Name: "wait_turn",
		Description: "Long-poll an in-flight turn (by turn_id or session_id) up to wait_seconds (default 25, min 1, max 50), " +
			"returning immediately when the turn finishes or returning current progress upon wait expiry.",
		InputSchema: inputSchema[WaitTurnInput](),
	}, h.waitTurn)

	mcp.AddTool(s, &mcp.Tool{
		Name:        "cancel_turn",
		Description: "Cancel an active turn (by turn_id or session_id), cascading to active descendant turns by default (cascade: true).",
		InputSchema: inputSchema[CancelTurnInput](),
	}, h.cancelTurn)

	mcp.AddTool(s, &mcp.Tool{
		Name:        "list_sessions",
		Description: "List sessions ordered by most recent activity first, with optional filters (cwd, status, provider, parent_session_id, label) and cursor pagination. Sessions whose last_activity_at advances between pages move to the front and may be omitted from remaining pages.",
		InputSchema: inputSchema[ListSessionsInput](),
	}, h.listSessions)

	mcp.AddTool(s, &mcp.Tool{
		Name:        "get_session",
		Description: "Inspect full session metadata, turn summaries, and byte-offset paginated turn output (offset, max_bytes) for lossless reading of responses larger than the inline cap.",
		InputSchema: inputSchema[GetSessionInput](),
	}, h.getSession)

	mcp.AddTool(s, &mcp.Tool{
		Name:        "list_models",
		Description: "List configured user aliases, evergreen CLI-native aliases, discovered provider models with supported effort levels and derived short aliases, and prefix routing conventions. Pass refresh: true to bypass the cache and re-probe local provider CLIs.",
		InputSchema: inputSchema[ListModelsInput](),
	}, h.listModels)
}

// inputSchema derives a JSON schema for T and normalizes pointer fields from
// ["null", "<type>"] to "<type>" for strict MCP client compatibility.
func inputSchema[T any]() *jsonschema.Schema {
	s, err := jsonschema.For[T](nil)
	if err != nil {
		panic(fmt.Sprintf("inputSchema: %v", err))
	}
	for _, prop := range s.Properties {
		if len(prop.Types) == 2 {
			if prop.Types[0] == "null" {
				prop.Type = prop.Types[1]
				prop.Types = nil
			} else if prop.Types[1] == "null" {
				prop.Type = prop.Types[0]
				prop.Types = nil
			}
		}
	}
	return s
}

func (h *handlers) startSession(ctx context.Context, _ *mcp.CallToolRequest, in StartSessionInput) (*mcp.CallToolResult, any, error) {
	waitSecs, err := resolveWaitSeconds(in.WaitSeconds, h.eng.Config().DefaultWaitSeconds, 0)
	if err != nil {
		return domainError(err), nil, nil
	}
	tier, err := policy.ParseTier(in.Permissions)
	if err != nil {
		return toolError(errs.CodeInvalidRequest, err.Error(), nil), nil, nil
	}
	maxChild, err := policy.ParseTier(in.MaxChildPermission)
	if err != nil {
		return toolError(errs.CodeInvalidRequest, err.Error(), nil), nil, nil
	}
	cwd := in.Cwd
	if cwd == "" {
		wd, err := os.Getwd()
		if err != nil {
			return toolError(errs.CodeInvalidRequest, "cannot determine working directory: "+err.Error(), nil), nil, nil
		}
		cwd = wd
	}
	timeoutSecs := 0
	if in.TimeoutSeconds != nil {
		timeoutSecs = *in.TimeoutSeconds
	}
	res, err := h.eng.StartSession(ctx, engine.StartRequest{
		Prompt:             in.Prompt,
		Cwd:                cwd,
		Provider:           in.Provider,
		Model:              in.Model,
		Label:              in.Label,
		Effort:             policy.Effort(in.Effort),
		Permissions:        tier,
		MaxChildPermission: maxChild,
		DisableDelegation:  in.AllowDelegation != nil && !*in.AllowDelegation,
		TimeoutSeconds:     timeoutSecs,
	})
	if err != nil {
		return domainError(err), nil, nil
	}

	advisory := routingAdvisory(in.CallerHarness, res.Turn.Provider)
	return h.waitAndRespond(ctx, res.Turn, waitSecs, advisory), nil, nil
}

func (h *handlers) continueSession(ctx context.Context, _ *mcp.CallToolRequest, in ContinueSessionInput) (*mcp.CallToolResult, any, error) {
	if in.SessionID == "" {
		return toolError(errs.CodeInvalidRequest, "session_id is required", nil), nil, nil
	}
	waitSecs, err := resolveWaitSeconds(in.WaitSeconds, h.eng.Config().DefaultWaitSeconds, 0)
	if err != nil {
		return domainError(err), nil, nil
	}
	tier, err := policy.ParseTier(in.Permissions)
	if err != nil {
		return toolError(errs.CodeInvalidRequest, err.Error(), nil), nil, nil
	}
	timeoutSecs := 0
	if in.TimeoutSeconds != nil {
		timeoutSecs = *in.TimeoutSeconds
	}
	turn, err := h.eng.ContinueSession(ctx, engine.ContinueRequest{
		SessionID:      in.SessionID,
		Prompt:         in.Prompt,
		Effort:         policy.Effort(in.Effort),
		Permissions:    tier,
		TimeoutSeconds: timeoutSecs,
	})
	if err != nil {
		return domainError(err), nil, nil
	}
	return h.waitAndRespond(ctx, turn, waitSecs, ""), nil, nil
}

func (h *handlers) waitAndRespond(ctx context.Context, turn store.Turn, waitSecs int, advisory string) *mcp.CallToolResult {
	if waitSecs > 0 {
		w, err := h.eng.WaitTurn(ctx, engine.WaitRequest{
			SessionID:   turn.SessionID,
			TurnID:      turn.TurnID,
			WaitSeconds: waitSecs,
		})
		if err == nil {
			resp := h.turnResponseFromWait(w, advisory)
			return toolResult(resp, isTurnError(w.Turn.Status))
		}
		if ctx.Err() == nil {
			return domainError(err)
		}
	}
	resp := h.turnResponseFromTurn(turn, h.eng.LoadProgress(turn.SessionID, turn.TurnNumber), nil, advisory)
	return toolResult(resp, isTurnError(turn.Status))
}

func (h *handlers) waitTurn(ctx context.Context, _ *mcp.CallToolRequest, in WaitTurnInput) (*mcp.CallToolResult, any, error) {
	sid, tid, err := resolveTarget(in.SessionID, in.TurnID)
	if err != nil {
		return domainError(err), nil, nil
	}
	waitSecs, err := resolveWaitSeconds(in.WaitSeconds, h.eng.Config().DefaultWaitSeconds, minWaitTurnSeconds)
	if err != nil {
		return domainError(err), nil, nil
	}
	w, err := h.eng.WaitTurn(ctx, engine.WaitRequest{
		SessionID:   sid,
		TurnID:      tid,
		WaitSeconds: waitSecs,
	})
	if err != nil {
		return domainError(err), nil, nil
	}
	resp := h.turnResponseFromWait(w, "")
	return toolResult(resp, isTurnError(w.Turn.Status)), nil, nil
}

func (h *handlers) cancelTurn(ctx context.Context, _ *mcp.CallToolRequest, in CancelTurnInput) (*mcp.CallToolResult, any, error) {
	sid, tid, err := resolveTarget(in.SessionID, in.TurnID)
	if err != nil {
		return domainError(err), nil, nil
	}
	noCascade := in.Cascade != nil && !*in.Cascade
	res, err := h.eng.CancelTurn(ctx, engine.CancelRequest{
		SessionID: sid,
		TurnID:    tid,
		NoCascade: noCascade,
	})
	if err != nil && len(res.Turns) == 0 {
		return domainError(err), nil, nil
	}
	out := CancelTurnResponse{
		CancelledTurnIDs: []string{},
	}
	if len(res.Turns) > 0 {
		out.Turn = h.turnResponseFromTurn(res.Turns[0], "", nil, "")
		for _, t := range res.Turns {
			if t.Status == store.StatusCancelled {
				out.CancelledTurnIDs = append(out.CancelledTurnIDs, t.TurnID)
			}
		}
		for _, d := range res.Turns[1:] {
			out.Descendants = append(out.Descendants, h.turnResponseFromTurn(d, "", nil, ""))
		}
	}
	return toolResult(out, err != nil), nil, nil
}

func (h *handlers) listSessions(ctx context.Context, _ *mcp.CallToolRequest, in ListSessionsInput) (*mcp.CallToolResult, any, error) {
	if in.Status != "" && !store.TurnStatus(in.Status).Valid() {
		return toolError(errs.CodeInvalidRequest, fmt.Sprintf("invalid status %q (want running, completed, failed, timed_out, or cancelled)", in.Status), nil), nil, nil
	}
	limit := defaultListLimit
	if in.Limit != nil {
		if *in.Limit < 1 {
			return toolError(errs.CodeInvalidRequest, "limit must be at least 1", nil), nil, nil
		}
		limit = min(*in.Limit, maxListLimit)
	}
	var cur *listCursor
	if in.Cursor != "" {
		parsed, err := decodeCursor(in.Cursor)
		if err != nil {
			return toolError(errs.CodeInvalidRequest, "invalid cursor: "+err.Error(), nil), nil, nil
		}
		cur = &parsed
	}
	all, err := h.eng.ListSessions(ctx, engine.ListFilter{
		Cwd:             in.Cwd,
		Status:          store.TurnStatus(in.Status),
		Provider:        in.Provider,
		ParentSessionID: in.ParentSessionID,
		Label:           in.Label,
	})
	if err != nil {
		return domainError(err), nil, nil
	}

	filtered := all
	if cur != nil {
		start := len(all)
		for i, s := range all {
			t := s.Session.LastActivityAt.UnixNano()
			if t < cur.LastActivityAtUnixNano || (t == cur.LastActivityAtUnixNano && s.Session.ID < cur.SessionID) {
				start = i
				break
			}
		}
		filtered = all[start:]
	}

	hasMore := len(filtered) > limit
	page := filtered
	if hasMore {
		page = filtered[:limit]
	}

	items := make([]SessionSummaryItem, 0, len(page))
	for _, s := range page {
		latestTurnID := ""
		if s.Session.TurnCount > 0 {
			latestTurnID = store.TurnID(s.Session.ID, s.Session.TurnCount)
		}
		items = append(items, SessionSummaryItem{
			SessionID:          s.Session.ID,
			Label:              s.Session.Label,
			Cwd:                s.Session.Cwd,
			Provider:           s.Session.Provider,
			EffectiveModel:     s.Session.Model,
			Depth:              s.Session.Depth,
			ParentSessionID:    s.Session.ParentSessionID,
			MaxChildPermission: s.Session.MaxChildPermission,
			TurnCount:          s.Session.TurnCount,
			LatestTurnID:       latestTurnID,
			LatestStatus:       s.LatestStatus,
			CreatedAt:          s.Session.CreatedAt,
			LastActivityAt:     s.Session.LastActivityAt,
		})
	}

	resp := ListSessionsResponse{Sessions: items}
	if hasMore && len(page) > 0 {
		last := page[len(page)-1].Session
		resp.NextCursor = encodeCursor(listCursor{
			LastActivityAtUnixNano: last.LastActivityAt.UnixNano(),
			SessionID:              last.ID,
		})
	}
	return toolResult(resp, false), nil, nil
}

func (h *handlers) getSession(ctx context.Context, _ *mcp.CallToolRequest, in GetSessionInput) (*mcp.CallToolResult, any, error) {
	if in.SessionID == "" {
		return toolError(errs.CodeInvalidRequest, "session_id is required", nil), nil, nil
	}
	var offset int64
	if in.Offset != nil {
		if *in.Offset < 0 {
			return toolError(errs.CodeInvalidRequest, "offset must not be negative", nil), nil, nil
		}
		offset = *in.Offset
	}
	maxBytes := 0
	if in.MaxBytes != nil {
		if *in.MaxBytes < 0 {
			return toolError(errs.CodeInvalidRequest, "max_bytes must not be negative", nil), nil, nil
		}
		maxBytes = *in.MaxBytes
	}

	detail, err := h.eng.GetSession(ctx, in.SessionID)
	if err != nil {
		return domainError(err), nil, nil
	}

	turns := make([]TurnSummaryItem, 0, len(detail.Turns))
	for _, t := range detail.Turns {
		turns = append(turns, TurnSummaryItem{
			TurnID:          t.TurnID,
			TurnNumber:      t.TurnNumber,
			Status:          t.Status,
			EffectiveModel:  t.EffectiveModel,
			EffectiveEffort: t.EffectiveEffort,
			Permissions:     t.Permissions,
			DurationMs:      h.turnDurationMs(t),
			FailureReason:   t.FailureReason,
			Stats:           t.Stats,
		})
	}

	turnNum := detail.Session.TurnCount
	if in.TurnNumber != nil {
		if *in.TurnNumber < 1 {
			return toolError(errs.CodeInvalidRequest, "turn_number must be at least 1", nil), nil, nil
		}
		if *in.TurnNumber > detail.Session.TurnCount {
			return toolError(errs.CodeNotFound, fmt.Sprintf("turn %d not found (session has %d turns)", *in.TurnNumber, detail.Session.TurnCount), nil), nil, nil
		}
		turnNum = *in.TurnNumber
	}

	resp := GetSessionResponse{
		Session: detail.Session,
		Turns:   turns,
	}
	if turnNum == 0 {
		return toolResult(resp, false), nil, nil
	}

	sel := detail.Turns[turnNum-1]
	sl, err := h.eng.ReadOutput(ctx, engine.ReadRequest{
		SessionID: detail.Session.ID,
		TurnID:    sel.TurnID,
		Offset:    offset,
		MaxBytes:  maxBytes,
	})
	if err != nil {
		return domainError(err), nil, nil
	}

	progress := ""
	if sel.Status == store.StatusRunning {
		progress = h.eng.LoadProgress(sel.SessionID, sel.TurnNumber)
	}
	turnMeta := h.turnResponseFromTurn(sel, progress, nil, "")
	resp.Turn = &turnMeta
	resp.Content = sl.Content
	resp.NextOffset = sl.NextOffset
	resp.TotalBytes = sl.TotalBytes
	resp.Truncated = sl.Truncated
	resp.TranscriptPath = sel.TranscriptPath
	if sl.Truncated {
		resp.TruncationHint = truncationHint(detail.Session.ID, sel.TurnNumber, sl.NextOffset)
	}
	return toolResult(resp, false), nil, nil
}

func (h *handlers) listModels(ctx context.Context, _ *mcp.CallToolRequest, in ListModelsInput) (*mcp.CallToolResult, any, error) {
	refresh := in.Refresh != nil && *in.Refresh
	return toolResult(h.eng.ListModels(ctx, refresh), false), nil, nil
}

func (h *handlers) turnResponseFromWait(w engine.WaitResult, advisory string) TurnResponse {
	var slice *store.OutputSlice
	if w.Turn.Status.Terminal() {
		slice = &w.Output
	}
	return h.turnResponseFromTurn(w.Turn, w.Progress, slice, advisory)
}

func (h *handlers) turnResponseFromTurn(t store.Turn, progress string, slice *store.OutputSlice, advisory string) TurnResponse {
	resp := TurnResponse{
		SessionID:          t.SessionID,
		TurnID:             t.TurnID,
		TurnNumber:         t.TurnNumber,
		Provider:           t.Provider,
		EffectiveModel:     t.EffectiveModel,
		EffectiveEffort:    t.EffectiveEffort,
		Permissions:        t.Permissions,
		MaxChildPermission: t.MaxChildPermission,
		Depth:              t.Depth,
		ParentSessionID:    t.ParentSessionID,
		Cwd:                t.Cwd,
		Status:             t.Status,
		DurationMs:         h.turnDurationMs(t),
		TranscriptPath:     t.TranscriptPath,
		Stats:              t.Stats,
		FailureReason:      t.FailureReason,
		FailureDetail:      t.FailureDetail,
		RemediationHint:    turnFailureHint(t.Status, t.FailureReason),
		Advisory:           advisory,
	}
	resp.Label, resp.Identity = h.eng.Identity(t)
	if t.Status == store.StatusRunning {
		resp.Progress = progress
		resp.RunningHint = h.runningHint(t.TurnID, resp.Identity)
	}
	if slice != nil {
		resp.Content = slice.Content
		resp.NextOffset = slice.NextOffset
		resp.TotalBytes = slice.TotalBytes
		resp.Truncated = slice.Truncated
		if slice.Truncated {
			resp.TruncationHint = truncationHint(t.SessionID, t.TurnNumber, slice.NextOffset)
		}
	}
	return resp
}

func (h *handlers) turnDurationMs(t store.Turn) int64 {
	if t.Status == store.StatusRunning {
		return h.elapsedMs(t.StartedAt)
	}
	return t.DurationMs
}

func (h *handlers) elapsedMs(startedAt time.Time) int64 {
	if startedAt.IsZero() {
		return 0
	}
	d := h.now().Sub(startedAt).Milliseconds()
	if d < 0 {
		return 0
	}
	return d
}

func isTurnError(status store.TurnStatus) bool {
	return status == store.StatusFailed || status == store.StatusTimedOut
}

func truncationHint(sessionID string, turnNumber int, nextOffset int64) string {
	return fmt.Sprintf("Output truncated. Call get_session with session_id=%q, turn_number=%d, offset=%d to read more.", sessionID, turnNumber, nextOffset)
}

func (h *handlers) runningHint(turnID, identity string) string {
	if h.nested {
		return fmt.Sprintf("Still running. dom will not notify you when it finishes; call wait_turn with turn_id %s until the status is no longer running before you end your turn.", turnID)
	}
	return fmt.Sprintf("Still running. In an interactive session, run `%s wait %s` as a background shell task to be woken when it finishes. When launching it, set the background task's description (Claude Code Bash \"description\") to %q. dom will not notify you via MCP; in print/non-interactive mode or when background shell tasks are unavailable, keep calling wait_turn with turn_id %s until the status is no longer running before you end your turn.", h.domCmd, turnID, identity, turnID)
}

func resolveWaitSeconds(req *int, configDefault, minSecs int) (int, error) {
	v := configDefault
	if req != nil {
		if *req < 0 {
			return 0, errs.New(errs.CodeInvalidRequest, "wait_seconds must not be negative")
		}
		v = *req
	}
	if v < minSecs {
		v = minSecs
	}
	if v > maxWaitSeconds {
		v = maxWaitSeconds
	}
	return v, nil
}

func resolveTarget(sessionID, turnID string) (string, string, error) {
	if sessionID == "" && turnID == "" {
		return "", "", errs.New(errs.CodeInvalidRequest, "session_id or turn_id is required")
	}
	if turnID != "" {
		tsid, _, err := store.ParseTurnID(turnID)
		if err != nil {
			return "", "", errs.New(errs.CodeInvalidRequest, fmt.Sprintf("invalid turn_id %q", turnID))
		}
		if sessionID != "" && sessionID != tsid {
			return "", "", errs.New(errs.CodeInvalidRequest, fmt.Sprintf("turn_id %q does not belong to session_id %q", turnID, sessionID))
		}
		sessionID = tsid
	}
	return sessionID, turnID, nil
}

func routingAdvisory(callerHarness, resolvedProvider string) string {
	h := strings.ToLower(strings.TrimSpace(callerHarness))
	switch {
	case (h == "claude" || h == "claude-code") && resolvedProvider == "claude":
		return "Advisory: Claude Code callers can prefer native subagents for Claude models; this request was still executed via dom."
	case (h == "antigravity" || h == "agy") && resolvedProvider == "agy":
		return "Advisory: Antigravity callers can prefer native subagents when the active model and effort match; this request was still executed via dom."
	default:
		return ""
	}
}

func encodeCursor(c listCursor) string {
	b, _ := json.Marshal(c)
	return base64.RawURLEncoding.EncodeToString(b)
}

func decodeCursor(s string) (listCursor, error) {
	raw, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return listCursor{}, err
	}
	var c listCursor
	if err := json.Unmarshal(raw, &c); err != nil {
		return listCursor{}, err
	}
	if c.SessionID == "" {
		return listCursor{}, fmt.Errorf("missing session id")
	}
	return c, nil
}
