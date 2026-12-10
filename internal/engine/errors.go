package engine

import "github.com/kshitijskumar/dom/internal/store"

// Code is a stable machine-readable error code.
type Code string

const (
	CodeInvalidRequest    Code = "invalid_request"
	CodeInvalidCallerEnv  Code = "invalid_caller_env"
	CodeUnknownModel      Code = "unknown_model"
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

// Error is the engine's single error type.
type Error struct {
	Code    Code
	Message string
	// Holder is set for session_busy (active turn) and write_locked.
	Holder *store.LockHolder
}

func (e *Error) Error() string { return string(e.Code) + ": " + e.Message }

func errf(code Code, msg string) *Error { return &Error{Code: code, Message: msg} }
