// Package cli implements the human-facing dom subcommands: install,
// uninstall, doctor, sessions, logs, wait, cancel, prune and version.
package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/kshitijskumar/dom/internal/engine"
	"github.com/kshitijskumar/dom/internal/provider"
	"github.com/kshitijskumar/dom/internal/store"
	"github.com/kshitijskumar/dom/internal/version"
)

const (
	exitOK      = 0
	exitFailure = 1
	exitUsage   = 2
)

const usageText = `usage: dom <command> [flags]

Commands:
  install [--claude] [--agy] [--dry-run]     register dom with Claude Code / Antigravity and install the routing skills
  uninstall [--claude] [--agy] [--dry-run] [--purge]
                                             remove the registration and skills (--purge also removes the data dir;
                                             stop running turns first)
  doctor [--json]                            check the install and the provider CLIs
  models [--refresh] [--json]                list configured aliases and discovered provider models
  sessions [--cwd DIR] [--status S] [--provider P] [--json]
  logs <session-id> [--turn N] [--offset B --max-bytes B] [--raw]
  wait [--all | --any] [--timeout D] [--json] <session-id|turn-id>...
  cancel <session-id|turn-id> [--no-cascade]
  prune [--older-than D | --session ID] [--dry-run]
  version
  mcp                                        run the MCP server (started by the harness)
`

// Main runs a human ops subcommand. It returns 0 on success, 1 on a runtime
// failure and 2 on a usage error.
func Main(args []string, reg provider.Registry) int {
	if len(args) == 0 {
		fmt.Fprint(os.Stderr, usageText)
		return exitUsage
	}
	rest := args[1:]
	switch args[0] {
	case "install":
		return runInstall(rest, reg)
	case "uninstall":
		return runUninstall(rest, reg)
	case "doctor":
		return runDoctor(rest, reg)
	case "models":
		return runModels(rest, reg)
	case "sessions":
		return runSessions(rest, reg)
	case "logs":
		return runLogs(rest, reg)
	case "wait":
		return runWait(rest, reg)
	case "cancel":
		return runCancel(rest, reg)
	case "prune":
		return runPrune(rest, reg)
	case "version":
		if len(rest) > 0 {
			return usageErr("version takes no arguments")
		}
		fmt.Println("dom " + version.Version)
		return exitOK
	}
	fmt.Fprint(os.Stderr, usageText)
	return exitUsage
}

func usageErr(format string, a ...any) int {
	fmt.Fprintf(os.Stderr, "dom: "+format+"\n", a...)
	return exitUsage
}

func failure(format string, a ...any) int {
	fmt.Fprintf(os.Stderr, "dom: "+format+"\n", a...)
	return exitFailure
}

func newFlagSet(name string) *flag.FlagSet {
	fs := flag.NewFlagSet("dom "+name, flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	return fs
}

// parseArgs parses args allowing flags before and after the nPos leading
// positional arguments. It returns the positionals.
func parseArgs(fs *flag.FlagSet, args []string, nPos int) ([]string, error) {
	return parseArgsRange(fs, args, nPos, nPos)
}

// parseArgsRange parses flags before, between, and after positional arguments.
// maxPos < 0 means unbounded.
func parseArgsRange(fs *flag.FlagSet, args []string, minPos, maxPos int) ([]string, error) {
	var pos []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		rest := fs.Args()
		if len(rest) == 0 {
			break
		}
		if maxPos >= 0 && len(pos) >= maxPos {
			return nil, usageError(fmt.Sprintf("unexpected argument %q", rest[0]))
		}
		pos = append(pos, rest[0])
		args = rest[1:]
	}
	if len(pos) < minPos {
		return nil, usageError("missing argument")
	}
	return pos, nil
}

// usageError is a usage mistake the flag package did not already report.
type usageError string

func (e usageError) Error() string { return string(e) }

// parseExit maps a parseArgs error to an exit code.
func parseExit(err error) int {
	if errors.Is(err, flag.ErrHelp) {
		return exitOK
	}
	var u usageError
	if errors.As(err, &u) {
		fmt.Fprintf(os.Stderr, "dom: %v\n", err)
	}
	return exitUsage
}

func signalContext() (context.Context, context.CancelFunc) {
	return signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
}

func openEngine(reg provider.Registry) (*engine.Engine, error) {
	eng, err := engine.Open(engine.Options{Registry: reg})
	if err != nil {
		return nil, fmt.Errorf("%w (run dom doctor)", err)
	}
	return eng, nil
}

// parseTarget parses a positional argument as a turn ID or session ID.
func parseTarget(arg string) (sessionID, turnID string, err error) {
	if sid, _, perr := store.ParseTurnID(arg); perr == nil {
		return sid, arg, nil
	}
	if store.ValidSessionID(arg) {
		return arg, "", nil
	}
	return "", "", fmt.Errorf("%q is neither a session id nor a turn id", arg)
}
