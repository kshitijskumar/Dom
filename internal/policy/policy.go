// Package policy holds the permission, ceiling and nesting-depth rules.
package policy

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/kshitijskumar/dom/internal/errs"
)

// Tier is a portable permission level.
type Tier int

const (
	TierUnset Tier = iota
	ReadOnly
	WorkspaceWrite
	FullAccess
)

var tierNames = map[Tier]string{
	ReadOnly:       "read-only",
	WorkspaceWrite: "workspace-write",
	FullAccess:     "full-access",
}

func (t Tier) String() string { return tierNames[t] }

// TierChoices lists the tier names, weakest first, for error messages.
func TierChoices() string {
	return ReadOnly.String() + ", " + WorkspaceWrite.String() + ", " + FullAccess.String()
}

// EffortChoices lists the effort levels, lowest first, for error messages.
func EffortChoices() string {
	return string(EffortLow) + ", " + string(EffortMedium) + ", " + string(EffortHigh) + ", " + string(EffortMax)
}

// ParseTier converts a tier name; the empty string is TierUnset.
func ParseTier(s string) (Tier, error) {
	if s == "" {
		return TierUnset, nil
	}
	for t, n := range tierNames {
		if n == s {
			return t, nil
		}
	}
	return TierUnset, fmt.Errorf("invalid permission tier %q (want %s)", s, TierChoices())
}

func (t Tier) MarshalText() ([]byte, error) { return []byte(t.String()), nil }

func (t *Tier) UnmarshalText(b []byte) error {
	v, err := ParseTier(string(b))
	if err != nil {
		return err
	}
	*t = v
	return nil
}

// Effort is the normalized reasoning effort scale.
type Effort string

const (
	EffortLow    Effort = "low"
	EffortMedium Effort = "medium"
	EffortHigh   Effort = "high"
	EffortMax    Effort = "max"
)

// ValidEffort reports whether e is on the normalized scale.
func ValidEffort(e Effort) bool {
	switch e {
	case EffortLow, EffortMedium, EffortHigh, EffortMax:
		return true
	}
	return false
}

// Environment variable names carrying nesting state to child processes.
const (
	EnvDepth   = "DOM_DEPTH"
	EnvParent  = "DOM_PARENT_SESSION_ID"
	EnvCeiling = "DOM_MAX_CHILD_PERMISSION"
	envPrefix  = "DOM_"
)

// Caller is the nesting state of the process calling the engine.
type Caller struct {
	Depth           int
	ParentSessionID string
	Ceiling         Tier // TierUnset means unrestricted
}

// CallerFromEnv reads the caller state. Malformed values fail closed.
func CallerFromEnv(getenv func(string) string) (Caller, error) {
	var c Caller
	if v := getenv(EnvDepth); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			return Caller{}, fmt.Errorf("%s=%q is not a non-negative integer", EnvDepth, v)
		}
		c.Depth = n
	}
	c.ParentSessionID = getenv(EnvParent)
	if v := getenv(EnvCeiling); v != "" {
		t, err := ParseTier(v)
		if err != nil {
			return Caller{}, fmt.Errorf("%s: %w", EnvCeiling, err)
		}
		c.Ceiling = t
	}
	return c, nil
}

// CheckTier rejects a tier that config or the caller's ceiling forbids.
func CheckTier(t Tier, c Caller, allowFull bool) error {
	if t == FullAccess && !allowFull {
		return errs.New(errs.CodeFullAccessOff, "full-access requires allow_full_access = true in the user config")
	}
	if c.Ceiling > 0 && t > c.Ceiling {
		return errs.New(errs.CodeAboveCeiling, fmt.Sprintf("%s exceeds the caller's ceiling %s", t, c.Ceiling))
	}
	return nil
}

// ChildCeiling computes a new session's max_child_permission: the explicit
// value if given (rejected, never clamped, when not permitted), else own.
func ChildCeiling(explicit, own Tier, c Caller, allowFull bool) (Tier, error) {
	if explicit == TierUnset {
		return own, nil
	}
	if err := CheckTier(explicit, c, allowFull); err != nil {
		return TierUnset, err
	}
	return explicit, nil
}

// TurnNesting computes the nesting state handed to a turn's CLI so that
// continuing a session can neither reset its depth nor raise its ceiling.
func TurnNesting(sessionDepth int, sessionCeiling Tier, c Caller) (int, Tier) {
	depth := sessionDepth
	if c.Depth+1 > depth {
		depth = c.Depth + 1
	}
	ceiling := sessionCeiling
	if c.Ceiling > 0 && c.Ceiling < ceiling {
		ceiling = c.Ceiling
	}
	return depth, ceiling
}

// ChildEnv returns base without DOM_* entries plus the nesting variables.
func ChildEnv(base []string, depth int, sessionID string, ceiling Tier) []string {
	out := make([]string, 0, len(base)+3)
	for _, kv := range base {
		if !strings.HasPrefix(kv, envPrefix) {
			out = append(out, kv)
		}
	}
	return append(out,
		EnvDepth+"="+strconv.Itoa(depth),
		EnvParent+"="+sessionID,
		EnvCeiling+"="+ceiling.String(),
	)
}
