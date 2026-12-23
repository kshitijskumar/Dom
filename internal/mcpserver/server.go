// Package mcpserver exposes the dom engine over a local stdio MCP server.
package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/kshitijskumar/dom/internal/engine"
	"github.com/kshitijskumar/dom/internal/platform"
	"github.com/kshitijskumar/dom/internal/policy"
	"github.com/kshitijskumar/dom/internal/provider"
	"github.com/kshitijskumar/dom/internal/version"
)

// buildServerInstructions formats the MCP server instructions for top-level or nested callers.
func buildServerInstructions(domCmd string, nested bool) string {
	waitLine := "- Use wait_turn to long-poll an in-flight turn until completion or wait expiry.\n"
	fallbackLine := "- dom never notifies you when a turn finishes, and nothing wakes you later. If you need the result, keep calling wait_turn until status is completed, failed, timed_out or cancelled before you end your turn. For fan-out, loop wait_turn over every running handle until all are done.\n"
	if !nested {
		waitLine = "- On Claude Code and Antigravity interactive sessions, when a turn returns \"running\", run `" + domCmd + " wait <turn_id>` (or `" + domCmd + " wait <id1> <id2> ...`, optionally with `--any`, for fan-out; after an `--any` wake, relaunch `" + domCmd + " wait` for the handles still running) as a background shell task, set the task's description (Claude Code Bash \"description\") to the turn's `identity`, and end your turn; the harness is expected to wake you when it exits (if you are not woken, fall back to wait_turn).\n"
		fallbackLine = "- dom never notifies you over MCP when a turn finishes, and on surfaces without background-task wake-up (print modes, Codex, or shell-restricted sessions) nothing wakes you later: keep calling wait_turn until status is completed, failed, timed_out or cancelled before you end your turn (for fan-out, loop wait_turn over every running handle).\n"
	}
	return `dom delegates tasks to configured provider CLIs (claude, agy, codex) in detached background turns.

Routing guidance (advisory — all valid requests for any configured provider execute unconditionally):
- In Claude Code: prefer native subagents for Claude models; use dom for other providers (agy, codex) or when explicitly requested.
- In Antigravity: prefer native subagents only when the active model and effort match; use dom for other models/efforts or other providers.

Execution model:
- start_session and continue_session wait up to wait_seconds (default 25s, max 50s) and return status "completed" if done or "running" with a handle if still in flight. Pass wait_seconds: 0 for immediate parallel fan-out.
` + waitLine + `- Outputs larger than max_inline_output_bytes (default 32 KB) are truncated on a valid UTF-8 boundary; use get_session with offset and max_bytes to read the full response losslessly.
` + fallbackLine + `- If you must hand back while turns are still running, list their session_id/turn_id, say they are still running, and say how to collect them (wait_turn, or ` + "`dom logs <session-id>`" + ` in a terminal).
- Use cancel_turn to stop a running turn (cascades to descendant turns by default).`
}

// Options configures the MCP server. Zero values select production defaults.
type Options struct {
	Now     func() time.Time    // default time.Now
	Logger  *slog.Logger        // default stderr Warn logger
	DomPath string              // default platform.SelfExecutable(), falling back to "dom"
	Getenv  func(string) string // default os.Getenv
}

// Main is the `dom mcp` CLI entry point. It rejects unexpected arguments (exit 2),
// routes logging exclusively to stderr, opens the engine with reg, and serves
// over stdio until stdin EOF or SIGINT/SIGTERM.
func Main(args []string, reg provider.Registry) int {
	if len(args) > 0 {
		fmt.Fprintf(os.Stderr, "usage: dom mcp (unexpected argument %q)\n", args[0])
		return 2
	}
	log.SetOutput(os.Stderr)
	logger := defaultLogger()

	eng, err := engine.Open(engine.Options{Registry: reg})
	if err != nil {
		fmt.Fprintf(os.Stderr, "dom mcp: %v\n", err)
		return 1
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	if err := Run(ctx, eng, &mcp.StdioTransport{}, Options{Logger: logger}); err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, io.EOF) {
			return 0
		}
		fmt.Fprintf(os.Stderr, "dom mcp: %v\n", err)
		return 1
	}
	return 0
}

// NewServer creates an MCP server wired to eng with all 7 dom tools registered.
func NewServer(eng *engine.Engine, opts Options) *mcp.Server {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Logger == nil {
		opts.Logger = defaultLogger()
	}
	if opts.Getenv == nil {
		opts.Getenv = os.Getenv
	}
	domPath := opts.DomPath
	if domPath == "" {
		if p, err := platform.SelfExecutable(); err == nil {
			domPath = p
		} else {
			domPath = "dom"
		}
	}
	domCmd := shellQuote(domPath)
	caller, cerr := policy.CallerFromEnv(opts.Getenv)
	nested := cerr != nil || caller.Depth > 0
	s := mcp.NewServer(
		&mcp.Implementation{Name: "dom", Version: version.Version},
		&mcp.ServerOptions{
			Instructions: buildServerInstructions(domCmd, nested),
			Logger:       opts.Logger,
		},
	)
	h := &handlers{eng: eng, now: opts.Now, domCmd: domCmd, nested: nested}
	h.register(s)
	return s
}

// shellQuote quotes s for POSIX sh when it contains whitespace or metacharacters.
func shellQuote(s string) string {
	if s == "" {
		return "''"
	}
	if !strings.ContainsAny(s, " \t\n'\"\\$`!*?&;|<>()[]{}") {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// Run serves the dom MCP server over transport until ctx is cancelled or the
// transport closes. It warms the model catalog asynchronously so MCP
// initialization never blocks on CLI probes.
func Run(ctx context.Context, eng *engine.Engine, transport mcp.Transport, opts Options) error {
	go eng.WarmCatalog(ctx)
	return NewServer(eng, opts).Run(ctx, transport)
}

func defaultLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))
}
