package cli_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type doctorCheck struct {
	Name   string `json:"name"`
	Status string `json:"status"`
	Detail string `json:"detail"`
	Fix    string `json:"fix"`
}

func (o *ops) doctor(env ...string) ([]doctorCheck, result) {
	o.t.Helper()
	r := o.runEnv(env, "doctor", "--json")
	var checks []doctorCheck
	if err := json.Unmarshal([]byte(r.out), &checks); err != nil {
		o.t.Fatalf("doctor --json: %v\n%s\n%s", err, r.out, r.err)
	}
	return checks, r
}

func find(t *testing.T, checks []doctorCheck, name string) doctorCheck {
	t.Helper()
	for _, c := range checks {
		if c.Name == name {
			return c
		}
	}
	t.Fatalf("no check %q in %+v", name, checks)
	return doctorCheck{}
}

func (o *ops) installed() {
	o.t.Helper()
	o.seedHarnesses()
	o.run("install").expect(o.t, 0)
}

func TestDoctorHealthy(t *testing.T) {
	o := newOps(t)
	o.installed()
	checks, r := o.doctor()
	r.expect(t, 0)
	for _, c := range checks {
		if c.Status != "pass" {
			t.Errorf("%s: %s %s", c.Name, c.Status, c.Detail)
		}
	}
	text := o.run("doctor").expect(t, 0)
	text.contains(t, "[PASS] dom binary")
}

func TestDoctorProviderProblemsWarn(t *testing.T) {
	o := newOps(t)
	o.installed()

	bins := o.binPaths()
	bins["codex"] = filepath.Join(o.bins, "missing-codex")
	o.writeConfig("", bins)
	checks, r := o.doctor()
	r.expect(t, 0)
	if c := find(t, checks, "provider codex"); c.Status != "warn" || c.Fix == "" {
		t.Fatalf("missing binary: %+v", c)
	}

	o.writeConfig("", o.binPaths())
	checks, r = o.doctor("MOCKCLI_AUTH_MODE=logged_out")
	r.expect(t, 0)
	if c := find(t, checks, "provider claude"); c.Status != "warn" || !strings.Contains(c.Fix, "claude auth login") {
		t.Fatalf("logged out: %+v", c)
	}
}

func TestDoctorMCPProblems(t *testing.T) {
	o := newOps(t)
	o.installed()
	dom := o.resolvedDom()

	notDom := filepath.Join(o.root, "notdom")
	o.write(notDom, "#!/bin/sh\necho hello\n")
	os.Chmod(notDom, 0o755)
	notExec := filepath.Join(o.root, "notexec")
	o.write(notExec, "x")
	// A working dom copy at a different path.
	other := filepath.Join(o.root, "other-dom")
	data, _ := os.ReadFile(dom)
	if err := os.WriteFile(other, data, 0o755); err != nil {
		t.Fatal(err)
	}

	set := func(command, args string, disabled bool) {
		o.write(o.agyJSON(), `{"mcpServers":{"dom":{"command":"`+command+`","args":`+args+`,"disabled":`+map[bool]string{true: "true", false: "false"}[disabled]+`}}}`)
	}
	for name, tc := range map[string]struct {
		command, args string
		disabled      bool
		status        string
	}{
		"not executable":   {notExec, `["mcp"]`, false, "fail"},
		"not a dom":        {notDom, `["mcp"]`, false, "fail"},
		"no args":          {dom, `[]`, false, "fail"},
		"wrong args":       {dom, `["serve"]`, false, "fail"},
		"disabled":         {dom, `["mcp"]`, true, "fail"},
		"relative command": {"dom", `["mcp"]`, false, "fail"},
		"different dom":    {other, `["mcp"]`, false, "warn"},
		"matching":         {dom, `["mcp"]`, false, "pass"},
	} {
		set(tc.command, tc.args, tc.disabled)
		checks, r := o.doctor()
		c := find(t, checks, "Antigravity MCP")
		if c.Status != tc.status {
			t.Errorf("%s: got %s (%s)", name, c.Status, c.Detail)
		}
		if tc.status == "fail" {
			r.expect(t, 1)
			if c.Fix == "" {
				t.Errorf("%s: no fix", name)
			}
		}
	}
}

func TestDoctorMissingRegistrationAndSkill(t *testing.T) {
	o := newOps(t)
	o.installed()
	o.run("uninstall", "--agy").expect(t, 0)
	// agy stays detected through its config dir.
	checks, r := o.doctor()
	r.expect(t, 1)
	if c := find(t, checks, "Antigravity MCP"); c.Status != "fail" {
		t.Fatalf("%+v", c)
	}
	if c := find(t, checks, "Antigravity skill"); c.Status != "fail" {
		t.Fatalf("%+v", c)
	}

	o.run("install", "--agy").expect(t, 0)
	skill := o.skillPath("agy")
	o.write(skill, "locally edited")
	checks, r = o.doctor()
	r.expect(t, 0)
	if c := find(t, checks, "Antigravity skill"); c.Status != "warn" {
		t.Fatalf("modified skill: %+v", c)
	}
}

func TestDoctorDoesNotDetectGeminiCLIAsAntigravity(t *testing.T) {
	o := newOps(t)
	o.mkdir(o.path(".claude"))
	o.write(o.path(".gemini", "settings.json"), "{}")
	bins := o.binPaths()
	bins["agy"] = filepath.Join(o.bins, "missing-agy")
	o.writeConfig("", bins)
	checks, _ := o.doctor()
	if c := find(t, checks, "Antigravity"); c.Status != "warn" {
		t.Fatalf("%+v", c)
	}
	for _, c := range checks {
		if strings.HasPrefix(c.Name, "Antigravity ") {
			t.Fatalf("unexpected check %+v", c)
		}
	}
}

func TestDoctorInvalidConfig(t *testing.T) {
	o := newOps(t)
	o.installed()
	o.writeConfig("[aliases.broken]\nprovider = \"nope\"\nmodel = \"m\"\n", o.binPaths())
	checks, r := o.doctor()
	r.expect(t, 1)
	c := find(t, checks, "config")
	if c.Status != "fail" || !strings.Contains(c.Detail, "aliases.broken") {
		t.Fatalf("%+v", c)
	}
	find(t, checks, "provider claude")
}

func TestDoctorDirectoryPermissions(t *testing.T) {
	for name, tc := range map[string]os.FileMode{"unwritable": 0o500, "unreadable": 0o300} {
		t.Run(name, func(t *testing.T) {
			o := newOps(t)
			o.installed()
			o.mkdir(o.dataDir())
			if err := os.Chmod(o.dataDir(), tc); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { os.Chmod(o.dataDir(), 0o700) })
			checks, r := o.doctor()
			r.expect(t, 1)
			if c := find(t, checks, "data dir"); c.Status != "fail" {
				t.Fatalf("%+v", c)
			}
		})
	}
}

func TestDoctorCreatesNothing(t *testing.T) {
	o := newOps(t)
	o.seedHarnesses()
	before := o.snapshot()
	o.doctor()
	if o.snapshot() != before {
		t.Fatal("doctor changed the tree")
	}
	if o.exists(o.dataDir()) {
		t.Fatal("doctor created the data dir")
	}
	if len(o.mcpLog()) != 0 {
		t.Fatalf("doctor called a harness mcp command: %v", o.mcpLog())
	}
}
