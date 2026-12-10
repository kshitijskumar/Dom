// Command domtest is the test-only dom binary: it registers the fake
// provider and hosts the scripted fake CLI.
package main

import (
	"fmt"
	"os"

	"github.com/kshitijskumar/dom/internal/runner"
	"github.com/kshitijskumar/dom/internal/testutil/fakeprovider"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: domtest _run-turn|fakecli|sleeper|start-and-exit")
		os.Exit(2)
	}
	args := os.Args[2:]
	switch os.Args[1] {
	case "_run-turn":
		os.Exit(runner.Main(args, fakeprovider.Registry(&fakeprovider.Adapter{})))
	case "fakecli":
		os.Exit(fakeCLI(args))
	case "sleeper":
		os.Exit(sleeper(args))
	case "start-and-exit":
		os.Exit(startAndExit(args))
	}
	fmt.Fprintln(os.Stderr, "unknown mode", os.Args[1])
	os.Exit(2)
}
