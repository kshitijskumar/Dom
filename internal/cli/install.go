package cli

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/kshitijskumar/dom/internal/config"
	"github.com/kshitijskumar/dom/internal/engine"
	"github.com/kshitijskumar/dom/internal/platform"
	"github.com/kshitijskumar/dom/internal/provider"
	"github.com/kshitijskumar/dom/internal/store"
)

// report prints step results and remembers whether any failed.
type report struct {
	dry    bool
	failed bool
}

func (r *report) say(format string, a ...any) { fmt.Printf("  "+format+"\n", a...) }

// would prefixes a planned action in a dry run.
func (r *report) would(verb string) string {
	if r.dry {
		return "would " + verb
	}
	return verb
}

func (r *report) fail(format string, a ...any) {
	r.failed = true
	fmt.Printf("  FAIL "+format+"\n", a...)
}

func (r *report) code() int {
	if r.failed {
		return exitFailure
	}
	return exitOK
}

type selection struct{ claude, agy, dryRun bool }

func (s *selection) register(fs *flag.FlagSet) {
	fs.BoolVar(&s.claude, "claude", false, "only Claude Code")
	fs.BoolVar(&s.agy, "agy", false, "only Antigravity")
	fs.BoolVar(&s.dryRun, "dry-run", false, "show what would change; change nothing")
}

// targets splits the harnesses into the ones to act on and the skipped ones.
func (s selection) targets(all []harness, reg provider.Registry, cfg config.Config) []harness {
	forced := s.claude || s.agy
	var out []harness
	for _, h := range all {
		switch {
		case forced && (h.name == "claude" && s.claude || h.name == "agy" && s.agy):
			out = append(out, h)
		case !forced && h.detected(reg, cfg):
			out = append(out, h)
		case forced:
			fmt.Printf("%s: skipped (not selected)\n", h.label)
		default:
			fmt.Printf("%s: skipped (not detected; pass --%s)\n", h.label, h.name)
		}
	}
	return out
}

func configPath() (string, error) {
	dir, err := platform.ConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "config.toml"), nil
}

func runInstall(args []string, reg provider.Registry) int {
	fs := newFlagSet("install")
	var sel selection
	sel.register(fs)
	if _, err := parseArgs(fs, args, 0); err != nil {
		return parseExit(err)
	}
	cfgFile, err := configPath()
	if err != nil {
		return failure("%v", err)
	}
	cfg, err := config.Load(cfgFile)
	if err == nil {
		err = cfg.Validate(reg.Names())
	}
	if err != nil {
		return failure("%v (fix the config: run dom doctor)", err)
	}
	home, err := currentHome()
	if err != nil {
		return failure("%v", err)
	}
	domPath, err := domExecutable()
	if err != nil {
		return failure("%v", err)
	}
	r := &report{dry: sel.dryRun}
	for _, h := range sel.targets(harnesses(home, os.Getenv), reg, cfg) {
		fmt.Printf("%s:\n", h.label)
		if installMCP(r, h, reg, cfg, domPath) {
			installSkill(r, h)
		} else {
			r.say("skill: skipped (mcp step failed)")
		}
	}
	installConfig(r, cfgFile)
	return r.code()
}

// installMCP registers dom with h. It reports whether the registration is in place.
func installMCP(r *report, h harness, reg provider.Registry, cfg config.Config, domPath string) bool {
	bin, err := h.binary(reg, cfg)
	if err != nil {
		r.fail("mcp: %s CLI not found: %v", h.name, err)
		return false
	}
	e, found, err := h.entry()
	if err != nil {
		r.fail("mcp: %v", err)
		return false
	}
	if found && e.matches(domPath) {
		r.say("mcp: unchanged")
		return true
	}
	if found && h.replace {
		if !runStep(r, h, bin, h.removeArgs) {
			return false
		}
	}
	if !runStep(r, h, bin, h.addArgs(domPath)) {
		if found && h.replace {
			r.say("the old registration was removed; rerun dom install")
		}
		return false
	}
	return true
}

// runStep prints an argv and, unless dry-running, runs it.
func runStep(r *report, h harness, bin string, args []string) bool {
	line := argvString(bin, args)
	if r.dry {
		r.say("mcp: would run %s", line)
		return true
	}
	if out, err := runHarness(bin, args); err != nil {
		r.fail("mcp: %s: %v: %s", line, err, out)
		return false
	}
	r.say("mcp: ran %s", line)
	return true
}

func installSkill(r *report, h harness) {
	path := filepath.Join(h.skillDir, "SKILL.md")
	if cur, err := os.ReadFile(path); err == nil && bytes.Equal(cur, h.skill) {
		r.say("skill: unchanged")
		return
	}
	if r.dry {
		r.say("skill: would write %s", path)
		return
	}
	if err := os.MkdirAll(h.skillDir, 0o755); err != nil {
		r.fail("skill: %v", err)
		return
	}
	if err := store.WriteFileAtomic(path, h.skill, 0o644); err != nil {
		r.fail("skill: %v", err)
		return
	}
	r.say("skill: wrote %s", path)
}

func installConfig(r *report, path string) {
	if _, err := os.Stat(path); err == nil {
		fmt.Printf("config: kept %s\n", path)
		return
	} else if !errors.Is(err, fs.ErrNotExist) {
		r.fail("config: %v", err)
		return
	}
	if r.dry {
		fmt.Printf("config: would create %s\n", path)
		return
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		r.fail("config: %v", err)
		return
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, fs.ErrExist) {
		fmt.Printf("config: kept %s\n", path)
		return
	}
	if err != nil {
		r.fail("config: %v", err)
		return
	}
	_, werr := f.Write(asset("config.toml"))
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		os.Remove(path)
		r.fail("config: %v", werr)
		return
	}
	fmt.Printf("config: created %s\n", path)
}

func runUninstall(args []string, reg provider.Registry) int {
	fs := newFlagSet("uninstall")
	var sel selection
	sel.register(fs)
	purge := fs.Bool("purge", false, "also remove the dom data directory (refuses while a turn is running)")
	if _, err := parseArgs(fs, args, 0); err != nil {
		return parseExit(err)
	}
	cfg := config.Default()
	if cfgFile, err := configPath(); err == nil {
		loaded, lerr := config.Load(cfgFile)
		if lerr == nil {
			lerr = loaded.Validate(reg.Names())
		}
		if lerr != nil {
			fmt.Fprintf(os.Stderr, "dom: warning: %v; using default settings (run dom doctor)\n", lerr)
		} else {
			cfg = loaded
		}
	}
	home, err := currentHome()
	if err != nil {
		return failure("%v", err)
	}
	r := &report{dry: sel.dryRun}
	for _, h := range sel.targets(harnesses(home, os.Getenv), reg, cfg) {
		fmt.Printf("%s:\n", h.label)
		uninstallMCP(r, h, reg, cfg)
		uninstallSkill(r, h)
	}
	if *purge {
		purgeData(r, reg)
	}
	return r.code()
}

func uninstallMCP(r *report, h harness, reg provider.Registry, cfg config.Config) {
	_, found, err := h.entry()
	if err != nil {
		r.fail("mcp: %v", err)
		return
	}
	if !found {
		r.say("mcp: not registered")
		return
	}
	bin, err := h.binary(reg, cfg)
	if err != nil {
		r.fail("mcp: %s CLI not found: %v", h.name, err)
		return
	}
	runStep(r, h, bin, h.removeArgs)
}

func uninstallSkill(r *report, h harness) {
	if _, err := os.Stat(h.skillDir); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			r.say("skill: not installed")
		} else {
			r.fail("skill: %v", err)
		}
		return
	}
	if r.dry {
		r.say("skill: would remove %s", h.skillDir)
		return
	}
	if err := os.RemoveAll(h.skillDir); err != nil {
		r.fail("skill: %v", err)
		return
	}
	r.say("skill: removed %s", h.skillDir)
}

// purgeData removes the data directory unless a turn is running. A dry run
// only reads: it neither opens the engine nor settles crashed runners.
func purgeData(r *report, reg provider.Registry) {
	fmt.Println("data:")
	dir, err := platform.DataDir()
	if err != nil {
		r.fail("data dir: %v", err)
		return
	}
	if _, err := os.Stat(dir); errors.Is(err, fs.ErrNotExist) {
		r.say("data dir: not present")
		return
	} else if err != nil {
		r.fail("data dir: %v", err)
		return
	}
	if r.dry {
		running := runningSessionsReadOnly(dir)
		if len(running) > 0 {
			r.say("would refuse: %v running (a crashed runner is settled on a real run)", running)
			return
		}
		r.say("would remove %s", dir)
		return
	}
	eng, err := engine.Open(engine.Options{Registry: reg})
	if err != nil {
		r.fail("data dir: %v (fix the config: run dom doctor)", err)
		return
	}
	ctx, stop := signalContext()
	defer stop()
	list, err := eng.ListSessions(ctx, engine.ListFilter{Status: store.StatusRunning})
	if err != nil {
		r.fail("data dir: %v", err)
		return
	}
	if len(list) > 0 {
		for _, s := range list {
			r.fail("data dir: session %s has a running turn; run dom cancel %s first", s.Session.ID, s.Session.ID)
		}
		return
	}
	if filepath.Base(dir) != "dom" {
		r.fail("data dir: refusing to remove %s", dir)
		return
	}
	if err := os.RemoveAll(dir); err != nil {
		r.fail("data dir: %v", err)
		return
	}
	r.say("removed %s (config.toml kept)", dir)
}

// runningSessionsReadOnly lists sessions whose latest turn is recorded as
// running, reading the store without touching it.
func runningSessionsReadOnly(dir string) []string {
	st := store.OpenReadOnly(dir)
	ids, err := st.ListSessionIDs()
	if err != nil {
		return nil
	}
	var out []string
	for _, id := range ids {
		sess, err := st.LoadSession(id)
		if err != nil {
			continue
		}
		if t, err := st.LoadTurn(id, sess.TurnCount); err == nil && t.Status == store.StatusRunning {
			out = append(out, id)
		}
	}
	return out
}
