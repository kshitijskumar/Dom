package cli

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/kshitijskumar/dom/internal/config"
	"github.com/kshitijskumar/dom/internal/provider"
)

//go:embed assets
var assets embed.FS

func asset(name string) []byte {
	b, err := assets.ReadFile("assets/" + name)
	if err != nil {
		panic(err) // the embedded files are part of the binary
	}
	return b
}

// harness is a coding tool dom registers itself with.
type harness struct {
	name       string   // "claude" | "agy": also the provider name and the flag name
	label      string   // display name
	configDirs []string // detection: any of these exists
	mcpFile    string   // read, never written, to see the current dom entry
	skillDir   string   // dom-owned skill directory
	skill      []byte   // embedded SKILL.md
	addArgs    func(domPath string) []string
	removeArgs []string
	// replace is true when add fails if the entry exists, so a changed
	// entry must be removed first.
	replace bool
}

// mcpEntry is the part of a registered MCP server entry dom inspects.
type mcpEntry struct {
	Command  string   `json:"command"`
	Args     []string `json:"args"`
	Disabled bool     `json:"disabled"`
}

func harnesses(home string, getenv func(string) string) []harness {
	claudeDir := filepath.Join(home, ".claude")
	claudeJSON := filepath.Join(home, ".claude.json")
	if d := getenv("CLAUDE_CONFIG_DIR"); d != "" && filepath.IsAbs(d) {
		claudeDir = d
		claudeJSON = filepath.Join(d, ".claude.json")
	}
	gemini := filepath.Join(home, ".gemini")
	return []harness{
		{
			name:       "claude",
			label:      "Claude Code",
			configDirs: []string{claudeDir},
			mcpFile:    claudeJSON,
			skillDir:   filepath.Join(claudeDir, "skills", "dom-routing"),
			skill:      asset("claude/SKILL.md"),
			addArgs: func(domPath string) []string {
				j, _ := json.Marshal(map[string]any{"type": "stdio", "command": domPath, "args": []string{"mcp"}})
				return []string{"mcp", "add-json", "--scope", "user", "dom", string(j)}
			},
			removeArgs: []string{"mcp", "remove", "--scope", "user", "dom"},
			replace:    true,
		},
		{
			name:       "agy",
			label:      "Antigravity",
			configDirs: []string{filepath.Join(gemini, "config"), filepath.Join(gemini, "antigravity-cli")},
			mcpFile:    filepath.Join(gemini, "config", "mcp_config.json"),
			skillDir:   filepath.Join(gemini, "config", "skills", "dom-routing"),
			skill:      asset("agy/SKILL.md"),
			addArgs:    func(domPath string) []string { return []string{"mcp", "add", "dom", domPath, "mcp"} },
			removeArgs: []string{"mcp", "remove", "dom"},
		},
	}
}

// entry reads the dom entry from the harness's MCP file. A missing or empty
// file has none.
func (h harness) entry() (e mcpEntry, found bool, err error) {
	b, err := os.ReadFile(h.mcpFile)
	if errors.Is(err, fs.ErrNotExist) {
		return e, false, nil
	}
	if err != nil {
		return e, false, err
	}
	if len(strings.TrimSpace(string(b))) == 0 {
		return e, false, nil
	}
	var doc struct {
		Servers map[string]json.RawMessage `json:"mcpServers"`
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		return e, false, fmt.Errorf("%s is not valid JSON: %w", h.mcpFile, err)
	}
	raw, ok := doc.Servers["dom"]
	if !ok {
		return e, false, nil
	}
	if err := json.Unmarshal(raw, &e); err != nil {
		return e, false, fmt.Errorf("%s: dom entry: %w", h.mcpFile, err)
	}
	return e, true, nil
}

// binary locates the harness CLI through the provider adapter, so
// [providers.<name>] binary governs it too.
func (h harness) binary(reg provider.Registry, cfg config.Config) (string, error) {
	a, ok := reg[h.name]
	if !ok {
		return "", fmt.Errorf("no %s adapter registered", h.name)
	}
	return a.FindBinary(cfg.Providers[h.name].Binary)
}

func (h harness) detected(reg provider.Registry, cfg config.Config) bool {
	for _, d := range h.configDirs {
		if st, err := os.Stat(d); err == nil && st.IsDir() {
			return true
		}
	}
	_, err := h.binary(reg, cfg)
	return err == nil
}

// matches reports whether e is an enabled registration of the dom at domPath.
func (e mcpEntry) matches(domPath string) bool {
	return e.Command == domPath && len(e.Args) == 1 && e.Args[0] == "mcp" && !e.Disabled
}

// currentHome is the user's home directory.
func currentHome() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return "", fmt.Errorf("cannot determine the home directory: %v", err)
	}
	return home, nil
}

// domExecutable is the absolute path of the running dom with symlinks resolved.
func domExecutable() (string, error) {
	p, err := os.Executable()
	if err != nil {
		return "", err
	}
	p, err = filepath.EvalSymlinks(p)
	if err != nil {
		return "", err
	}
	if !filepath.IsAbs(p) {
		return "", fmt.Errorf("dom path %q is not absolute", p)
	}
	return p, nil
}

// runHarness runs a harness CLI with an argv array and returns its combined output.
func runHarness(bin string, args []string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, bin, args...).CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

// argvString renders an argv for display.
func argvString(bin string, args []string) string {
	parts := []string{bin}
	for _, a := range args {
		if a == "" || strings.ContainsAny(a, " \t\"'{}") {
			a = "'" + strings.ReplaceAll(a, "'", `'\''`) + "'"
		}
		parts = append(parts, a)
	}
	return strings.Join(parts, " ")
}
