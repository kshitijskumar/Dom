//go:build live

package cli_test

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kshitijskumar/dom/internal/testutil"
)

// TestLiveInstallDoctorUninstall runs dom against the real claude and agy
// CLIs inside an isolated HOME. Run with: go test -tags live ./internal/cli -run Live
func TestLiveInstallDoctorUninstall(t *testing.T) {
	for _, n := range []string{"claude", "agy"} {
		if _, err := exec.LookPath(n); err != nil {
			t.Skipf("%s CLI not installed", n)
		}
	}
	dom := testutil.BuildBinary(t, "dom", "github.com/kshitijskumar/dom/cmd/dom")
	root, _ := testutil.IsolateXDG(t)
	home := filepath.Join(root, "home")
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	run := func(name string, args ...string) (string, int) {
		t.Helper()
		var env []string
		for _, kv := range os.Environ() {
			if k, _, _ := strings.Cut(kv, "="); k != "HOME" && k != "CLAUDE_CONFIG_DIR" {
				env = append(env, kv)
			}
		}
		cmd := exec.Command(name, args...)
		cmd.Env = append(env, "HOME="+home)
		var out bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &out
		err := cmd.Run()
		code := 0
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else if err != nil {
			t.Fatal(err)
		}
		return out.String(), code
	}

	if out, code := run(dom, "install", "--claude", "--agy"); code != 0 {
		t.Fatalf("install: %d\n%s", code, out)
	}
	if out, code := run("claude", "mcp", "get", "dom"); code != 0 {
		t.Fatalf("claude mcp get dom: %d\n%s", code, out)
	}
	if out, _ := run("agy", "mcp", "list"); !strings.Contains(out, "dom") {
		t.Fatalf("agy mcp list lacks dom:\n%s", out)
	}
	for _, p := range []string{
		filepath.Join(home, ".claude", "skills", "dom-routing", "SKILL.md"),
		filepath.Join(home, ".gemini", "config", "skills", "dom-routing", "SKILL.md"),
	} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("skill missing: %v", err)
		}
	}
	// Provider auth is not set up in an isolated HOME, so only warnings are expected.
	if out, code := run(dom, "doctor"); code != 0 {
		t.Fatalf("doctor: %d\n%s", code, out)
	}
	if out, code := run(dom, "uninstall", "--claude", "--agy"); code != 0 {
		t.Fatalf("uninstall: %d\n%s", code, out)
	}
	if _, code := run("claude", "mcp", "get", "dom"); code == 0 {
		t.Fatal("claude still has the dom entry")
	}
	if out, _ := run("agy", "mcp", "list"); strings.Contains(out, "dom ") || strings.Contains(out, "dom\n") {
		t.Fatalf("agy still lists dom:\n%s", out)
	}
}
