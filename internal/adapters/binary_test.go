package adapters

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kshitijskumar/dom/internal/errs"
	"github.com/kshitijskumar/dom/internal/policy"
	"github.com/kshitijskumar/dom/internal/testutil"
)

func buildMockCLI(t testing.TB) string {
	t.Helper()
	return testutil.BuildBinary(t, "mockcli", "./testdata/mockcli")
}

func buildDomBinary(t testing.TB) string {
	t.Helper()
	return testutil.BuildBinary(t, "dom", "github.com/kshitijskumar/dom/cmd/dom")
}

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
	testutil.Cleanup()
	os.Exit(code)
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
	if err := c.checkRequiredFlags(context.Background(), bin, policy.ReadOnly, false); err != nil {
		t.Fatalf("first check failed: %v", err)
	}
	if got := readCount(); got != 1 {
		t.Fatalf("probe count = %d, want 1", got)
	}

	// Second call (even for a different tier) hits raw --help cache.
	if err := c.checkRequiredFlags(context.Background(), bin, policy.WorkspaceWrite, false); err != nil {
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
	if err := c.checkRequiredFlags(context.Background(), bin, policy.ReadOnly, false); err != nil {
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
	if err := c.checkRequiredFlags(context.Background(), bin, policy.ReadOnly, false); err == nil {
		t.Fatal("expected error on non-zero --help exit")
	}
	if got := readCount(); got != 3 {
		t.Fatalf("probe count after error = %d, want 3", got)
	}
	t.Setenv("MOCKCLI_HELP_EXIT", "")
	if err := c.checkRequiredFlags(context.Background(), bin, policy.ReadOnly, false); err != nil {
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
	if err := c.checkRequiredFlags(ctxTimeout, bin, policy.ReadOnly, false); err == nil {
		t.Fatal("expected timeout error")
	}
	t.Setenv("MOCKCLI_HELP_SLEEP_MS", "")
	if err := c.checkRequiredFlags(context.Background(), bin, policy.ReadOnly, false); err != nil {
		t.Fatalf("expected recovery after timeout, got: %v", err)
	}

	// Cancelled context must NOT be cached.
	future = future.Add(2 * time.Second)
	if err := os.Chtimes(bin, future, future); err != nil {
		t.Fatal(err)
	}
	ctxCancelled, cancelNow := context.WithCancel(context.Background())
	cancelNow()
	if err := c.checkRequiredFlags(ctxCancelled, bin, policy.ReadOnly, false); err == nil {
		t.Fatal("expected cancelled context error")
	}
	if err := c.checkRequiredFlags(context.Background(), bin, policy.ReadOnly, false); err != nil {
		t.Fatalf("expected recovery after cancelled context, got: %v", err)
	}

	// Cross-tier cache isolation: omitting --settings allows ReadOnly, then rejects
	// WorkspaceWrite and CheckReady using the same cached --help output.
	binNoSettings := copyMockAs(t, "claude")
	countFile2 := filepath.Join(t.TempDir(), "count2.txt")
	t.Setenv("MOCKCLI_HELP_COUNT_FILE", countFile2)
	t.Setenv("MOCKCLI_HELP_OMIT", "--settings")
	c2 := NewClaude()
	if err := c2.checkRequiredFlags(context.Background(), binNoSettings, policy.ReadOnly, false); err != nil {
		t.Fatalf("ReadOnly without --settings should succeed, got: %v", err)
	}
	if err := c2.checkRequiredFlags(context.Background(), binNoSettings, policy.WorkspaceWrite, false); err == nil {
		t.Fatal("WorkspaceWrite without --settings should fail despite cached ReadOnly success")
	}
	if err := c2.checkRequiredFlags(context.Background(), binNoSettings, policy.TierUnset, true); err == nil {
		t.Fatal("CheckReady union without --settings should fail")
	}
	b2, err := os.ReadFile(countFile2)
	if err != nil {
		t.Fatal(err)
	}
	if lines := strings.Split(strings.TrimSpace(string(b2)), "\n"); len(lines) != 1 {
		t.Fatalf("expected 1 cached --help exec across 3 tier checks, got %d", len(lines))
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
	_, _, code, err := runProbe(ctx, bin, "--help")
	if !errors.Is(err, context.DeadlineExceeded) || code != -1 {
		t.Fatalf("got (code=%d, err=%v), want (-1, context.DeadlineExceeded)", code, err)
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
	help := strings.Join([]string{
		"Usage:",
		"  --print-timeout <sec>",
		"  --output-format=json",
		"  -p, --settings <json>",
		"      --skip-git-repo-check",
		"  --restricted                          Restricts tools using --tools",
		"                                        and --strict-mcp-config in prose",
	}, "\n")
	missing := missingFlags(help, "--print", "--output-format", "--settings", "--skip-git-repo-check", "--tools", "--strict-mcp-config")
	wantMissing := []string{"--print", "--tools", "--strict-mcp-config"}
	if len(missing) != len(wantMissing) {
		t.Fatalf("missingFlags = %v, want %v", missing, wantMissing)
	}
	for i := range wantMissing {
		if missing[i] != wantMissing[i] {
			t.Fatalf("missingFlags = %v, want %v", missing, wantMissing)
		}
	}
	helpWithAll := help + "\n  --print <prompt>\n  --tools <list>\n  --strict-mcp-config\n"
	if got := missingFlags(helpWithAll, "--print", "--output-format", "--settings", "--skip-git-repo-check", "--tools", "--strict-mcp-config"); len(got) != 0 {
		t.Fatalf("missingFlags with all flags = %v, want empty", got)
	}
}
