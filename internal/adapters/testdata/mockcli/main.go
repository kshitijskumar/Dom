package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

type scenario struct {
	Record          string   `json:"record,omitempty"`
	Mode            string   `json:"mode,omitempty"`
	SessionID       string   `json:"session_id,omitempty"`
	Progress        []string `json:"progress,omitempty"`
	DelayMs         int      `json:"delay_ms,omitempty"`
	Final           string   `json:"final,omitempty"`
	InputTokens     int64    `json:"input_tokens,omitempty"`
	CacheReadTokens int64    `json:"cache_read_tokens,omitempty"`
	OutputTokens    int64    `json:"output_tokens,omitempty"`
	CostUSD         float64  `json:"cost_usd,omitempty"`
	StderrNoise     string   `json:"stderr_noise,omitempty"`
	ErrorText       string   `json:"error_text,omitempty"`
}

type invocation struct {
	Provider string            `json:"provider"`
	Args     []string          `json:"args"`
	Cwd      string            `json:"cwd"`
	Stdin    string            `json:"stdin"`
	Prompt   string            `json:"prompt"`
	Env      map[string]string `json:"env"`
}

func main() {
	provider := os.Getenv("MOCKCLI_PROVIDER")
	if provider == "" {
		base := filepath.Base(os.Args[0])
		switch {
		case strings.Contains(base, "claude"):
			provider = "claude"
		case strings.Contains(base, "agy"):
			provider = "agy"
		case strings.Contains(base, "codex"):
			provider = "codex"
		default:
			provider = base
		}
	}

	args := os.Args[1:]

	// Handle --help probes.
	if len(args) == 1 && args[0] == "--help" {
		os.Exit(handleHelp(provider, ""))
	}
	if provider == "codex" && len(args) == 2 && args[0] == "exec" && args[1] == "--help" {
		os.Exit(handleHelp(provider, "exec"))
	}
	if provider == "codex" && len(args) == 3 && args[0] == "exec" && args[1] == "resume" && args[2] == "--help" {
		os.Exit(handleHelp(provider, "exec-resume"))
	}

	// Handle auth status probes.
	if provider == "claude" && len(args) >= 2 && args[0] == "auth" && args[1] == "status" {
		os.Exit(handleAuth(provider))
	}
	if provider == "agy" && len(args) >= 2 && args[0] == "login" && args[1] == "--status" {
		os.Exit(handleAuth(provider))
	}
	if provider == "codex" && len(args) >= 2 && args[0] == "login" && args[1] == "status" {
		os.Exit(handleAuth(provider))
	}

	// Read stdin (bounded, should be immediate EOF for agy).
	stdinBytes, _ := io.ReadAll(os.Stdin)
	stdinText := string(stdinBytes)

	promptText := stdinText
	if provider == "agy" {
		for _, a := range args {
			if strings.HasPrefix(a, "--print=") {
				promptText = strings.TrimPrefix(a, "--print=")
				break
			}
		}
	}

	var sc scenario
	if strings.HasPrefix(strings.TrimSpace(promptText), "{") {
		_ = json.Unmarshal([]byte(promptText), &sc)
	}
	if sc.Final == "" {
		sc.Final = "ok:" + promptText
	}

	if sc.Record != "" {
		recordInvocation(sc.Record, provider, args, stdinText, promptText)
	}

	switch provider {
	case "claude":
		os.Exit(runClaude(args, sc))
	case "agy":
		os.Exit(runAgy(args, sc))
	case "codex":
		os.Exit(runCodex(args, sc))
	default:
		fmt.Fprintf(os.Stderr, "unknown mockcli provider %q\n", provider)
		os.Exit(2)
	}
}

func handleHelp(provider, subcommand string) int {
	if f := os.Getenv("MOCKCLI_HELP_COUNT_FILE"); f != "" {
		fh, err := os.OpenFile(f, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err == nil {
			_, _ = fh.WriteString("1\n")
			_ = fh.Close()
		}
	}
	if ms, err := strconv.Atoi(os.Getenv("MOCKCLI_HELP_SLEEP_MS")); err == nil && ms > 0 {
		time.Sleep(time.Duration(ms) * time.Millisecond)
	}
	if codeStr := os.Getenv("MOCKCLI_HELP_EXIT"); codeStr != "" {
		if code, err := strconv.Atoi(codeStr); err == nil && code != 0 {
			fmt.Fprintln(os.Stderr, "mock help error")
			return code
		}
	}

	var flags []string
	switch provider {
	case "claude":
		flags = []string{"--print", "--output-format", "--permission-mode", "--permission-prompts", "--tools", "--strict-mcp-config", "--settings", "--allowedTools", "--disallowedTools", "--dangerously-skip-permissions", "--resume", "--model", "--effort"}
	case "agy":
		flags = []string{"--print", "--output-format", "--settings", "--mode", "--sandbox", "--dangerously-skip-permissions", "--conversation", "--model", "--effort"}
	case "codex":
		switch subcommand {
		case "exec":
			flags = []string{"--sandbox", "--json", "--skip-git-repo-check", "--model", "--config", "--ignore-rules"}
		case "exec-resume":
			flags = []string{"--json", "--skip-git-repo-check", "--model", "--config", "--ignore-rules"}
		default:
			flags = []string{"--ask-for-approval"}
		}
	}

	omit := map[string]bool{}
	for _, s := range strings.Split(os.Getenv("MOCKCLI_HELP_OMIT"), ",") {
		s = strings.TrimSpace(s)
		if s != "" {
			omit[s] = true
		}
	}
	var kept []string
	for _, f := range flags {
		if !omit[f] {
			kept = append(kept, f)
		}
	}
	fmt.Println("Usage:", provider, strings.Join(kept, " "))
	return 0
}

func handleAuth(provider string) int {
	mode := os.Getenv("MOCKCLI_AUTH_MODE")
	switch mode {
	case "", "ok":
		if provider == "claude" {
			fmt.Println(`{"loggedIn":true}`)
		} else {
			fmt.Println("Logged in")
		}
		return 0
	case "trailing":
		if provider == "claude" {
			fmt.Println(`{"loggedIn":true}`)
			fmt.Println("extra trailing notice")
		}
		return 0
	case "logged_out":
		if provider == "claude" {
			fmt.Println(`{"loggedIn":false}`)
			return 0
		}
		fmt.Fprintln(os.Stderr, "Not logged in")
		return 1
	case "invalid_json":
		fmt.Println("not-json")
		return 0
	default:
		fmt.Fprintln(os.Stderr, "Not logged in")
		return 1
	}
}

func recordInvocation(path, provider string, args []string, stdinText, promptText string) {
	cwd, _ := os.Getwd()
	env := map[string]string{}
	for _, kv := range os.Environ() {
		k, v, ok := strings.Cut(kv, "=")
		if ok && strings.HasPrefix(k, "DOM_") {
			env[k] = v
		}
	}
	inv := invocation{
		Provider: provider,
		Args:     args,
		Cwd:      cwd,
		Stdin:    stdinText,
		Prompt:   promptText,
		Env:      env,
	}
	b, _ := json.Marshal(inv)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err == nil {
		_, _ = f.Write(append(b, '\n'))
		_ = f.Close()
	}
}

func argValue(args []string, flag string) string {
	for i := 0; i < len(args)-1; i++ {
		if args[i] == flag {
			return args[i+1]
		}
	}
	return ""
}

func emitJSON(v any) {
	b, _ := json.Marshal(v)
	fmt.Println(string(b))
}

func runClaude(args []string, sc scenario) int {
	sid := sc.SessionID
	if sid == "" {
		sid = argValue(args, "--resume")
	}
	if sid == "" {
		sid = "claude-sess-1"
	}

	switch sc.Mode {
	case "broken_resume":
		fmt.Fprintln(os.Stderr, "No conversation found with session ID: "+sid)
		emitJSON(map[string]any{
			"type":     "result",
			"is_error": true,
			"errors":   []string{"No conversation found with session ID: " + sid},
		})
		return 1
	case "auth_failed":
		fmt.Fprintln(os.Stderr, "Not logged in · Please run /login")
		return 1
	case "rate_limited":
		fmt.Fprintln(os.Stderr, "429 Too Many Requests: rate limit exceeded")
		return 1
	case "exit0_error":
		emitJSON(map[string]any{"type": "system", "subtype": "init", "session_id": sid})
		errText := sc.ErrorText
		if errText == "" {
			errText = "rate_limit exceeded"
		}
		emitJSON(map[string]any{
			"type":       "result",
			"session_id": sid,
			"is_error":   true,
			"errors":     []string{errText},
		})
		return 0
	case "stderr_and_error_detail":
		if sc.StderrNoise != "" {
			fmt.Fprintln(os.Stderr, sc.StderrNoise)
		} else {
			fmt.Fprintln(os.Stderr, "noisy warning on stderr")
		}
		errText := sc.ErrorText
		if errText == "" {
			errText = "structured claude failure"
		}
		emitJSON(map[string]any{
			"type":       "result",
			"session_id": sid,
			"is_error":   true,
			"errors":     []string{errText},
		})
		return 1
	case "cli_error":
		fmt.Fprintln(os.Stderr, "unexpected claude crash")
		return 1
	case "fresh_session":
		sid = "claude-fresh-unexpected"
	}

	emitJSON(map[string]any{"type": "system", "subtype": "init", "session_id": sid})
	for _, p := range sc.Progress {
		emitJSON(map[string]any{
			"type":       "assistant",
			"session_id": sid,
			"message": map[string]any{
				"content": []map[string]any{{"type": "text", "text": p}},
			},
		})
		if sc.DelayMs > 0 {
			time.Sleep(time.Duration(sc.DelayMs) * time.Millisecond)
		}
	}
	emitJSON(map[string]any{
		"type":           "result",
		"session_id":     sid,
		"result":         sc.Final,
		"total_cost_usd": sc.CostUSD,
		"usage": map[string]any{
			"input_tokens":            sc.InputTokens,
			"cache_read_input_tokens": sc.CacheReadTokens,
			"output_tokens":           sc.OutputTokens,
		},
	})
	return 0
}

func runAgy(args []string, sc scenario) int {
	cid := sc.SessionID
	if cid == "" {
		cid = argValue(args, "--conversation")
	}
	if cid == "" {
		cid = "agy-conv-1"
	}

	switch sc.Mode {
	case "broken_resume":
		fmt.Fprintf(os.Stderr, "conversation %q not found\n", cid)
		return 1
	case "auth_failed":
		fmt.Fprintln(os.Stderr, "Not signed in. Run `agy login`.")
		return 1
	case "rate_limited":
		fmt.Fprintln(os.Stderr, "RESOURCE_EXHAUSTED: quota exceeded")
		return 1
	case "exit0_error":
		emitJSON(map[string]any{"event": "init", "conversation_id": cid})
		errText := sc.ErrorText
		if errText == "" {
			errText = "quota exceeded"
		}
		emitJSON(map[string]any{
			"event": "result",
			"result": map[string]any{
				"conversation_id": cid,
				"status":          "ERROR",
				"error":           errText,
			},
		})
		return 0
	case "stderr_and_error_detail":
		if sc.StderrNoise != "" {
			fmt.Fprintln(os.Stderr, sc.StderrNoise)
		} else {
			fmt.Fprintln(os.Stderr, "noisy agy stderr")
		}
		errText := sc.ErrorText
		if errText == "" {
			errText = "structured agy error"
		}
		emitJSON(map[string]any{
			"event": "result",
			"result": map[string]any{
				"conversation_id": cid,
				"status":          "ERROR",
				"error":           errText,
			},
		})
		return 1
	case "cli_error":
		fmt.Fprintln(os.Stderr, "unexpected agy failure")
		return 1
	case "fresh_session":
		cid = "agy-fresh-unexpected"
	}

	emitJSON(map[string]any{"event": "init", "conversation_id": cid})
	for i, p := range sc.Progress {
		emitJSON(map[string]any{
			"event": "step_update",
			"step_update": map[string]any{
				"conversation_id": cid,
				"step_index":      1,
				"step_type":       "agent_response",
				"text_delta":      p,
			},
		})
		if sc.DelayMs > 0 && i < len(sc.Progress)-1 {
			time.Sleep(time.Duration(sc.DelayMs) * time.Millisecond)
		}
	}
	emitJSON(map[string]any{
		"event": "result",
		"result": map[string]any{
			"conversation_id": cid,
			"status":          "COMPLETED",
			"response":        sc.Final,
			"usage": map[string]any{
				"input_tokens":  sc.InputTokens,
				"output_tokens": sc.OutputTokens,
			},
		},
	})
	return 0
}

func runCodex(args []string, sc scenario) int {
	tid := sc.SessionID
	if tid == "" {
		// On resume: ... resume ... <thread_id> -
		for i, a := range args {
			if a == "resume" && len(args) >= 2 {
				tid = args[len(args)-2]
				_ = i
				break
			}
		}
	}
	if tid == "" {
		tid = "codex-thread-1"
	}

	switch sc.Mode {
	case "broken_resume":
		fmt.Fprintf(os.Stderr, "thread/resume failed: no rollout found for thread id %s\n", tid)
		return 1
	case "auth_failed":
		emitJSON(map[string]any{
			"type":  "turn.failed",
			"error": map[string]any{"message": "401 Unauthorized: Missing bearer or basic authentication"},
		})
		return 1
	case "rate_limited":
		emitJSON(map[string]any{
			"type":  "turn.failed",
			"error": map[string]any{"message": "429 Too Many Requests"},
		})
		return 1
	case "exit0_error":
		emitJSON(map[string]any{"type": "thread.started", "thread_id": tid})
		errText := sc.ErrorText
		if errText == "" {
			errText = "rate limit reached"
		}
		emitJSON(map[string]any{
			"type":  "turn.failed",
			"error": map[string]any{"message": errText},
		})
		return 0
	case "stderr_and_error_detail":
		if sc.StderrNoise != "" {
			fmt.Fprintln(os.Stderr, sc.StderrNoise)
		} else {
			fmt.Fprintln(os.Stderr, "noisy codex stderr")
		}
		errText := sc.ErrorText
		if errText == "" {
			errText = "structured codex turn failed"
		}
		emitJSON(map[string]any{
			"type":  "turn.failed",
			"error": map[string]any{"message": errText},
		})
		return 1
	case "cli_error":
		fmt.Fprintln(os.Stderr, "unexpected codex error")
		return 1
	case "transient_error_then_ok":
		emitJSON(map[string]any{"type": "thread.started", "thread_id": tid})
		emitJSON(map[string]any{"type": "error", "message": "Reconnecting... 1/5"})
		emitJSON(map[string]any{
			"type": "item.completed",
			"item": map[string]any{"type": "agent_message", "text": sc.Final},
		})
		emitJSON(map[string]any{
			"type":  "turn.completed",
			"usage": map[string]any{"input_tokens": sc.InputTokens, "output_tokens": sc.OutputTokens},
		})
		return 0
	case "fresh_session":
		tid = "codex-fresh-unexpected"
	}

	emitJSON(map[string]any{"type": "thread.started", "thread_id": tid})
	for _, p := range sc.Progress {
		emitJSON(map[string]any{
			"type": "item.updated",
			"item": map[string]any{"type": "agent_message", "text": p},
		})
		if sc.DelayMs > 0 {
			time.Sleep(time.Duration(sc.DelayMs) * time.Millisecond)
		}
	}
	emitJSON(map[string]any{
		"type": "item.completed",
		"item": map[string]any{"type": "agent_message", "text": sc.Final},
	})
	emitJSON(map[string]any{
		"type":  "turn.completed",
		"usage": map[string]any{"input_tokens": sc.InputTokens, "output_tokens": sc.OutputTokens},
	})
	return 0
}
