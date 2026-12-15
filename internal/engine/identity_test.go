package engine

import (
	"strings"
	"testing"

	"github.com/kshitijskumar/dom/internal/policy"
)

func TestIdentityLine(t *testing.T) {
	long := strings.Repeat("word ", 20)
	cases := []struct {
		name, label, prov, model string
		effort                   policy.Effort
		prompt, want             string
	}{
		{"label", "Dev", "agy", "gemini", "high", "ignored", "Dev · agy gemini high"},
		{"no label", "", "agy", "gemini", "high", "fix  the\n\tbug", `agy gemini high · "fix the bug"`},
		{"empty effort", "", "claude", "haiku", "", "hi", `claude haiku · "hi"`},
		{"label empty effort", "Dev", "claude", "haiku", "", "", "Dev · claude haiku"},
		{"missing prompt", "", "codex", "gpt", "low", "  \n", "codex gpt low"},
		{"cut", "", "a", "b", "c", long, `a b c · "` + strings.TrimSpace(strings.Repeat("word ", 20))[:40] + `…"`},
		{"multibyte cut", "", "a", "b", "c", strings.Repeat("é", 50), `a b c · "` + strings.Repeat("é", 40) + `…"`},
	}
	for _, tc := range cases {
		if got := identityLine(tc.label, tc.prov, tc.model, tc.effort, tc.prompt); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}
