// Command dom delegates turns to provider CLIs via a local stdio MCP server
// and an internal detached turn runner.
package main

import (
	"fmt"
	"os"

	provideradapters "github.com/kshitijskumar/dom/internal/adapters"
	"github.com/kshitijskumar/dom/internal/mcpserver"
	"github.com/kshitijskumar/dom/internal/provider"
	"github.com/kshitijskumar/dom/internal/runner"
)

// adapters returns the registered provider adapters.
func adapters() provider.Registry { return provideradapters.DefaultRegistry() }

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	if len(args) > 0 {
		switch args[0] {
		case "mcp":
			return mcpserver.Main(args[1:], adapters())
		case "_run-turn":
			return runner.Main(args[1:], adapters())
		}
	}
	fmt.Fprintln(os.Stderr, "usage: dom mcp")
	return 2
}
