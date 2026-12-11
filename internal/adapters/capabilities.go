package adapters

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync"

	"github.com/kshitijskumar/dom/internal/provider"
)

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

func errMissingFlags(providerName, binary, upgradeHint string, missing []string) error {
	return fmt.Errorf("%s binary %q lacks required flags (%s); %s or select another provider/permission tier: %w",
		providerName, binary, strings.Join(missing, ", "), upgradeHint, provider.ErrTierUnsupported)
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
