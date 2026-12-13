package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
)

// handleMCP emulates `claude mcp add-json/remove --scope user` and
// `agy mcp add/remove` on the real configuration file locations, mirroring
// the exit codes of claude 2.1.288 and agy 1.5.30. MOCKCLI_MCP_LOG appends
// every argv as a JSON line; MOCKCLI_MCP_EXIT=<n> makes the call fail.
func handleMCP(provider string, args []string) int {
	if f := os.Getenv("MOCKCLI_MCP_LOG"); f != "" {
		if fh, err := os.OpenFile(f, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600); err == nil {
			b, _ := json.Marshal(append([]string{provider, "mcp"}, args...))
			_, _ = fh.Write(append(b, '\n'))
			_ = fh.Close()
		}
	}
	if n, err := strconv.Atoi(os.Getenv("MOCKCLI_MCP_EXIT")); err == nil && n != 0 {
		fmt.Fprintln(os.Stderr, "mock mcp failure")
		return n
	}
	home, _ := os.UserHomeDir()
	var path string
	switch provider {
	case "claude":
		dir := home
		if d := os.Getenv("CLAUDE_CONFIG_DIR"); d != "" {
			dir = d
		}
		path = filepath.Join(dir, ".claude.json")
	default:
		path = filepath.Join(home, ".gemini", "config", "mcp_config.json")
	}

	doc := map[string]any{}
	if b, err := os.ReadFile(path); err == nil && len(b) > 0 {
		if err := json.Unmarshal(b, &doc); err != nil {
			fmt.Fprintln(os.Stderr, "invalid config file:", err)
			return 1
		}
	}
	servers, _ := doc["mcpServers"].(map[string]any)
	if servers == nil {
		servers = map[string]any{}
	}

	switch {
	case provider == "claude" && len(args) == 5 && args[0] == "add-json" && args[1] == "--scope" && args[2] == "user":
		if _, ok := servers[args[3]]; ok {
			fmt.Fprintf(os.Stderr, "MCP server %s already exists in user config\n", args[3])
			return 1
		}
		var entry any
		if err := json.Unmarshal([]byte(args[4]), &entry); err != nil {
			fmt.Fprintln(os.Stderr, "invalid JSON:", err)
			return 1
		}
		servers[args[3]] = entry
	case provider == "claude" && len(args) == 4 && args[0] == "remove" && args[1] == "--scope" && args[2] == "user":
		if _, ok := servers[args[3]]; !ok {
			fmt.Fprintf(os.Stderr, "No MCP server found with name: %s\n", args[3])
			return 1
		}
		delete(servers, args[3])
	case provider == "agy" && len(args) >= 3 && args[0] == "add":
		cmdArgs := append([]string{}, args[3:]...)
		servers[args[1]] = map[string]any{"command": args[2], "args": cmdArgs, "disabled": false}
	case provider == "agy" && len(args) == 2 && args[0] == "remove":
		if _, ok := servers[args[1]]; !ok {
			fmt.Fprintf(os.Stderr, "MCP server %s not found\n", args[1])
			return 1
		}
		delete(servers, args[1])
	default:
		fmt.Fprintf(os.Stderr, "unsupported mock mcp command: %v\n", args)
		return 2
	}

	doc["mcpServers"] = servers
	b, _ := json.MarshalIndent(doc, "", "  ")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if err := os.WriteFile(path, b, 0o600); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}
