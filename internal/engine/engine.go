// Package engine is the coordinator: it starts, continues, waits on and
// cancels turns, and owns reconciliation and pruning.
package engine

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/kshitijskumar/dom/internal/config"
	"github.com/kshitijskumar/dom/internal/platform"
	"github.com/kshitijskumar/dom/internal/provider"
	"github.com/kshitijskumar/dom/internal/store"
)

// Options configures an Engine. Zero values select production defaults.
type Options struct {
	Registry     provider.Registry
	RunnerPath   string              // default os.Executable()
	Getenv       func(string) string // default os.Getenv
	Now          func() time.Time    // default time.Now
	Grace        time.Duration       // default 5s
	PollInterval time.Duration       // default 250ms
}

// Engine is the high-level API used by the MCP server and the CLI.
type Engine struct {
	opts      Options
	cfg       config.Config
	st        *store.Store
	catalog   *provider.Catalog
	pruneMu   sync.Mutex
	lastPrune time.Time
}

// Open resolves directories, loads and validates the config, and opens the
// store. It never writes the config file.
func Open(o Options) (*Engine, error) {
	if o.Getenv == nil {
		o.Getenv = os.Getenv
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Grace <= 0 {
		o.Grace = 5 * time.Second
	}
	if o.PollInterval <= 0 {
		o.PollInterval = 250 * time.Millisecond
	}
	if o.RunnerPath == "" {
		p, err := os.Executable()
		if err != nil {
			return nil, err
		}
		o.RunnerPath = p
	}
	cfgDir, err := platform.ConfigDir()
	if err != nil {
		return nil, err
	}
	cfg, err := config.Load(filepath.Join(cfgDir, "config.toml"))
	if err != nil {
		return nil, err
	}
	if err := cfg.Validate(o.Registry.Names()); err != nil {
		return nil, err
	}
	dataDir, err := platform.DataDir()
	if err != nil {
		return nil, err
	}
	st, err := store.Open(dataDir)
	if err != nil {
		return nil, fmt.Errorf("open store: %w", err)
	}
	catalog := provider.NewCatalog(provider.CatalogOptions{
		Registry:  o.Registry,
		Config:    cfg,
		CachePath: filepath.Join(dataDir, "models-cache.json"),
		Now:       o.Now,
	})
	return &Engine{opts: o, cfg: cfg, st: st, catalog: catalog}, nil
}

// Config returns the effective configuration.
func (e *Engine) Config() config.Config { return e.cfg }

// WarmCatalog refreshes stale or missing discovered provider model catalogs.
func (e *Engine) WarmCatalog(ctx context.Context) {
	e.catalog.Warm(ctx)
}

// ListModels returns the unified model catalog snapshot. When refresh is true,
// discoverable providers are re-probed live.
func (e *Engine) ListModels(ctx context.Context, refresh bool) provider.CatalogSnapshot {
	return e.catalog.Snapshot(ctx, refresh)
}

const lazyPruneEvery = time.Hour

// lazyPrune prunes at most once per lazyPruneEvery; the first call always
// prunes. It runs detached from any caller's context and ignores errors.
//
// A call that finds a prune already running skips instead of waiting.
func (e *Engine) lazyPrune() {
	if !e.pruneMu.TryLock() {
		return
	}
	defer e.pruneMu.Unlock()
	now := e.opts.Now()
	if !e.lastPrune.IsZero() && now.Sub(e.lastPrune) < lazyPruneEvery {
		return
	}
	e.lastPrune = now
	_, _ = e.Prune(context.Background(), PruneRequest{})
}
