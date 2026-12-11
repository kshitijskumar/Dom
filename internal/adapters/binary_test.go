package adapters

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kshitijskumar/dom/internal/errs"
)

type cachedBinary struct {
	name string
	pkg  string

	once sync.Once
	dir  string
	bin  string
	err  error
}

func (b *cachedBinary) build(t testing.TB) string {
	t.Helper()
	b.once.Do(func() {
		b.dir, b.err = os.MkdirTemp("", b.name+"-bin-")
		if b.err != nil {
			return
		}
		b.bin = filepath.Join(b.dir, b.name)
		cmd := exec.Command("go", "build", "-o", b.bin, b.pkg)
		if out, err := cmd.CombinedOutput(); err != nil {
			b.err = &buildErr{err: err, out: string(out)}
		}
	})
	if b.err != nil {
		t.Fatalf("build %s: %v", b.name, b.err)
	}
	return b.bin
}

func (b *cachedBinary) cleanup() {
	if b.dir != "" {
		os.RemoveAll(b.dir)
	}
}

var (
	mockCLIBinary = cachedBinary{name: "mockcli", pkg: "./testdata/mockcli"}
	domCLIBinary  = cachedBinary{name: "dom", pkg: "github.com/kshitijskumar/dom/cmd/dom"}
)

func buildMockCLI(t testing.TB) string   { return mockCLIBinary.build(t) }
func buildDomBinary(t testing.TB) string { return domCLIBinary.build(t) }

type buildErr struct {
	err error
	out string
}

func (e *buildErr) Error() string { return e.err.Error() + "\n" + e.out }

// copyMockAs copies mockcli into a fresh temp directory with the given name so
// its path/mtime/size can be mutated independently per test.
func copyMockAs(t testing.TB, name string) string {
	t.Helper()
	src := buildMockCLI(t)
	data, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(dst, data, 0o755); err != nil {
		t.Fatal(err)
	}
	return dst
}

func TestMain(m *testing.M) {
	code := m.Run()
	mockCLIBinary.cleanup()
	domCLIBinary.cleanup()
	os.Exit(code)
}

func setupIsolatedTestEnv(t *testing.T) (root, cwd string) {
	t.Helper()
	root = t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(root, "data"))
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

func TestFindBinaryPrecedenceAndErrors(t *testing.T) {
	dir := t.TempDir()
	fakeHome := filepath.Join(dir, "home")
	t.Setenv("HOME", fakeHome)

	overrideBin := filepath.Join(dir, "override-bin")
	pathDir := filepath.Join(dir, "pathdir")
	localBinDir := filepath.Join(fakeHome, ".local", "bin")
	nvmOldDir := filepath.Join(fakeHome, ".nvm", "versions", "node", "v20.2.0", "bin")
	nvmNewDir := filepath.Join(fakeHome, ".nvm", "versions", "node", "v22.10.0", "bin")
	pnpmDir := filepath.Join(fakeHome, ".local", "share", "pnpm")
	for _, d := range []string{pathDir, localBinDir, nvmOldDir, nvmNewDir, pnpmDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	writeExec := func(p string) {
		if err := os.WriteFile(p, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	writeExec(overrideBin)
	pathBin := filepath.Join(pathDir, "testcli-unique-dom")
	writeExec(pathBin)
	fallbackBin := filepath.Join(localBinDir, "testcli-unique-dom")
	writeExec(fallbackBin)
	writeExec(filepath.Join(nvmOldDir, "nvm-cli-dom"))
	nvmNewBin := filepath.Join(nvmNewDir, "nvm-cli-dom")
	writeExec(nvmNewBin)
	pnpmBin := filepath.Join(pnpmDir, "pnpm-cli-dom")
	writeExec(pnpmBin)

	// 1. Explicit override wins over PATH and fallback dirs.
	t.Setenv("PATH", pathDir)
	got, err := findBinary("testcli-unique-dom", overrideBin)
	if err != nil {
		t.Fatalf("override lookup failed: %v", err)
	}
	if got != overrideBin {
		t.Fatalf("got %q, want %q", got, overrideBin)
	}

	// 1b. Relative override is resolved to an absolute path.
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	relOverride, err := filepath.Rel(cwd, overrideBin)
	if err != nil {
		t.Fatal(err)
	}
	gotRel, err := findBinary("testcli-unique-dom", relOverride)
	if err != nil {
		t.Fatalf("relative override lookup failed: %v", err)
	}
	if !filepath.IsAbs(gotRel) || gotRel != overrideBin {
		t.Fatalf("relative override resolved to %q, want absolute %q", gotRel, overrideBin)
	}

	// 2. Invalid/non-executable override fails immediately without falling back to PATH.
	nonExec := filepath.Join(dir, "not-exec")
	if err := os.WriteFile(nonExec, []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{filepath.Join(dir, "does-not-exist"), nonExec, dir} {
		if got, err := findBinary("testcli-unique-dom", bad); err == nil {
			t.Fatalf("expected error for bad override %q, got %q", bad, got)
		} else if !strings.Contains(err.Error(), "[providers.testcli-unique-dom] binary") {
			t.Errorf("error %q missing config override hint", err)
		}
	}

	// 3. PATH lookup succeeds when override is empty.
	got, err = findBinary("testcli-unique-dom", "")
	if err != nil {
		t.Fatalf("PATH lookup failed: %v", err)
	}
	if got != pathBin {
		t.Fatalf("got %q, want %q", got, pathBin)
	}

	// 4. Fallback directory lookup succeeds when PATH is empty (GUI Desktop scenario).
	t.Setenv("PATH", "")
	got, err = findBinary("testcli-unique-dom", "")
	if err != nil {
		t.Fatalf("fallback lookup failed: %v", err)
	}
	if got != fallbackBin {
		t.Fatalf("got %q, want %q", got, fallbackBin)
	}

	// 4b. NVM version directories are searched newest-first and pnpm dirs are included.
	gotNvm, err := findBinary("nvm-cli-dom", "")
	if err != nil {
		t.Fatalf("nvm fallback lookup failed: %v", err)
	}
	if gotNvm != nvmNewBin {
		t.Fatalf("nvm lookup got %q, want newest %q", gotNvm, nvmNewBin)
	}
	gotPnpm, err := findBinary("pnpm-cli-dom", "")
	if err != nil {
		t.Fatalf("pnpm fallback lookup failed: %v", err)
	}
	if gotPnpm != pnpmBin {
		t.Fatalf("pnpm lookup got %q, want %q", gotPnpm, pnpmBin)
	}

	// 5. Missing binary returns actionable error naming override config key.
	_, err = findBinary("missing-dom-cli-xyz", "")
	if err == nil {
		t.Fatal("expected error for missing binary")
	}
	if !strings.Contains(err.Error(), "[providers.missing-dom-cli-xyz] binary") {
		t.Errorf("missing binary error %q does not name config override", err)
	}
}

func TestCapabilityCacheHitInvalidateAndNoCacheOnError(t *testing.T) {
	bin := copyMockAs(t, "claude")
	countFile := filepath.Join(t.TempDir(), "count.txt")
	t.Setenv("MOCKCLI_HELP_COUNT_FILE", countFile)

	readCount := func() int {
		b, err := os.ReadFile(countFile)
		if err != nil {
			return 0
		}
		lines := strings.Split(strings.TrimSpace(string(b)), "\n")
		if len(lines) == 1 && lines[0] == "" {
			return 0
		}
		return len(lines)
	}

	c := NewClaude()

	// First call executes probe.
	if err := c.checkReadOnlyCap(context.Background(), bin); err != nil {
		t.Fatalf("first check failed: %v", err)
	}
	if got := readCount(); got != 1 {
		t.Fatalf("probe count = %d, want 1", got)
	}

	// Second call hits cache.
	if err := c.checkReadOnlyCap(context.Background(), bin); err != nil {
		t.Fatalf("second check failed: %v", err)
	}
	if got := readCount(); got != 1 {
		t.Fatalf("probe count after cache hit = %d, want 1", got)
	}

	// Mutating mtime invalidates cache.
	future := time.Now().Add(2 * time.Second)
	if err := os.Chtimes(bin, future, future); err != nil {
		t.Fatal(err)
	}
	if err := c.checkReadOnlyCap(context.Background(), bin); err != nil {
		t.Fatalf("post-chtimes check failed: %v", err)
	}
	if got := readCount(); got != 2 {
		t.Fatalf("probe count after mtime change = %d, want 2", got)
	}

	// Non-zero exit error must NOT be cached.
	future = future.Add(2 * time.Second)
	if err := os.Chtimes(bin, future, future); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MOCKCLI_HELP_EXIT", "1")
	if err := c.checkReadOnlyCap(context.Background(), bin); err == nil {
		t.Fatal("expected error on non-zero --help exit")
	}
	if got := readCount(); got != 3 {
		t.Fatalf("probe count after error = %d, want 3", got)
	}
	t.Setenv("MOCKCLI_HELP_EXIT", "")
	if err := c.checkReadOnlyCap(context.Background(), bin); err != nil {
		t.Fatalf("expected recovery after transient error, got: %v", err)
	}
	if got := readCount(); got != 4 {
		t.Fatalf("probe count after recovery = %d, want 4", got)
	}

	// Timeout error must NOT be cached.
	future = future.Add(2 * time.Second)
	if err := os.Chtimes(bin, future, future); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MOCKCLI_HELP_SLEEP_MS", "500")
	ctxTimeout, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if err := c.checkReadOnlyCap(ctxTimeout, bin); err == nil {
		t.Fatal("expected timeout error")
	}
	t.Setenv("MOCKCLI_HELP_SLEEP_MS", "")
	if err := c.checkReadOnlyCap(context.Background(), bin); err != nil {
		t.Fatalf("expected recovery after timeout, got: %v", err)
	}

	// Cancelled context must NOT be cached.
	future = future.Add(2 * time.Second)
	if err := os.Chtimes(bin, future, future); err != nil {
		t.Fatal(err)
	}
	ctxCancelled, cancelNow := context.WithCancel(context.Background())
	cancelNow()
	if err := c.checkReadOnlyCap(ctxCancelled, bin); err == nil {
		t.Fatal("expected cancelled context error")
	}
	if err := c.checkReadOnlyCap(context.Background(), bin); err != nil {
		t.Fatalf("expected recovery after cancelled context, got: %v", err)
	}
}

func TestClassifyCommonAvoidsBare429FalsePositives(t *testing.T) {
	for _, nonRateLimit := range []string{
		"crash at main.go:429",
		"worker pid 14290 exited unexpectedly",
		"request id 8f429a failed",
		"overloaded_error: anthropic servers overloaded",
	} {
		if got := classifyCommon(nonRateLimit); got != errs.ReasonCLIError {
			t.Errorf("classifyCommon(%q) = %q, want %q", nonRateLimit, got, errs.ReasonCLIError)
		}
	}
	for _, rateLimit := range []string{
		"http 429 from upstream",
		"received status 429",
		"status code 429",
		"error 429: retry later",
		"429 too many requests",
	} {
		if got := classifyCommon(rateLimit); got != errs.ReasonRateLimited {
			t.Errorf("classifyCommon(%q) = %q, want %q", rateLimit, got, errs.ReasonRateLimited)
		}
	}
}

func TestRunProbeCapsLongParentDeadline(t *testing.T) {
	bin := copyMockAs(t, "claude")
	t.Setenv("MOCKCLI_HELP_SLEEP_MS", "500")
	orig := defaultProbeTimeout
	defaultProbeTimeout = 50 * time.Millisecond
	t.Cleanup(func() { defaultProbeTimeout = orig })

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	start := time.Now()
	_, _, _, err := runProbe(ctx, bin, "--help")
	if err == nil {
		t.Fatal("expected probe timeout under long parent deadline")
	}
	if elapsed := time.Since(start); elapsed > 400*time.Millisecond {
		t.Fatalf("probe took %v, expected cap near %v", elapsed, defaultProbeTimeout)
	}
}

func TestRunProbeWaitDelayDoesNotHangOnGrandchildPipe(t *testing.T) {
	script := filepath.Join(t.TempDir(), "grandchild.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nsleep 30 &\nexec sleep 30\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, _, _, err := runProbe(ctx, script)
	if err == nil {
		t.Fatal("expected timeout error from grandchild probe")
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("runProbe hung for %v despite WaitDelay", elapsed)
	}
}

func TestMissingFlagsTokenBoundaries(t *testing.T) {
	help := "Usage:\n  --print-timeout <sec>\n  --output-format=json\n  -p, --settings <json>\n"
	missing := missingFlags(help, "--print", "--output-format", "--settings")
	if len(missing) != 1 || missing[0] != "--print" {
		t.Fatalf("missingFlags = %v, want [--print]", missing)
	}
	helpWithPrint := help + "  --print <prompt>\n"
	if got := missingFlags(helpWithPrint, "--print", "--output-format", "--settings"); len(got) != 0 {
		t.Fatalf("missingFlags with --print = %v, want empty", got)
	}
}
