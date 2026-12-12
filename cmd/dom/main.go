// Command dom delegates turns to provider CLIs. This build exposes only the
// internal detached runner entry point.
package main

import (
	"fmt"
	"os"

	provideradapters "github.com/kshitijskumar/dom/internal/adapters"
	"github.com/kshitijskumar/dom/internal/provider"
	"github.com/kshitijskumar/dom/internal/runner"
)

// adapters returns the registered provider adapters.
func adapters() provider.Registry { return provideradapters.DefaultRegistry() }

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	if len(args) > 0 && args[0] == "_run-turn" {
		return runner.Main(args[1:], adapters())
	}
	fmt.Fprintln(os.Stderr, "usage: dom (no public commands in this build)")
	return 2
}
