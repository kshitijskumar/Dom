package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/kshitijskumar/dom/internal/config"
	"github.com/kshitijskumar/dom/internal/platform"
	"github.com/kshitijskumar/dom/internal/provider"
	"github.com/kshitijskumar/dom/internal/version"
)

type checkStatus string

const (
	statusPass checkStatus = "pass"
	statusWarn checkStatus = "warn"
	statusFail checkStatus = "fail"
)

// check is one doctor result.
type check struct {
	Name   string      `json:"name"`
	Status checkStatus `json:"status"` // pass | warn | fail
	Detail string      `json:"detail"`
	Fix    string      `json:"fix,omitempty"`
}

const versionProbeTimeout = 5 * time.Second

func runDoctor(args []string, reg provider.Registry) int {
	fs := newFlagSet("doctor")
	asJSON := fs.Bool("json", false, "print JSON")
	if _, err := parseArgs(fs, args, 0); err != nil {
		return parseExit(err)
	}
	ctx, stop := signalContext()
	defer stop()
	checks := doctorChecks(ctx, reg)
	failed := false
	for _, c := range checks {
		failed = failed || c.Status == statusFail
	}
	if *asJSON {
		if code := printJSON(checks); code != exitOK {
			return code
		}
	} else {
		for _, c := range checks {
			fmt.Printf("[%s] %s: %s\n", strings.ToUpper(string(c.Status)), c.Name, c.Detail)
			if c.Fix != "" {
				fmt.Printf("       fix: %s\n", c.Fix)
			}
		}
	}
	if failed {
		return exitFailure
	}
	return exitOK
}

func doctorChecks(ctx context.Context, reg provider.Registry) []check {
	var out []check
	add := func(name string, status checkStatus, detail, fix string) {
		out = append(out, check{Name: name, Status: status, Detail: detail, Fix: fix})
	}

	domPath, err := platform.SelfExecutable()
	if err != nil {
		add("dom binary", statusFail, err.Error(), "")
	} else {
		add("dom binary", statusPass, domPath+" ("+version.Version+")", "")
	}

	cfg, cfgFile, lerr := loadConfig(reg)
	switch {
	case lerr != nil && cfgFile == "":
		cfg = config.Default()
		add("config", statusFail, lerr.Error(), "")
	case lerr != nil:
		cfg = config.Default()
		add("config", statusFail, lerr.Error(), "edit "+cfgFile)
	default:
		add("config", statusPass, cfgFile, "")
	}

	out = append(out, dirCheck("config dir", platform.ConfigDir), dirCheck("data dir", platform.DataDir))

	home, herr := currentHome()
	if herr != nil {
		add("harnesses", statusFail, herr.Error(), "")
	} else {
		for _, h := range harnesses(home, os.Getenv) {
			if !h.detected(reg, cfg) {
				add(h.label, statusWarn, "not detected (skipped)", "")
				continue
			}
			out = append(out, mcpCheck(ctx, h, domPath), skillCheck(h))
		}
	}

	return append(out, providerChecks(ctx, reg, cfg)...)
}

// dirCheck verifies a directory is readable and writable, or can be created
// because its nearest existing parent is writable. It creates nothing that
// stays behind.
func dirCheck(name string, locate func() (string, error)) check {
	dir, err := locate()
	if err != nil {
		return check{Name: name, Status: statusFail, Detail: err.Error()}
	}
	if st, err := os.Stat(dir); err == nil {
		if !st.IsDir() {
			return check{Name: name, Status: statusFail, Detail: dir + " is not a directory"}
		}
		if _, err := os.ReadDir(dir); err != nil {
			return check{Name: name, Status: statusFail, Detail: "not readable: " + err.Error(), Fix: "fix the permissions of " + dir}
		}
		if err := probeWritable(dir); err != nil {
			return check{Name: name, Status: statusFail, Detail: "not writable: " + err.Error(), Fix: "fix the permissions of " + dir}
		}
		return check{Name: name, Status: statusPass, Detail: dir}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return check{Name: name, Status: statusFail, Detail: err.Error()}
	}
	parent := filepath.Dir(dir)
	for {
		if _, err := os.Stat(parent); err == nil {
			break
		}
		next := filepath.Dir(parent)
		if next == parent {
			break
		}
		parent = next
	}
	if err := probeWritable(parent); err != nil {
		return check{Name: name, Status: statusFail, Detail: dir + " cannot be created: " + err.Error(), Fix: "fix the permissions of " + parent}
	}
	return check{Name: name, Status: statusPass, Detail: dir + " (not created yet)"}
}

func probeWritable(dir string) error {
	f, err := os.CreateTemp(dir, ".dom-doctor-*")
	if err != nil {
		return err
	}
	f.Close()
	return os.Remove(f.Name())
}

func mcpCheck(ctx context.Context, h harness, runningDom string) check {
	name := h.label + " MCP"
	fix := "dom install --" + h.name
	fail := func(detail string) check { return check{Name: name, Status: statusFail, Detail: detail, Fix: fix} }
	e, found, err := h.entry()
	switch {
	case err != nil:
		return fail(err.Error())
	case !found:
		return fail("dom is not registered in " + h.mcpFile)
	case !filepath.IsAbs(e.Command):
		return fail(fmt.Sprintf("command %q is not an absolute path (desktop apps start with a minimal PATH)", e.Command))
	case len(e.Args) != 1 || e.Args[0] != "mcp":
		return fail(fmt.Sprintf("args %q must be [\"mcp\"]", e.Args))
	case e.Disabled:
		return fail("the dom entry is disabled")
	case !platform.IsExecutable(e.Command):
		return fail(e.Command + " is not an executable file")
	}
	if err := probeDom(ctx, e.Command); err != nil {
		return fail(fmt.Sprintf("%s version: %v", e.Command, err))
	}
	if runningDom != "" && e.Command != runningDom {
		return check{Name: name, Status: statusWarn, Detail: "registered dom " + e.Command + " differs from this dom " + runningDom, Fix: "dom install --" + h.name}
	}
	return check{Name: name, Status: statusPass, Detail: e.Command + " mcp"}
}

// probeDom runs `<path> version` and checks it is a dom.
func probeDom(parent context.Context, path string) error {
	ctx, cancel := context.WithTimeout(parent, versionProbeTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, "version")
	cmd.WaitDelay = time.Second
	var out bytes.Buffer
	cmd.Stdout = &out
	if err := cmd.Run(); err != nil {
		return err
	}
	if !strings.HasPrefix(out.String(), "dom ") {
		return fmt.Errorf("did not print a dom version")
	}
	return nil
}

func skillCheck(h harness) check {
	name := h.label + " skill"
	path := filepath.Join(h.skillDir, "SKILL.md")
	cur, err := os.ReadFile(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return check{Name: name, Status: statusFail, Detail: path + " is missing", Fix: "dom install --" + h.name}
	case err != nil:
		return check{Name: name, Status: statusFail, Detail: err.Error(), Fix: "dom install --" + h.name}
	case !bytes.Equal(cur, h.skill):
		return check{Name: name, Status: statusWarn, Detail: path + " is outdated", Fix: "dom install --" + h.name}
	}
	return check{Name: name, Status: statusPass, Detail: path}
}

// providerChecks probes every provider CLI concurrently and returns the
// results in name order.
func providerChecks(ctx context.Context, reg provider.Registry, cfg config.Config) []check {
	names := reg.Names()
	sort.Strings(names)
	out := make([]check, len(names))
	var wg sync.WaitGroup
	for i, n := range names {
		wg.Add(1)
		go func() {
			defer wg.Done()
			a := reg[n]
			c := check{Name: "provider " + n, Status: statusPass}
			bin, err := a.FindBinary(cfg.Providers[n].Binary)
			if err == nil {
				err = a.CheckReady(ctx, bin)
			}
			if err != nil {
				c.Status, c.Detail, c.Fix = statusWarn, "not available", err.Error()
			} else {
				c.Detail = bin
			}
			out[i] = c
		}()
	}
	wg.Wait()
	return out
}
