package cli_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kshitijskumar/dom/internal/provider"
)

func TestModelsCLI(t *testing.T) {
	o := newOps(t)
	agyCount := filepath.Join(t.TempDir(), "agy-models-count")
	codexCount := filepath.Join(t.TempDir(), "codex-models-count")
	o.extra = append(o.extra,
		"MOCKCLI_AGY_MODELS_COUNT_FILE="+agyCount,
		"MOCKCLI_CODEX_MODELS_COUNT_FILE="+codexCount,
	)

	// Human output populates cache.
	res := o.run("models")
	if res.code != 0 {
		t.Fatalf("dom models exited %d: %s", res.code, res.err)
	}
	for _, want := range []string{"Evergreen Aliases:", "Discovered Models (agy)", "Discovered Models (codex)", "Prefix Conventions:", "gemini-4-neon", "gpt-6.1-sol", "fable"} {
		if !strings.Contains(res.out, want) {
			t.Errorf("dom models output missing %q:\n%s", want, res.out)
		}
	}

	// Second call with --json hits disk cache (probe count stays 1).
	jres := o.run("models", "--json")
	if jres.code != 0 {
		t.Fatalf("dom models --json exited %d: %s", jres.code, jres.err)
	}
	var snap provider.CatalogSnapshot
	if err := json.Unmarshal([]byte(jres.out), &snap); err != nil {
		t.Fatalf("unmarshal models --json: %v\n%s", err, jres.out)
	}
	if len(snap.Providers) != 2 || len(snap.PrefixConventions) == 0 {
		t.Fatalf("unexpected snapshot: %+v", snap)
	}
	if n := countLines(t, agyCount); n != 1 {
		t.Fatalf("expected agy probe count 1 (cached), got %d", n)
	}

	// --refresh forces re-probe (probe count becomes 2).
	rres := o.run("models", "--refresh", "--json")
	if rres.code != 0 {
		t.Fatalf("dom models --refresh exited %d: %s", rres.code, rres.err)
	}
	if n := countLines(t, agyCount); n != 2 {
		t.Fatalf("expected agy probe count 2 after --refresh, got %d", n)
	}
}

func countLines(t *testing.T, path string) int {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	s := strings.TrimSpace(string(b))
	if s == "" {
		return 0
	}
	return len(strings.Split(s, "\n"))
}
