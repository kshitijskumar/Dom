package adapters

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync"

	"github.com/kshitijskumar/dom/internal/policy"
	"github.com/kshitijskumar/dom/internal/provider"
)

// probeAllTiers asks checkRequiredFlags to verify the union of flags across all tiers.
const probeAllTiers = policy.Tier(-1)

type capKey struct {
	path    string
	modTime int64
	size    int64
	subcmd  string
}

// capabilityCache caches raw exit-0 --help output keyed by binary path,
// modification time, file size, and subcommand. Execution errors are never cached.
type capabilityCache struct {
	mu      sync.Mutex
	entries map[capKey]string
}

func (c *capabilityCache) helpText(ctx context.Context, label, binary string, probeArgs ...string) (string, error) {
	st, err := os.Stat(binary)
	if err != nil {
		return "", err
	}
	key := capKey{
		path:    binary,
		modTime: st.ModTime().UnixNano(),
		size:    st.Size(),
		subcmd:  strings.Join(probeArgs, "\x00"),
	}
	c.mu.Lock()
	if c.entries != nil {
		if text, ok := c.entries[key]; ok {
			c.mu.Unlock()
			return text, nil
		}
	}
	c.mu.Unlock()

	stdout, stderr, code, err := runProbe(ctx, binary, probeArgs...)
	if err != nil || code != 0 {
		return "", fmt.Errorf("%s failed (exit %d): %s: %w", label, code, strings.TrimSpace(string(stderr)), err)
	}
	text := string(stdout) + "\n" + string(stderr)

	c.mu.Lock()
	if c.entries == nil {
		c.entries = make(map[capKey]string)
	}
	c.entries[key] = text
	c.mu.Unlock()
	return text, nil
}

func errUnsupportedFlags(providerName, binary string, missing []string, upgradeHint string) error {
	return fmt.Errorf("%s binary %q lacks required flags (%s); %s or select another provider/permission tier: %w",
		providerName, binary, strings.Join(missing, ", "), upgradeHint, provider.ErrTierUnsupported)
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
