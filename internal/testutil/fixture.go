// Package testutil builds the shared end-to-end fixture: the domtest binary,
// isolated XDG directories and an Engine wired to the fake provider.
package testutil

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kshitijskumar/dom/internal/engine"
	"github.com/kshitijskumar/dom/internal/store"
	"github.com/kshitijskumar/dom/internal/testutil/fakeprovider"
)

type cachedBinary struct {
	once sync.Once
	dir  string
	path string
	err  error
}

var (
	builtMu sync.Mutex
	built   = map[string]*cachedBinary{}
)

// BuildBinary builds pkg once per test process into a temp directory and
// returns the executable path. Call Cleanup from TestMain to remove temp dirs.
func BuildBinary(t testing.TB, name, pkg string) string {
	t.Helper()
	key := name + "\x00" + pkg
	builtMu.Lock()
	entry, ok := built[key]
	if !ok {
		entry = &cachedBinary{}
		built[key] = entry
	}
	builtMu.Unlock()

	entry.once.Do(func() {
		entry.dir, entry.err = os.MkdirTemp("", name+"-bin-")
		if entry.err != nil {
			return
		}
		entry.path = filepath.Join(entry.dir, name)
		cmd := exec.Command("go", "build", "-o", entry.path, pkg)
		if out, err := cmd.CombinedOutput(); err != nil {
			entry.err = &buildFailure{err: err, out: string(out)}
		}
	})
	if entry.err != nil {
		t.Fatalf("build %s: %v", name, entry.err)
	}
	return entry.path
}

// BuildDomtest builds the test binary once per test process.
func BuildDomtest(t testing.TB) string {
	t.Helper()
	return BuildBinary(t, "domtest", "github.com/kshitijskumar/dom/internal/testutil/domtest")
}

type buildFailure struct {
	err error
	out string
}

func (b *buildFailure) Error() string { return b.err.Error() + "\n" + b.out }

// Cleanup removes all built test binaries; call it from TestMain.
func Cleanup() {
	builtMu.Lock()
	defer builtMu.Unlock()
	for _, entry := range built {
		if entry.dir != "" {
			os.RemoveAll(entry.dir)
		}
	}
}

// IsolateXDG configures isolated XDG_CONFIG_HOME / XDG_DATA_HOME directories,
// clears inherited DOM_* variables, and creates a canonical working directory.
func IsolateXDG(t testing.TB) (root, cwd string) {
	t.Helper()
	root = t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(root, "data"))
	// The test process may itself run inside a dom turn.
	for _, kv := range os.Environ() {
		if k, _, _ := strings.Cut(kv, "="); strings.HasPrefix(k, "DOM_") {
			t.Setenv(k, "")
			os.Unsetenv(k)
		}
	}
	workDir := filepath.Join(root, "work")
	if err := os.MkdirAll(workDir, 0o700); err != nil {
		t.Fatal(err)
	}
	cwd, err := filepath.EvalSymlinks(workDir)
	if err != nil {
		t.Fatal(err)
	}
	return root, cwd
}

// Options customises NewEnv.
type Options struct {
	ConfigExtra      string            // placed before the provider table in config.toml
	Grace            time.Duration     // default 200ms; negative selects the engine default (5s)
	Caller           map[string]string // DOM_* caller env for the engine (nil = none)
	RunnerPath       string            // default the domtest binary
	Now              func() time.Time
	RefuseFullAccess bool
}

// Env is an isolated engine environment.
type Env struct {
	T       testing.TB
	Domtest string
	Config  string // config.toml path
	Data    string // data dir
	Cwd     string // a canonical empty working directory
	Adapter *fakeprovider.Adapter
	Engine  *engine.Engine
}

// NewEnv sets temporary XDG directories, writes a config pointing the fake
// provider at the domtest binary, and opens an Engine.
func NewEnv(t testing.TB, mut ...func(*Options)) *Env {
	t.Helper()
	o := Options{Grace: 200 * time.Millisecond}
	for _, m := range mut {
		m(&o)
	}
	bin := BuildDomtest(t)
	root, cwd := IsolateXDG(t)
	cfgPath := WriteProviderConfig(t, root, o.ConfigExtra, map[string]string{"fake": bin})
	e := &Env{T: t, Domtest: bin, Config: cfgPath, Data: filepath.Join(root, "data", "dom"), Cwd: cwd,
		Adapter: &fakeprovider.Adapter{RefuseFullAccess: o.RefuseFullAccess}}
	e.Engine = e.NewEngine(o)
	// Stop leftover turns so no runner writes into the directory being removed.
	t.Cleanup(func() {
		ctx := context.Background()
		list, _ := e.Engine.ListSessions(ctx, engine.ListFilter{})
		for _, s := range list {
			if s.LatestStatus == store.StatusRunning {
				_, _ = e.Engine.CancelTurn(ctx, engine.CancelRequest{SessionID: s.Session.ID, NoCascade: true})
			}
		}
	})
	return e
}

// WriteProviderConfig writes <root>/config/dom/config.toml with extra header
// lines followed by [providers.<name>] binary entries.
func WriteProviderConfig(t testing.TB, root, extra string, binaries map[string]string) string {
	t.Helper()
	cfgDir := filepath.Join(root, "config", "dom")
	if err := os.MkdirAll(cfgDir, 0o700); err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	if extra != "" {
		b.WriteString(extra)
		b.WriteString("\n")
	}
	names := make([]string, 0, len(binaries))
	for name := range binaries {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		b.WriteString("[providers." + name + "]\n")
		b.WriteString("binary = " + quote(binaries[name]) + "\n")
	}
	cfgPath := filepath.Join(cfgDir, "config.toml")
	if err := os.WriteFile(cfgPath, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	return cfgPath
}

func quote(s string) string { return `"` + strings.ReplaceAll(s, `\`, `\\`) + `"` }

// NewEngine opens another engine over the same directories.
func (e *Env) NewEngine(o Options) *engine.Engine {
	e.T.Helper()
	runner := o.RunnerPath
	if runner == "" {
		runner = e.Domtest
	}
	getenv := os.Getenv
	if o.Caller != nil {
		caller := o.Caller
		getenv = func(k string) string { return caller[k] }
	}
	grace := o.Grace
	if grace < 0 {
		grace = 0
	}
	eng, err := engine.Open(engine.Options{
		Registry:     fakeprovider.Registry(e.Adapter),
		RunnerPath:   runner,
		Getenv:       getenv,
		Now:          o.Now,
		Grace:        grace,
		PollInterval: 20 * time.Millisecond,
	})
	if err != nil {
		e.T.Fatalf("open engine: %v", err)
	}
	return eng
}

// Dir makes another canonical working directory.
func (e *Env) Dir(name string) string {
	e.T.Helper()
	p := filepath.Join(e.Cwd, "..", name)
	if err := os.MkdirAll(p, 0o700); err != nil {
		e.T.Fatal(err)
	}
	real, err := filepath.EvalSymlinks(p)
	if err != nil {
		e.T.Fatal(err)
	}
	return real
}
