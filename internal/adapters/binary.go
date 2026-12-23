package adapters

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/kshitijskumar/dom/internal/platform"
)

var (
	defaultProbeTimeout          = 5 * time.Second
	defaultDiscoveryProbeTimeout = 15 * time.Second
)

// findBinary resolves a provider CLI executable with strict precedence:
// explicit config override (fail-fast if invalid), PATH lookup, then fallback
// install directories.
func findBinary(name, override string, extraDirs ...string) (string, error) {
	if override != "" {
		if !platform.IsExecutable(override) {
			return "", fmt.Errorf("configured %s binary %q is not an executable file (check [providers.%s] binary in config)", name, override, name)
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
	dirs := append(platform.BinarySearchDirs(), extraDirs...)
	for _, dir := range dirs {
		for _, candidate := range platform.ExecutableCandidates(dir, name) {
			if platform.IsExecutable(candidate) {
				return candidate, nil
			}
		}
	}
	return "", fmt.Errorf("%s binary not found in PATH or standard install directories (%s); install %s or set [providers.%s] binary in config",
		name, strings.Join(dirs, ", "), name, name)
}

// runProbe executes a short-lived non-interactive subprocess probe with stdin
// bound to /dev/null and bounded timeout.
func runProbe(ctx context.Context, binary string, args ...string) (stdout, stderr []byte, exitCode int, err error) {
	return runProbeWithTimeout(ctx, defaultProbeTimeout, binary, args...)
}

// runProbeWithTimeout executes a non-interactive subprocess probe with an
// explicit timeout and stdin bound to /dev/null.
func runProbeWithTimeout(ctx context.Context, timeout time.Duration, binary string, args ...string) (stdout, stderr []byte, exitCode int, err error) {
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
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
	if ctx.Err() != nil {
		return outBuf.Bytes(), errBuf.Bytes(), -1, fmt.Errorf("%w: %w", ctx.Err(), err)
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return outBuf.Bytes(), errBuf.Bytes(), ee.ExitCode(), err
	}
	return outBuf.Bytes(), errBuf.Bytes(), -1, err
}

func checkReadyAuth(ctx context.Context, name, override, loginHint string, findBin func(string) (string, error), checkCap func(context.Context, string) error, authArgs ...string) ([]byte, error) {
	bin, err := findBin(override)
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

func probeFailure(cmd string, code int, stderr []byte, err error) error {
	if detail := strings.TrimSpace(string(stderr)); detail != "" {
		if err != nil {
			return fmt.Errorf("%s failed (exit %d: %s): %w", cmd, code, detail, err)
		}
		return fmt.Errorf("%s failed (exit %d): %s", cmd, code, detail)
	}
	if err != nil {
		return fmt.Errorf("%s failed (exit %d): %w", cmd, code, err)
	}
	return fmt.Errorf("%s failed (exit %d)", cmd, code)
}
