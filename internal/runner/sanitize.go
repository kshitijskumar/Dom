package runner

import (
	"path/filepath"
	"strings"

	"github.com/kshitijskumar/dom/internal/provider"
)

const maxTargetRunes = 40

// sanitize reduces an activity to what may be written to disk: a cwd-relative
// path or basename, a short command, or a one-line label.
func sanitize(a provider.Activity, cwd string) provider.Activity {
	switch a.Kind {
	case provider.ActivityRead, provider.ActivitySearch, provider.ActivityEdit:
		a.Target = displayPath(a.Target, cwd)
	case provider.ActivityCommand:
		a.Target = shortCommand(a.Target)
	case provider.ActivitySubagent:
		a.Target = cutRunes(strings.Join(strings.Fields(a.Target), " "), maxTargetRunes)
	default:
		a.Target = ""
	}
	return a
}

// displayPath shows a path relative to cwd, or only its basename when it is
// outside cwd.
func displayPath(p, cwd string) string {
	if p == "" {
		return ""
	}
	p = filepath.Clean(p)
	if !filepath.IsAbs(p) {
		if inside(p) {
			return p
		}
		return filepath.Base(p)
	}
	if rel, err := filepath.Rel(cwd, p); err == nil && inside(rel) {
		return rel
	}
	// cwd is symlink-resolved, so resolve the path the same way. A path that
	// no longer exists is resolved through its parent directory.
	resolved, err := filepath.EvalSymlinks(p)
	if err != nil {
		dir, derr := filepath.EvalSymlinks(filepath.Dir(p))
		if derr != nil {
			return filepath.Base(p)
		}
		resolved = filepath.Join(dir, filepath.Base(p))
	}
	if rel, err := filepath.Rel(cwd, resolved); err == nil && inside(rel) {
		return rel
	}
	return filepath.Base(p)
}

// inside reports whether a relative path stays within its base.
func inside(rel string) bool {
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// shortCommand keeps the first three words of the first segment after any
// leading cd segments, cut to 40 runes.
func shortCommand(cmd string) string {
	var segs []string
	for _, s1 := range strings.Split(cmd, "&&") {
		for _, s2 := range strings.Split(s1, ";") {
			if w := strings.Fields(s2); len(w) > 0 {
				segs = append(segs, strings.Join(w, " "))
			}
		}
	}
	for len(segs) > 0 && firstWord(segs[0]) == "cd" {
		segs = segs[1:]
	}
	if len(segs) == 0 {
		return ""
	}
	words := strings.Fields(segs[0])
	if len(words) > 3 {
		words = words[:3]
	}
	return cutRunes(strings.Join(words, " "), maxTargetRunes)
}

func firstWord(s string) string {
	if w := strings.Fields(s); len(w) > 0 {
		return w[0]
	}
	return ""
}

func cutRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}
