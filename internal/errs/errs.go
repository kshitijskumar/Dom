// Package errs is the leaf error type shared by policy, provider and engine,
// so every failure carries a stable machine-readable code.
package errs

import "errors"

// Code is a stable error code.
type Code string

const (
	CodeInvalidRequest    Code = "invalid_request"
	CodeInvalidCallerEnv  Code = "invalid_caller_env"
	CodeUnknownModel      Code = "unknown_model"
	CodeAmbiguousModel    Code = "ambiguous_model"
	CodeUnknownProvider   Code = "unknown_provider"
	CodeBinaryNotFound    Code = "binary_not_found"
	CodeTierUnsupported   Code = "tier_unsupported"
	CodeFullAccessOff     Code = "full_access_disabled"
	CodeAboveCeiling      Code = "above_ceiling"
	CodeDepthExceeded     Code = "depth_exceeded"
	CodeNotFound          Code = "not_found"
	CodeSessionBusy       Code = "session_busy"
	CodeWriteLocked       Code = "write_locked"
	CodeNoProviderSession Code = "no_provider_session"
	CodeSpawnFailed       Code = "spawn_failed"
)

// Holder identifies the turn holding a lock.
type Holder struct {
	SessionID string `json:"session_id"`
	TurnID    string `json:"turn_id"`
}

// Error is a coded error. Holder is set for session_busy and write_locked.
type Error struct {
	Code    Code
	Message string
	Holder  *Holder
}

// New builds an Error.
func New(code Code, msg string) *Error { return &Error{Code: code, Message: msg} }

// CodeOf returns the code of the *Error in err's chain, or "" when there is none.
func CodeOf(err error) Code {
	var e *Error
	if errors.As(err, &e) {
		return e.Code
	}
	return ""
}

func (e *Error) Error() string { return string(e.Code) + ": " + e.Message }

// FailureReason says why a turn ended failed. It is stored as a plain string.
type FailureReason string

const (
	ReasonRunnerCrashed   FailureReason = "runner_crashed"
	ReasonResumeBroken    FailureReason = "resume_broken"
	ReasonAuthFailed      FailureReason = "auth_failed"
	ReasonRateLimited     FailureReason = "rate_limited"
	ReasonCLIError        FailureReason = "cli_error"
	ReasonSpawnFailed     FailureReason = "spawn_failed"
	ReasonCLIStartFailed  FailureReason = "cli_start_failed"
	ReasonUnknownProvider FailureReason = "unknown_provider"
	ReasonRunnerIdentity  FailureReason = "runner_identity_failed"
)
