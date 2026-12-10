package policy_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/kshitijskumar/dom/internal/errs"

	"github.com/kshitijskumar/dom/internal/policy"
)

func env(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func TestCallerFromEnv(t *testing.T) {
	c, err := policy.CallerFromEnv(env(nil))
	if err != nil || c != (policy.Caller{}) {
		t.Fatalf("unset: %+v %v", c, err)
	}
	c, err = policy.CallerFromEnv(env(map[string]string{
		"DOM_DEPTH": "2", "DOM_PARENT_SESSION_ID": "abc", "DOM_MAX_CHILD_PERMISSION": "workspace-write",
	}))
	if err != nil || c.Depth != 2 || c.ParentSessionID != "abc" || c.Ceiling != policy.WorkspaceWrite {
		t.Fatalf("set: %+v %v", c, err)
	}
	for _, bad := range []map[string]string{
		{"DOM_DEPTH": "x"}, {"DOM_DEPTH": "-1"}, {"DOM_MAX_CHILD_PERMISSION": "root"},
	} {
		if _, err := policy.CallerFromEnv(env(bad)); err == nil {
			t.Fatalf("%v accepted", bad)
		}
	}
}

func TestCheckTier(t *testing.T) {
	code := func(err error) errs.Code {
		var ce *errs.Error
		if errors.As(err, &ce) {
			return ce.Code
		}
		return ""
	}
	if err := policy.CheckTier(policy.WorkspaceWrite, policy.Caller{}, false); err != nil {
		t.Fatal(err)
	}
	if got := code(policy.CheckTier(policy.FullAccess, policy.Caller{}, false)); got != errs.CodeFullAccessOff {
		t.Fatalf("got %q", got)
	}
	if err := policy.CheckTier(policy.FullAccess, policy.Caller{}, true); err != nil {
		t.Fatal(err)
	}
	c := policy.Caller{Ceiling: policy.ReadOnly}
	if got := code(policy.CheckTier(policy.WorkspaceWrite, c, true)); got != errs.CodeAboveCeiling {
		t.Fatalf("got %q", got)
	}
	if err := policy.CheckTier(policy.ReadOnly, c, false); err != nil {
		t.Fatal(err)
	}
}

func TestChildCeiling(t *testing.T) {
	got, err := policy.ChildCeiling(policy.TierUnset, policy.ReadOnly, policy.Caller{}, false)
	if err != nil || got != policy.ReadOnly {
		t.Fatalf("default: %v %v", got, err)
	}
	got, err = policy.ChildCeiling(policy.WorkspaceWrite, policy.ReadOnly, policy.Caller{}, false)
	if err != nil || got != policy.WorkspaceWrite {
		t.Fatalf("explicit: %v %v", got, err)
	}
	// Above the caller's ceiling is rejected, not clamped.
	if _, err := policy.ChildCeiling(policy.WorkspaceWrite, policy.ReadOnly, policy.Caller{Ceiling: policy.ReadOnly}, false); err == nil {
		t.Fatal("explicit ceiling above caller ceiling accepted")
	}
}

func TestTurnNesting(t *testing.T) {
	cases := []struct {
		sd        int
		sc        policy.Tier
		c         policy.Caller
		wantDepth int
		wantCeil  policy.Tier
	}{
		{1, policy.WorkspaceWrite, policy.Caller{Depth: 0}, 1, policy.WorkspaceWrite},
		{1, policy.WorkspaceWrite, policy.Caller{Depth: 2}, 3, policy.WorkspaceWrite},
		{1, policy.WorkspaceWrite, policy.Caller{Depth: 0, Ceiling: policy.ReadOnly}, 1, policy.ReadOnly},
		{1, policy.ReadOnly, policy.Caller{Depth: 0, Ceiling: policy.FullAccess}, 1, policy.ReadOnly},
	}
	for i, tc := range cases {
		d, c := policy.TurnNesting(tc.sd, tc.sc, tc.c)
		if d != tc.wantDepth || c != tc.wantCeil {
			t.Errorf("case %d: got %d,%v want %d,%v", i, d, c, tc.wantDepth, tc.wantCeil)
		}
	}
}

func TestChildEnvReplacesDomEntries(t *testing.T) {
	out := policy.ChildEnv([]string{"PATH=/bin", "DOM_DEPTH=9", "DOM_X=1", "HOME=/h"}, 2, "sid", policy.WorkspaceWrite)
	want := []string{"PATH=/bin", "HOME=/h", "DOM_DEPTH=2", "DOM_PARENT_SESSION_ID=sid", "DOM_MAX_CHILD_PERMISSION=workspace-write"}
	if !slices.Equal(out, want) {
		t.Fatalf("got %v", out)
	}
	for _, kv := range out {
		if strings.HasPrefix(kv, "DOM_DEPTH=9") {
			t.Fatal("spoofed value survived")
		}
	}
}

func TestTierText(t *testing.T) {
	for _, s := range []string{"read-only", "workspace-write", "full-access"} {
		tr, err := policy.ParseTier(s)
		if err != nil || tr.String() != s {
			t.Fatalf("%s: %v %v", s, tr, err)
		}
	}
	if _, err := policy.ParseTier("root"); err == nil {
		t.Fatal("accepted bad tier")
	}
}
