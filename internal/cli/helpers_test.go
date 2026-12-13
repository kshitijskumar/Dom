package cli_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/kshitijskumar/dom/internal/testutil"
)

func TestMain(m *testing.M) {
	code := m.Run()
	testutil.Cleanup()
	os.Exit(code)
}

// ops is an isolated machine: its own HOME and XDG directories, mock claude,
// agy and codex CLIs, and a real dom binary.
type ops struct {
	t     *testing.T
	root  string
	home  string
	bins  string
	dom   string
	log   string // MOCKCLI_MCP_LOG
	cfg   string // config.toml
	extra []string
}

type result struct {
	out, err string
	code     int
}

func newOps(t *testing.T) *ops {
	t.Helper()
	dom := testutil.BuildBinary(t, "dom", "github.com/kshitijskumar/dom/cmd/dom")
	mock := testutil.BuildBinary(t, "mockcli", "github.com/kshitijskumar/dom/internal/adapters/testdata/mockcli")
	root, _ := testutil.IsolateXDG(t)
	o := &ops{t: t, root: root, home: filepath.Join(root, "home"), bins: filepath.Join(root, "bins"), dom: dom,
		log: filepath.Join(t.TempDir(), "mcp.log")}
	for _, d := range []string{o.home, o.bins} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	data, err := os.ReadFile(mock)
	if err != nil {
		t.Fatal(err)
	}
	bins := map[string]string{}
	for _, n := range []string{"claude", "agy", "codex"} {
		p := filepath.Join(o.bins, n)
		if err := os.WriteFile(p, data, 0o755); err != nil {
			t.Fatal(err)
		}
		bins[n] = p
	}
	o.cfg = testutil.WriteProviderConfig(t, root, "", bins)
	return o
}

// writeConfig replaces config.toml with provider overrides plus extra text.
func (o *ops) writeConfig(extra string, binaries map[string]string) {
	o.t.Helper()
	o.cfg = testutil.WriteProviderConfig(o.t, o.root, extra, binaries)
}

func (o *ops) binPaths() map[string]string {
	m := map[string]string{}
	for _, n := range []string{"claude", "agy", "codex"} {
		m[n] = filepath.Join(o.bins, n)
	}
	return m
}

func (o *ops) env(extra ...string) []string {
	var env []string
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		if k == "HOME" || k == "CLAUDE_CONFIG_DIR" || k == "PATH" || strings.HasPrefix(k, "MOCKCLI_") {
			continue
		}
		env = append(env, kv)
	}
	env = append(env, "HOME="+o.home, "PATH="+o.bins+":"+os.Getenv("PATH"), "MOCKCLI_MCP_LOG="+o.log)
	env = append(env, o.extra...)
	return append(env, extra...)
}

func (o *ops) runBin(bin string, extraEnv []string, args ...string) result {
	o.t.Helper()
	return runCmd(o.t, o.root, o.env(extraEnv...), bin, args...)
}

// runCmd runs bin and captures its output and exit code.
func runCmd(t *testing.T, dir string, env []string, bin string, args ...string) result {
	t.Helper()
	cmd := exec.Command(bin, args...)
	cmd.Dir = dir
	cmd.Env = env
	var so, se bytes.Buffer
	cmd.Stdout, cmd.Stderr = &so, &se
	err := cmd.Run()
	code := 0
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		code = ee.ExitCode()
	} else if err != nil {
		t.Fatalf("run %s %v: %v", bin, args, err)
	}
	return result{so.String(), se.String(), code}
}

func (o *ops) run(args ...string) result { return o.runBin(o.dom, nil, args...) }

func (o *ops) runEnv(extraEnv []string, args ...string) result {
	return o.runBin(o.dom, extraEnv, args...)
}

func (r result) expect(t *testing.T, code int) result {
	t.Helper()
	if r.code != code {
		t.Fatalf("exit %d, want %d\nstdout:\n%s\nstderr:\n%s", r.code, code, r.out, r.err)
	}
	return r
}

func (r result) contains(t *testing.T, sub string) {
	t.Helper()
	if !strings.Contains(r.out+r.err, sub) {
		t.Fatalf("output lacks %q\nstdout:\n%s\nstderr:\n%s", sub, r.out, r.err)
	}
}

// mcpLog returns the harness CLI argv lines recorded so far.
func (o *ops) mcpLog() []string {
	b, _ := os.ReadFile(o.log)
	var out []string
	for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		if l != "" {
			out = append(out, l)
		}
	}
	return out
}

func (o *ops) resetLog() { os.Remove(o.log) }

func (o *ops) path(parts ...string) string {
	return filepath.Join(append([]string{o.home}, parts...)...)
}

func (o *ops) write(path, content string) {
	o.t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		o.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		o.t.Fatal(err)
	}
}

func (o *ops) mkdir(path string) {
	o.t.Helper()
	if err := os.MkdirAll(path, 0o755); err != nil {
		o.t.Fatal(err)
	}
}

// servers returns the mcpServers object of a harness MCP file.
func (o *ops) servers(file string) map[string]map[string]any {
	o.t.Helper()
	b, err := os.ReadFile(file)
	if err != nil {
		o.t.Fatal(err)
	}
	var doc struct {
		Servers map[string]map[string]any `json:"mcpServers"`
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		o.t.Fatalf("%s: %v", file, err)
	}
	return doc.Servers
}

func (o *ops) claudeJSON() string { return o.path(".claude.json") }
func (o *ops) agyJSON() string    { return o.path(".gemini", "config", "mcp_config.json") }

// snapshot fingerprints every file, directory and mode under the sandbox.
func (o *ops) snapshot() string {
	o.t.Helper()
	var lines []string
	err := filepath.WalkDir(o.root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		line := fmt.Sprintf("%s %v", p, info.Mode())
		if info.Mode().IsRegular() && !strings.HasPrefix(p, o.bins) {
			b, _ := os.ReadFile(p)
			line += fmt.Sprintf(" %x", sha256.Sum256(b))
		}
		lines = append(lines, line)
		return nil
	})
	if err != nil {
		o.t.Fatal(err)
	}
	sort.Strings(lines)
	return strings.Join(lines, "\n")
}

func (o *ops) exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

func (o *ops) dataDir() string { return filepath.Join(o.root, "data", "dom") }

// resolvedDom is the path dom registers for itself.
func (o *ops) resolvedDom() string {
	p, err := filepath.EvalSymlinks(o.dom)
	if err != nil {
		o.t.Fatal(err)
	}
	return p
}
