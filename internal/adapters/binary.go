package adapters

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/kshitijskumar/dom/internal/errs"
	"github.com/kshitijskumar/dom/internal/provider"
)

var defaultProbeTimeout = 5 * time.Second

// defaultSearchDirs returns fallback directories checked when a binary is not
// found on PATH (for example in GUI Desktop/IDE environments with minimal PATH).
func defaultSearchDirs() []string {
	var dirs []string
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		dirs = append(dirs,
			filepath.Join(home, ".local", "bin"),
			filepath.Join(home, ".claude", "local"),
			filepath.Join(home, ".npm-global", "bin"),
			filepath.Join(home, ".nvm", "current", "bin"),
			filepath.Join(home, ".volta", "bin"),
			filepath.Join(home, ".bun", "bin"),
			filepath.Join(home, "bin"),
		)
	}
	dirs = append(dirs,
		"/opt/homebrew/bin",
		"/usr/local/bin",
		"/usr/bin",
	)
	return dirs
}

func isExecutable(path string) error {
	st, err := os.Stat(path)
	if err != nil {
		return err
	}
	if st.IsDir() {
		return fmt.Errorf("%q is a directory", path)
	}
	if st.Mode()&0o111 == 0 {
		return fmt.Errorf("%q is not executable", path)
	}
	return nil
}

// findBinary resolves a provider CLI executable with strict precedence:
// explicit config override (fail-fast if invalid), PATH lookup, then fallback
// install directories.
func findBinary(name, override string, extraDirs []string) (string, error) {
	if override != "" {
		if err := isExecutable(override); err != nil {
			return "", fmt.Errorf("configured %s binary %q is invalid: %w (check [providers.%s] binary in config)", name, override, err, name)
		}
		abs, err := filepath.Abs(override)
		if err != nil {
			return "", fmt.Errorf("resolve configured %s binary %q: %w", name, override, err)
		}
		return abs, nil
	}
	if p, err := exec.LookPath(name); err == nil {
		return p, nil
	}
	dirs := append(defaultSearchDirs(), extraDirs...)
	for _, dir := range dirs {
		candidate := filepath.Join(dir, name)
		if err := isExecutable(candidate); err == nil {
			return candidate, nil
		}
	}
	return "", fmt.Errorf("%s binary not found in PATH or standard install directories (%s); install %s or set [providers.%s] binary in config",
		name, strings.Join(dirs, ", "), name, name)
}

// runProbe executes a short-lived non-interactive subprocess probe with stdin
// bound to /dev/null and bounded timeout.
func runProbe(ctx context.Context, binary string, args ...string) (stdout, stderr []byte, exitCode int, err error) {
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, defaultProbeTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, args...)
	cmd.Stdin = nil
	cmd.WaitDelay = time.Second
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	err = cmd.Run()
	if err == nil {
		return outBuf.Bytes(), errBuf.Bytes(), 0, nil
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return outBuf.Bytes(), errBuf.Bytes(), ee.ExitCode(), err
	}
	return outBuf.Bytes(), errBuf.Bytes(), -1, err
}

func checkReadyAuth(ctx context.Context, name, override, loginHint string, checkCap func(context.Context, string) error, authArgs ...string) ([]byte, error) {
	bin, err := findBinary(name, override, nil)
	if err != nil {
		return nil, err
	}
	if err := checkCap(ctx, bin); err != nil {
		return nil, err
	}
	stdout, stderr, code, err := runProbe(ctx, bin, authArgs...)
	if code == -1 && err != nil {
		return nil, fmt.Errorf("%s auth status probe failed: %w", name, err)
	}
	if err != nil || code != 0 {
		detail := strings.TrimSpace(string(stderr))
		if detail == "" {
			detail = strings.TrimSpace(string(stdout))
		}
		return nil, fmt.Errorf("%s is not authenticated (exit %d: %s); run `%s`", name, code, detail, loginHint)
	}
	return stdout, nil
}

type capKey struct {
	path    string
	modTime int64
	size    int64
}

// capabilityCache caches definite capability probe results keyed by binary path,
// modification time, and file size. Execution errors are never cached.
type capabilityCache struct {
	mu      sync.Mutex
	entries map[capKey][]string
}

func (c *capabilityCache) check(ctx context.Context, binary string, probe func(context.Context, string) ([]string, error)) ([]string, error) {
	st, err := os.Stat(binary)
	if err != nil {
		return nil, err
	}
	key := capKey{
		path:    binary,
		modTime: st.ModTime().UnixNano(),
		size:    st.Size(),
	}
	c.mu.Lock()
	if c.entries != nil {
		if missing, ok := c.entries[key]; ok {
			out := append([]string(nil), missing...)
			c.mu.Unlock()
			return out, nil
		}
	}
	c.mu.Unlock()

	missing, err := probe(ctx, binary)
	if err != nil {
		return nil, err
	}

	c.mu.Lock()
	if c.entries == nil {
		c.entries = make(map[capKey][]string)
	}
	c.entries[key] = append([]string(nil), missing...)
	c.mu.Unlock()
	return missing, nil
}

var (
	authPatterns = []string{
		"not logged in",
		"not signed in",
		"unauthenticated",
		"401 unauthorized",
		"missing bearer",
		"invalid api key",
		"authentication failed",
		"please run /login",
		"claude auth login",
		"agy login",
		"codex login",
	}
	rateLimitPatterns = []string{
		"rate limit",
		"rate_limit",
		"http 429",
		"status 429",
		"status code 429",
		"error 429",
		"429 too many",
		"too many requests",
		"quota exceeded",
		"resource_exhausted",
		"overloaded_error",
	}
)

func classifyCommon(combinedLower string) errs.FailureReason {
	for _, pat := range authPatterns {
		if strings.Contains(combinedLower, pat) {
			return errs.ReasonAuthFailed
		}
	}
	for _, pat := range rateLimitPatterns {
		if strings.Contains(combinedLower, pat) {
			return errs.ReasonRateLimited
		}
	}
	return errs.ReasonCLIError
}

func combineFailureText(stderrTail []byte, r provider.Result) string {
	return strings.ToLower(string(stderrTail) + "\n" + r.ErrorDetail)
}

func probeMissingFlags(ctx context.Context, label, binary string, probeArgs []string, required ...string) ([]string, error) {
	stdout, stderr, code, err := runProbe(ctx, binary, probeArgs...)
	if err != nil || code != 0 {
		return nil, fmt.Errorf("%s failed (exit %d): %s: %w", label, code, strings.TrimSpace(string(stderr)), err)
	}
	return missingFlags(string(stdout)+"\n"+string(stderr), required...), nil
}

func missingFlags(helpText string, required ...string) []string {
	var missing []string
	for _, f := range required {
		if !hasFlagToken(helpText, f) {
			missing = append(missing, f)
		}
	}
	return missing
}

func hasFlagToken(helpText, flag string) bool {
	offset := 0
	for {
		idx := strings.Index(helpText[offset:], flag)
		if idx < 0 {
			return false
		}
		start := offset + idx
		end := start + len(flag)
		beforeOK := start == 0 || isFlagLeadingBoundary(helpText[start-1])
		afterOK := end == len(helpText) || isFlagTrailingBoundary(helpText[end])
		if beforeOK && afterOK {
			return true
		}
		offset = start + len(flag)
	}
}

func isFlagLeadingBoundary(b byte) bool {
	switch b {
	case ' ', '\t', '\n', '\r', '(', '[', ',':
		return true
	}
	return false
}

func isFlagTrailingBoundary(b byte) bool {
	switch b {
	case ' ', '\t', '\n', '\r', ',', '=', ')', ']':
		return true
	}
	return false
}
