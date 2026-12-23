package mcpserver

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/kshitijskumar/dom/internal/errs"
	"github.com/kshitijskumar/dom/internal/store"
)

const codeInternalError errs.Code = "internal_error"

// ErrorPayload is the structured JSON returned on pre-launch or invariant tool errors.
type ErrorPayload struct {
	Code            errs.Code    `json:"code"`
	Message         string       `json:"message"`
	Holder          *errs.Holder `json:"holder,omitempty"`
	RemediationHint string       `json:"remediation_hint,omitempty"`
}

func toolResult(payload any, isError bool) *mcp.CallToolResult {
	raw, err := json.Marshal(payload)
	if err != nil {
		raw = []byte(fmt.Sprintf(`{"code":%q,"message":%q}`, codeInternalError, err.Error()))
		isError = true
	}
	return &mcp.CallToolResult{
		IsError:           isError,
		Content:           []mcp.Content{&mcp.TextContent{Text: string(raw)}},
		StructuredContent: payload,
	}
}

func toolError(code errs.Code, msg string, holder *errs.Holder) *mcp.CallToolResult {
	return toolResult(ErrorPayload{
		Code:            code,
		Message:         msg,
		Holder:          holder,
		RemediationHint: codeRemediationHint(code, holder),
	}, true)
}

func domainError(err error) *mcp.CallToolResult {
	var e *errs.Error
	if errors.As(err, &e) {
		return toolError(e.Code, e.Message, e.Holder)
	}
	return toolError(codeInternalError, err.Error(), nil)
}

func codeRemediationHint(code errs.Code, holder *errs.Holder) string {
	switch code {
	case errs.CodeUnknownModel:
		return "Call list_models to inspect available models, pass provider explicitly or use provider:model shorthand (e.g. agy:<model>), or define [aliases.<name>] in ~/.config/dom/config.toml."
	case errs.CodeAmbiguousModel:
		return "Specify the provider field (e.g. claude, agy, or codex) to disambiguate the model."
	case errs.CodeUnknownProvider:
		return "Specify a registered provider (claude, agy, or codex)."
	case errs.CodeFullAccessOff:
		return "Set allow_full_access = true in ~/.config/dom/config.toml and restart the dom MCP server to enable full-access, or use read-only or workspace-write."
	case errs.CodeAboveCeiling:
		return "Lower permissions or max_child_permission to stay within the inherited caller permission ceiling."
	case errs.CodeDepthExceeded:
		return "Maximum delegation depth reached; complete the remaining work directly instead of delegating further."
	case errs.CodeWriteLocked:
		if hasHolder(holder) {
			return fmt.Sprintf("Wait for holding turn %s (session %s) with wait_turn, cancel it with cancel_turn, use read-only permissions, or run in a separate git worktree.", holder.TurnID, holder.SessionID)
		}
		return "Wait for the active write turn in this directory to finish, use read-only permissions, or run in a separate git worktree."
	case errs.CodeSessionBusy:
		if hasHolder(holder) {
			return fmt.Sprintf("Session %s already has active turn %s; call wait_turn to wait for it or cancel_turn to stop it before continuing.", holder.SessionID, holder.TurnID)
		}
		return "Call wait_turn to wait for the active turn or cancel_turn to stop it before continuing this session."
	case errs.CodeBinaryNotFound:
		return "Install the provider CLI on PATH or set [providers.<name>].binary in ~/.config/dom/config.toml and restart the dom MCP server."
	case errs.CodeTierUnsupported:
		return "Use a supported permission tier (e.g. read-only or workspace-write) or upgrade the provider CLI."
	case errs.CodeNoProviderSession:
		return "Start a new session with start_session; this session does not have a resumable provider session ID."
	case errs.CodeNotFound:
		return "Call list_sessions to find valid session and turn IDs."
	case errs.CodeInvalidRequest:
		return "Check the tool arguments against the schema and retry."
	case errs.CodeInvalidCallerEnv:
		return "Verify DOM_DEPTH, DOM_PARENT_SESSION_ID, and DOM_MAX_CHILD_PERMISSION environment variables are valid."
	case errs.CodeSpawnFailed:
		return "Verify the dom binary and provider CLI are executable and system process limits are not exhausted, then retry."
	default:
		return "Check the error message and server logs on stderr for details."
	}
}

func hasHolder(h *errs.Holder) bool {
	return h != nil && (h.SessionID != "" || h.TurnID != "")
}

func turnFailureHint(status store.TurnStatus, reason errs.FailureReason) string {
	if status == store.StatusTimedOut {
		return "Retry with a larger timeout_seconds, break the task into smaller steps, or inspect transcript_path for partial progress."
	}
	if status != store.StatusFailed {
		return ""
	}
	switch reason {
	case errs.ReasonResumeBroken:
		return "The provider session could not be resumed; start a fresh session with start_session and carry over the needed context."
	case errs.ReasonAuthFailed:
		return "Provider authentication failed; re-authenticate the provider CLI and retry."
	case errs.ReasonRateLimited:
		return "Provider rate limit reached; wait and retry later, or delegate to a different provider or model."
	case errs.ReasonRunnerCrashed:
		return "The detached runner exited unexpectedly; inspect transcript_path and start a new turn or session."
	case errs.ReasonCLIStartFailed, errs.ReasonSpawnFailed:
		return "Failed to launch the provider CLI; verify the configured binary exists and is executable."
	case errs.ReasonUnknownProvider:
		return "Provider is not registered in this build; check the provider name and configuration."
	case errs.ReasonRunnerIdentity:
		return "Runner process identity check failed; retry the turn."
	case errs.ReasonCLIError:
		return "The provider CLI exited with an error; inspect failure_detail and transcript_path for details."
	default:
		return "Inspect failure_detail and transcript_path for failure details."
	}
}
