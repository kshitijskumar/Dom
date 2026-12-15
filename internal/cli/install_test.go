package cli_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"

	"github.com/kshitijskumar/dom/internal/config"
)

const claudeSeed = `{"theme":"dark","mcpServers":{"other":{"type":"stdio","command":"/bin/other","args":[]}}}`
const agySeed = `{"mcpServers":{"other":{"command":"/bin/other","args":["x"],"disabled":false}}}`

// seedHarnesses makes both harnesses detectable with pre-existing config.
func (o *ops) seedHarnesses() {
	o.write(o.claudeJSON(), claudeSeed)
	o.write(o.agyJSON(), agySeed)
	o.mkdir(o.path(".claude"))
}

func (o *ops) skillPath(name string) string {
	if name == "claude" {
		return o.path(".claude", "skills", "dom-routing", "SKILL.md")
	}
	return o.path(".gemini", "config", "skills", "dom-routing", "SKILL.md")
}

func TestInstallDryRunChangesNothing(t *testing.T) {
	o := newOps(t)
	o.seedHarnesses()
	before := o.snapshot()
	r := o.run("install", "--dry-run").expect(t, 0)
	if after := o.snapshot(); after != before {
		t.Fatalf("dry run changed the tree:\n%s\n---\n%s", before, after)
	}
	if log := o.mcpLog(); len(log) != 0 {
		t.Fatalf("dry run called a harness CLI: %v", log)
	}
	r.contains(t, "mcp add-json --scope user dom")
	r.contains(t, "mcp add dom "+o.resolvedDom()+" mcp")
	r.contains(t, o.skillPath("claude"))
	r.contains(t, o.skillPath("agy"))
	r.contains(t, "config: kept")
}

func TestInstallRegistersAndIsIdempotent(t *testing.T) {
	for name, agySeedContent := range map[string]string{"empty agy file": "", "agy with another server": agySeed} {
		t.Run(name, func(t *testing.T) {
			o := newOps(t)
			o.write(o.claudeJSON(), claudeSeed)
			o.write(o.agyJSON(), agySeedContent)
			o.mkdir(o.path(".claude"))
			os.Remove(o.cfg) // exercise default config creation
			o.run("install").expect(t, 0)

			for _, file := range []string{o.claudeJSON(), o.agyJSON()} {
				e := o.servers(file)["dom"]
				if e == nil || e["command"] != o.resolvedDom() {
					t.Fatalf("%s: dom entry %v", file, e)
				}
				if args, _ := e["args"].([]any); len(args) != 1 || args[0] != "mcp" {
					t.Fatalf("%s: args %v", file, e["args"])
				}
			}
			if o.servers(o.claudeJSON())["other"] == nil {
				t.Fatal("claude: unrelated server lost")
			}
			if b, _ := os.ReadFile(o.claudeJSON()); !strings.Contains(string(b), `"theme"`) {
				t.Fatal("claude: unrelated key lost")
			}
			if agySeedContent != "" && o.servers(o.agyJSON())["other"] == nil {
				t.Fatal("agy: unrelated server lost")
			}
			for _, h := range []string{"claude", "agy"} {
				b, err := os.ReadFile(o.skillPath(h))
				if err != nil || !strings.Contains(string(b), "name: dom-routing") {
					t.Fatalf("%s skill: %v", h, err)
				}
				if info, _ := os.Stat(o.skillPath(h)); info.Mode().Perm() != 0o644 {
					t.Fatalf("%s skill mode %v", h, info.Mode())
				}
			}
			cfgInfo, err := os.Stat(o.cfg)
			if err != nil || cfgInfo.Mode().Perm() != 0o600 {
				t.Fatalf("config.toml: %v %v", err, cfgInfo)
			}

			o.resetLog()
			r := o.run("install").expect(t, 0)
			if log := o.mcpLog(); len(log) != 0 {
				t.Fatalf("rerun called a harness CLI: %v", log)
			}
			if strings.Count(r.out, "mcp: unchanged") != 2 || strings.Count(r.out, "skill: unchanged") != 2 {
				t.Fatalf("rerun output:\n%s", r.out)
			}
			r.contains(t, "config: kept")
		})
	}
}

func TestInstallKeepsUserConfig(t *testing.T) {
	o := newOps(t)
	o.seedHarnesses()
	before, _ := os.ReadFile(o.cfg)
	o.run("install").expect(t, 0)
	after, _ := os.ReadFile(o.cfg)
	if string(before) != string(after) {
		t.Fatal("install rewrote the user's config.toml")
	}
}

func TestInstallReplacesChangedRegistration(t *testing.T) {
	o := newOps(t)
	o.write(o.claudeJSON(), `{"mcpServers":{"dom":{"type":"stdio","command":"/old/dom","args":["mcp"]}}}`)
	o.write(o.agyJSON(), `{"mcpServers":{"dom":{"command":"/old/dom","args":["mcp"],"disabled":false}}}`)
	o.mkdir(o.path(".claude"))
	o.run("install").expect(t, 0)
	log := strings.Join(o.mcpLog(), "\n")
	if !strings.Contains(log, `"claude","mcp","remove"`) || strings.Index(log, `"remove"`) > strings.Index(log, `"add-json"`) {
		t.Fatalf("claude was not removed before adding:\n%s", log)
	}
	if strings.Contains(log, `"agy","mcp","remove"`) {
		t.Fatalf("agy add upserts; no remove expected:\n%s", log)
	}
	for _, f := range []string{o.claudeJSON(), o.agyJSON()} {
		if o.servers(f)["dom"]["command"] != o.resolvedDom() {
			t.Fatalf("%s not updated", f)
		}
	}
}

func TestInstallSelectors(t *testing.T) {
	t.Run("--agy only", func(t *testing.T) {
		o := newOps(t)
		o.seedHarnesses()
		o.run("install", "--agy").expect(t, 0).contains(t, "Claude Code: skipped (not selected)")
		if _, ok := o.servers(o.claudeJSON())["dom"]; ok || o.exists(o.skillPath("claude")) {
			t.Fatal("claude was touched")
		}
		if o.servers(o.agyJSON())["dom"] == nil {
			t.Fatal("agy not installed")
		}
	})
	t.Run("undetected harness is skipped", func(t *testing.T) {
		o := newOps(t)
		o.mkdir(o.path(".claude"))
		bins := o.binPaths()
		bins["agy"] = filepath.Join(o.bins, "missing-agy")
		o.writeConfig("", bins)
		r := o.run("install").expect(t, 0)
		r.contains(t, "Antigravity: skipped (not detected; pass --agy)")
		if o.exists(o.path(".gemini")) {
			t.Fatal("agy files were created")
		}
	})
	t.Run("forced harness with missing binary fails", func(t *testing.T) {
		o := newOps(t)
		o.seedHarnesses()
		bins := o.binPaths()
		bins["agy"] = filepath.Join(o.bins, "missing-agy")
		o.writeConfig("", bins)
		o.run("install", "--agy").expect(t, 1).contains(t, "FAIL")
		if _, ok := o.servers(o.claudeJSON())["dom"]; ok {
			t.Fatal("claude was touched")
		}
	})
}

func TestInstallHarnessFailureDoesNotStopTheOther(t *testing.T) {
	o := newOps(t)
	o.seedHarnesses()
	// A claude whose mcp subcommand always fails; agy stays healthy.
	real := filepath.Join(o.bins, "claude-real")
	if err := os.Rename(filepath.Join(o.bins, "claude"), real); err != nil {
		t.Fatal(err)
	}
	o.write(filepath.Join(o.bins, "claude"), "#!/bin/sh\nMOCKCLI_MCP_EXIT=1 exec "+real+" \"$@\"\n")
	if err := os.Chmod(filepath.Join(o.bins, "claude"), 0o755); err != nil {
		t.Fatal(err)
	}
	r := o.run("install").expect(t, 1)
	r.contains(t, "FAIL")
	r.contains(t, "mock mcp failure")
	if o.servers(o.agyJSON())["dom"] == nil || !o.exists(o.skillPath("agy")) {
		t.Fatal("agy was not installed after claude failed")
	}
	if o.exists(o.skillPath("claude")) {
		t.Fatal("claude skill installed although its registration failed")
	}
}

func TestInstallInvalidClaudeJSONFailsWithoutCallingCLI(t *testing.T) {
	o := newOps(t)
	o.write(o.claudeJSON(), "{not json")
	o.write(o.agyJSON(), agySeed)
	o.mkdir(o.path(".claude"))
	o.run("install").expect(t, 1).contains(t, "not valid JSON")
	for _, l := range o.mcpLog() {
		if strings.Contains(l, `"claude"`) {
			t.Fatalf("claude CLI was called: %v", o.mcpLog())
		}
	}
	if o.servers(o.agyJSON())["dom"] == nil {
		t.Fatal("agy should still be installed")
	}
}

func TestInstallRejectsInvalidConfig(t *testing.T) {
	o := newOps(t)
	o.seedHarnesses()
	o.writeConfig("[aliases.x]\nprovider = \"nope\"\nmodel = \"m\"\n", nil)
	before := o.snapshot()
	o.run("install").expect(t, 1).contains(t, "dom doctor")
	if o.snapshot() != before {
		t.Fatal("a failed install changed files")
	}
}

func TestInstallHonoursClaudeConfigDir(t *testing.T) {
	o := newOps(t)
	dir := filepath.Join(o.root, "claude-cfg")
	o.mkdir(dir)
	o.write(filepath.Join(dir, ".claude.json"), `{"mcpServers":{}}`)
	o.runEnv([]string{"CLAUDE_CONFIG_DIR=" + dir}, "install", "--claude").expect(t, 0)
	if o.servers(filepath.Join(dir, ".claude.json"))["dom"] == nil {
		t.Fatal("entry not written under CLAUDE_CONFIG_DIR")
	}
	if !o.exists(filepath.Join(dir, "skills", "dom-routing", "SKILL.md")) {
		t.Fatal("skill not under CLAUDE_CONFIG_DIR")
	}
	if o.exists(o.claudeJSON()) || o.exists(o.path(".claude")) {
		t.Fatal("HOME was used")
	}
}

func TestUninstallDryRunChangesNothing(t *testing.T) {
	o := newOps(t)
	o.seedHarnesses()
	o.run("install").expect(t, 0)
	o.resetLog()

	// A data dir holding a running session is reported, not touched.
	sessions := filepath.Join(o.dataDir(), "sessions", "0123456789abcdef01234567", "turns", "1")
	o.mkdir(sessions)
	o.write(filepath.Join(o.dataDir(), "sessions", "0123456789abcdef01234567", "session.json"),
		`{"session_id":"0123456789abcdef01234567","turn_count":1}`)
	o.write(filepath.Join(sessions, "turn.json"), `{"status":"running"}`)

	before := o.snapshot()
	o.run("uninstall", "--dry-run").expect(t, 0)
	r := o.run("uninstall", "--dry-run", "--purge").expect(t, 0)
	r.contains(t, "would refuse")
	if o.snapshot() != before {
		t.Fatal("dry run changed the tree")
	}
	if len(o.mcpLog()) != 0 {
		t.Fatalf("dry run called a harness CLI: %v", o.mcpLog())
	}
}

func TestUninstallDryRunPurgeWithAbsentDataDir(t *testing.T) {
	o := newOps(t)
	o.seedHarnesses()
	o.run("uninstall", "--dry-run", "--purge").expect(t, 0).contains(t, "not present")
	if o.exists(o.dataDir()) {
		t.Fatal("data dir was created")
	}
}

func TestUninstallRemovesOnlyDomThings(t *testing.T) {
	o := newOps(t)
	o.seedHarnesses()
	o.write(o.path(".claude", "skills", "other", "SKILL.md"), "x")
	o.run("install").expect(t, 0)
	o.mkdir(o.dataDir())
	o.run("uninstall").expect(t, 0)
	for _, f := range []string{o.claudeJSON(), o.agyJSON()} {
		s := o.servers(f)
		if _, ok := s["dom"]; ok || s["other"] == nil {
			t.Fatalf("%s servers: %v", f, s)
		}
	}
	if o.exists(filepath.Dir(o.skillPath("claude"))) || o.exists(filepath.Dir(o.skillPath("agy"))) {
		t.Fatal("skill dirs remain")
	}
	if !o.exists(o.path(".claude", "skills", "other", "SKILL.md")) || !o.exists(o.cfg) || !o.exists(o.dataDir()) {
		t.Fatal("something that is not dom's was removed")
	}
	o.run("uninstall").expect(t, 0).contains(t, "not registered")
}

func TestUninstallWithInvalidConfigStillRemoves(t *testing.T) {
	o := newOps(t)
	o.seedHarnesses()
	o.run("install").expect(t, 0)
	o.writeConfig("[aliases.x]\nprovider = \"nope\"\nmodel = \"m\"\n", o.binPaths())
	r := o.run("uninstall").expect(t, 0)
	r.contains(t, "warning")
	if _, ok := o.servers(o.claudeJSON())["dom"]; ok {
		t.Fatal("entry not removed")
	}
}

func TestUninstallPurgeRemovesDataKeepsConfig(t *testing.T) {
	o := newOps(t)
	o.seedHarnesses()
	o.mkdir(filepath.Join(o.dataDir(), "sessions"))
	o.write(filepath.Join(o.dataDir(), "sessions", "marker"), "x")
	o.run("uninstall", "--purge").expect(t, 0)
	if o.exists(o.dataDir()) || !o.exists(o.cfg) {
		t.Fatal("purge must remove the data dir and keep config.toml")
	}
	// Absent data dir: reported, not created.
	o.run("uninstall", "--purge").expect(t, 0).contains(t, "not present")
	if o.exists(o.dataDir()) {
		t.Fatal("data dir was created")
	}
}

func TestDefaultConfigTemplateLoadsToDefaults(t *testing.T) {
	o := newOps(t)
	os.Remove(o.cfg)
	o.mkdir(o.path(".claude"))
	o.run("install", "--claude").expect(t, 0)
	got, err := config.Load(o.cfg)
	if err != nil {
		t.Fatal(err)
	}
	want := config.Default()
	if got.DefaultEffort != want.DefaultEffort || got.DefaultWaitSeconds != want.DefaultWaitSeconds ||
		got.DefaultTimeoutSeconds != want.DefaultTimeoutSeconds || got.MaxDepth != want.MaxDepth ||
		got.MaxInlineOutputBytes != want.MaxInlineOutputBytes || got.RetentionDays != want.RetentionDays ||
		got.AllowFullAccess != want.AllowFullAccess || len(got.Aliases) != 0 || len(got.Providers) != 0 {
		t.Fatalf("template loads to %+v", got)
	}
	var raw map[string]any
	if _, err := toml.DecodeFile(o.cfg, &raw); err != nil || len(raw) != 0 {
		t.Fatalf("template must be fully commented out: %v %v", raw, err)
	}
	b, _ := os.ReadFile(o.cfg)
	for _, key := range []string{"default_effort", "default_wait_seconds", "default_timeout_seconds", "max_depth",
		"max_inline_output_bytes", "retention_days", "allow_full_access"} {
		if !strings.Contains(string(b), "# "+key+" =") {
			t.Errorf("template lacks %s", key)
		}
	}
}

func TestSkillsCarryTheNoWakeUpRule(t *testing.T) {
	o := newOps(t)
	o.seedHarnesses()
	o.run("install").expect(t, 0)
	extra := map[string]string{
		"claude": "run_in_background",
		"agy":    "run_command",
	}
	for _, h := range []string{"claude", "agy"} {
		b, err := os.ReadFile(o.skillPath(h))
		if err != nil {
			t.Fatal(err)
		}
		for _, phrase := range []string{"<dom> wait <turn_id>", "--any", "running_hint", "identity", "wait timed out", extra[h], "never notifies", "keep calling wait_turn", "before you end your turn"} {
			if !strings.Contains(string(b), phrase) {
				t.Errorf("%s skill lacks %q", h, phrase)
			}
		}
	}
}
