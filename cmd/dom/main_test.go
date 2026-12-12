package main

import "testing"

func TestRunRejectsUnknownCommands(t *testing.T) {
	for _, args := range [][]string{nil, {"sessions"}, {"--help"}} {
		if got := run(args); got != 2 {
			t.Errorf("run(%v) = %d, want 2", args, got)
		}
	}
}

func TestRunTurnNeedsFlags(t *testing.T) {
	if got := run([]string{"_run-turn"}); got != 2 {
		t.Fatalf("got %d, want 2", got)
	}
}

func TestRunMCPRejectsUnknownArgs(t *testing.T) {
	for _, args := range [][]string{{"mcp", "--bogus"}, {"mcp", "extra"}} {
		if got := run(args); got != 2 {
			t.Errorf("run(%v) = %d, want 2", args, got)
		}
	}
}
