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
	"syscall"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/kshitijskumar/dom/internal/engine"
	"github.com/kshitijskumar/dom/internal/provider"
	"github.com/kshitijskumar/dom/internal/version"
)

const serverInstructions = `dom delegates tasks to configured provider CLIs (claude, agy, codex) in detached background turns.

Routing guidance (advisory — all valid requests for any configured provider execute unconditionally):
- In Claude Code: prefer native subagents for Claude models; use dom for other providers (agy, codex) or when explicitly requested.
- In Antigravity: prefer native subagents only when the active model and effort match; use dom for other models/efforts or other providers.

Execution model:
- start_session and continue_session wait up to wait_seconds (default 25s, max 50s) and return status "completed" if done or "running" with a handle if still in flight. Pass wait_seconds: 0 for immediate parallel fan-out.
- Use wait_turn to long-poll an in-flight turn until completion or wait expiry.
- Outputs larger than max_inline_output_bytes (default 32 KB) are truncated on a valid UTF-8 boundary; use get_session with offset and max_bytes to read the full response losslessly.
- dom never notifies you when a turn finishes, and nothing wakes you later. If you need the result, keep calling wait_turn until status is completed, failed, timed_out or cancelled before you end your turn. For fan-out, loop wait_turn over every running handle until all are done.
- If you must hand back while turns are still running, list their session_id/turn_id, say they are still running, and say how to collect them (wait_turn, or `+"`dom logs <session-id>`"+` in a terminal).
- Use cancel_turn to stop a running turn (cascades to descendant turns by default).`

// Options configures the MCP server. Zero values select production defaults.
type Options struct {
	Now    func() time.Time // default time.Now
	Logger *slog.Logger     // default stderr Warn logger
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

// NewServer creates an MCP server wired to eng with all 6 dom tools registered.
func NewServer(eng *engine.Engine, opts Options) *mcp.Server {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Logger == nil {
		opts.Logger = defaultLogger()
	}
	s := mcp.NewServer(
		&mcp.Implementation{Name: "dom", Version: version.Version},
		&mcp.ServerOptions{
			Instructions: serverInstructions,
			Logger:       opts.Logger,
		},
	)
	h := &handlers{eng: eng, now: opts.Now}
	h.register(s)
	return s
}

// Run serves the dom MCP server over transport until ctx is cancelled or the
// transport closes.
func Run(ctx context.Context, eng *engine.Engine, transport mcp.Transport, opts Options) error {
	return NewServer(eng, opts).Run(ctx, transport)
}

func defaultLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))
}
