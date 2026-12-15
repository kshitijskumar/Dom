package engine

import (
	"strings"

	"github.com/kshitijskumar/dom/internal/policy"
	"github.com/kshitijskumar/dom/internal/store"
)

const (
	identitySnippetRunes = 40
	identityPromptHead   = 4096
)

// Identity returns the session label and the turn's identity line. A missing session gives label "".
func (e *Engine) Identity(t store.Turn) (label, identity string) {
	if sess, err := e.st.LoadSession(t.SessionID); err == nil {
		label = sess.Label
	}
	prompt := ""
	if label == "" {
		prompt = e.st.ReadPromptHead(t.SessionID, t.TurnNumber, identityPromptHead)
	}
	return label, identityLine(label, t.Provider, t.EffectiveModel, t.EffectiveEffort, prompt)
}

// identityLine builds "<label> · <provider> <model> <effort>" or, without a
// label, "<provider> <model> <effort> · "<snippet>"". Empty parts are dropped.
func identityLine(label, provider, model string, effort policy.Effort, prompt string) string {
	var parts []string
	for _, p := range []string{provider, model, string(effort)} {
		if p != "" {
			parts = append(parts, p)
		}
	}
	who := strings.Join(parts, " ")
	if label != "" {
		return label + " · " + who
	}
	snippet := strings.Join(strings.Fields(prompt), " ")
	if r := []rune(snippet); len(r) > identitySnippetRunes {
		snippet = string(r[:identitySnippetRunes]) + "…"
	}
	if snippet == "" {
		return who
	}
	return who + " · \"" + snippet + "\""
}
