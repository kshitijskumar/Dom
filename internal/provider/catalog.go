package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/kshitijskumar/dom/internal/config"
	"github.com/kshitijskumar/dom/internal/errs"
	"github.com/kshitijskumar/dom/internal/policy"
)

const (
	catalogTTL           = time.Hour
	missRefreshCooldown  = 60 * time.Second
	failureRetryCooldown = 60 * time.Second
	diskCacheVersion     = 1
)

// ModelDiscoverer is optionally implemented by adapters that can probe their
// local CLI for available models and supported effort tiers.
type ModelDiscoverer interface {
	DiscoverModels(ctx context.Context, binary string) ([]DiscoveredModel, error)
}

// DiscoveredModel describes one model returned by a provider's discovery probe.
type DiscoveredModel struct {
	ID               string          `json:"id"`
	DisplayName      string          `json:"display_name,omitempty"`
	SupportedEfforts []policy.Effort `json:"supported_efforts,omitempty"`
	Hidden           bool            `json:"hidden,omitempty"`
	Priority         int             `json:"priority,omitempty"`
	ShortAliases     []string        `json:"short_aliases,omitempty"`
	CrossProvider    bool            `json:"cross_provider,omitempty"`
}

// CatalogOptions configures a Catalog.
type CatalogOptions struct {
	Registry  Registry
	Config    config.Config
	CachePath string           // empty disables disk cache I/O
	Now       func() time.Time // default time.Now
}

// CatalogSnapshot is the structured view returned by dom models and list_models.
type CatalogSnapshot struct {
	UserAliases       []UserAliasEntry      `json:"user_aliases"`
	EvergreenAliases  []EvergreenAliasEntry `json:"evergreen_aliases"`
	Providers         []ProviderCatalogView `json:"providers"`
	PrefixConventions []PrefixConvention    `json:"prefix_conventions"`
}

// UserAliasEntry represents one [aliases.<name>] entry from config.toml.
type UserAliasEntry struct {
	Alias    string        `json:"alias"`
	Provider string        `json:"provider"`
	Model    string        `json:"model"`
	Effort   policy.Effort `json:"effort,omitempty"`
}

// EvergreenAliasEntry represents one CLI-native alias declared by an adapter.
type EvergreenAliasEntry struct {
	Alias         string        `json:"alias"`
	Provider      string        `json:"provider"`
	Model         string        `json:"model,omitempty"`
	ResolvedModel string        `json:"resolved_model,omitempty"`
	Effort        policy.Effort `json:"effort,omitempty"`
}

// ProviderCatalogView summarizes one discoverable provider's catalog state.
type ProviderCatalogView struct {
	Provider  string            `json:"provider"`
	Status    string            `json:"status"` // "ok", "stale", or "unavailable"
	Stale     bool              `json:"stale,omitempty"`
	FetchedAt *time.Time        `json:"fetched_at,omitempty"`
	Error     string            `json:"error,omitempty"`
	Models    []DiscoveredModel `json:"models"`
}

type diskCache struct {
	Version   int                        `json:"version"`
	Providers map[string]cachedProvider  `json:"providers"`
}

type cachedProvider struct {
	BinaryPath           string            `json:"binary_path"`
	BinaryMtimeUnixNano  int64             `json:"binary_mtime_unix_nano"`
	BinarySize           int64             `json:"binary_size"`
	FetchedAt            time.Time         `json:"fetched_at"`
	Models               []DiscoveredModel `json:"models"`
}

type probeCall struct {
	done chan struct{}
}

type providerResult struct {
	entry     *cachedProvider
	stale     bool
	errString string
}

// Catalog caches discovered provider models in memory and optionally on disk,
// and implements hybrid model resolution.
type Catalog struct {
	reg       Registry
	cfg       config.Config
	cachePath string
	now       func() time.Time

	mu              sync.Mutex
	loadedDisk      bool
	entries         map[string]cachedProvider
	inflight        map[string]*probeCall
	lastErr         map[string]string
	failedAt        map[string]time.Time
	lastMissRefresh map[string]time.Time
}

// NewCatalog creates a new model catalog.
func NewCatalog(opts CatalogOptions) *Catalog {
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	return &Catalog{
		reg:             opts.Registry,
		cfg:             opts.Config,
		cachePath:       opts.CachePath,
		now:             now,
		entries:         map[string]cachedProvider{},
		inflight:        map[string]*probeCall{},
		lastErr:         map[string]string{},
		failedAt:        map[string]time.Time{},
		lastMissRefresh: map[string]time.Time{},
	}
}

func (c *Catalog) discoverableProviders() []string {
	var out []string
	for _, name := range sortedNames(c.reg) {
		if _, ok := c.reg[name].(ModelDiscoverer); ok {
			out = append(out, name)
		}
	}
	return out
}

// Warm refreshes any stale or missing discoverable provider catalogs in parallel.
// Callers may invoke it in a goroutine to avoid blocking startup.
func (c *Catalog) Warm(ctx context.Context) {
	names := c.discoverableProviders()
	if len(names) == 0 {
		return
	}
	var wg sync.WaitGroup
	for _, name := range names {
		wg.Add(1)
		go func(p string) {
			defer wg.Done()
			_ = c.ensureProvider(ctx, p, false)
		}(name)
	}
	wg.Wait()
}

// Resolve picks the adapter and resolved model alias for a request using the
// hybrid resolution pipeline:
//  1. explicit provider / provider:model
//  2. user config [aliases.*]
//  3. evergreen CLI-native aliases
//  4. discovered catalog exact IDs, suffixed IDs, and derived short aliases
//  5. prefix conventions
//  6. one rate-limited live refresh retry of step 4
//  7. unknown_model error with actionable hints
func (c *Catalog) Resolve(ctx context.Context, providerName, model string) (Adapter, Alias, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	// Step 1: explicit provider / provider:model prefix.
	providerName, model, err := ParseProviderPrefix(c.reg, providerName, model)
	if err != nil {
		return nil, Alias{}, err
	}
	if providerName != "" {
		a, err := c.reg.Lookup(providerName)
		if err != nil {
			return nil, Alias{}, err
		}
		return a, Alias{Provider: providerName, Model: model}, nil
	}

	// Step 2: user config [aliases.*].
	if ac, ok := c.cfg.Aliases[model]; ok {
		a, ok := c.reg[ac.Provider]
		if !ok {
			return nil, Alias{}, errs.New(errs.CodeUnknownProvider, fmt.Sprintf("alias %q names unknown provider %q", model, ac.Provider))
		}
		return a, Alias(ac), nil
	}

	// Step 3: evergreen CLI-native aliases.
	if a, al, matched, err := c.resolveEvergreen(ctx, model); err != nil {
		return nil, Alias{}, err
	} else if matched {
		return a, al, nil
	}

	// Step 4: discovered catalog exact IDs and derived short aliases.
	for _, p := range c.discoverableProviders() {
		_ = c.ensureProvider(ctx, p, false)
	}
	if a, al, matched, err := c.matchCatalog(model); err != nil {
		return nil, Alias{}, err
	} else if matched {
		return a, al, nil
	}

	// Step 5: prefix conventions.
	for _, pc := range PrefixConventions(c.reg) {
		if strings.HasPrefix(model, pc.Prefix) {
			return c.reg[pc.Provider], Alias{Provider: pc.Provider, Model: model}, nil
		}
	}

	// Step 6: one rate-limited live refresh retry of step 4.
	if c.refreshOnMiss(ctx) {
		if a, al, matched, err := c.matchCatalog(model); err != nil {
			return nil, Alias{}, err
		} else if matched {
			return a, al, nil
		}
	}

	// Step 7: actionable unknown_model error.
	return nil, Alias{}, errs.New(errs.CodeUnknownModel, fmt.Sprintf(
		"unknown model or alias %q; pass explicit provider or provider:model (e.g. agy:%s), define [aliases.%s] in ~/.config/dom/config.toml, or run `dom models` / `list_models` to inspect available models",
		model, model, model))
}

func (c *Catalog) resolveEvergreen(ctx context.Context, model string) (Adapter, Alias, bool, error) {
	var (
		found   Adapter
		alias   Alias
		matches []string
	)
	for _, name := range sortedNames(c.reg) {
		a := c.reg[name]
		if al, ok := a.DefaultAliases()[model]; ok {
			if al.Provider == "" {
				al.Provider = name
			}
			found, alias = a, al
			matches = append(matches, name)
		}
	}
	switch len(matches) {
	case 0:
		return nil, Alias{}, false, nil
	case 1:
		if alias.Model == "" {
			if _, ok := found.(ModelDiscoverer); ok {
				alias.Model = c.DefaultModel(ctx, alias.Provider)
			}
		}
		return found, alias, true, nil
	default:
		return nil, Alias{}, false, errs.New(errs.CodeAmbiguousModel, fmt.Sprintf(
			"alias %q is defined by several providers (%s); pass provider or define it in the config", model, strings.Join(matches, ", ")))
	}
}

func (c *Catalog) matchCatalog(model string) (Adapter, Alias, bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	type hit struct {
		provider string
		model    string
	}
	var hits []hit
	for _, name := range sortedNames(c.reg) {
		entry, ok := c.entries[name]
		if !ok {
			continue
		}
		if matchedModel, ok := matchProviderModels(entry.Models, model); ok {
			hits = append(hits, hit{provider: name, model: matchedModel})
		}
	}
	switch len(hits) {
	case 0:
		return nil, Alias{}, false, nil
	case 1:
		h := hits[0]
		return c.reg[h.provider], Alias{Provider: h.provider, Model: h.model}, true, nil
	default:
		providers := make([]string, len(hits))
		for i, h := range hits {
			providers[i] = h.provider
		}
		return nil, Alias{}, false, errs.New(errs.CodeAmbiguousModel, fmt.Sprintf(
			"model %q is offered by several providers (%s); pass provider, provider:model, or define it in ~/.config/dom/config.toml",
			model, strings.Join(providers, ", ")))
	}
}

func matchProviderModels(models []DiscoveredModel, query string) (string, bool) {
	// Pass 1: exact ID or exact base+supported-effort-suffix match.
	for _, m := range models {
		if m.CrossProvider || m.Hidden {
			continue
		}
		if m.ID == query {
			return m.ID, true
		}
		for _, eff := range m.SupportedEfforts {
			if m.ID+"-"+string(eff) == query {
				return query, true
			}
		}
	}
	// Pass 2: derived short alias match.
	for _, m := range models {
		if m.CrossProvider || m.Hidden {
			continue
		}
		if slices.Contains(m.ShortAliases, query) {
			return m.ID, true
		}
	}
	return "", false
}

// LookupModel returns discovered metadata for providerName and model, or nil
// when unavailable. Hidden models are included so callers can clamp effort if
// explicitly requested.
func (c *Catalog) LookupModel(ctx context.Context, providerName, model string) *DiscoveredModel {
	if providerName == "" || model == "" {
		return nil
	}
	if _, ok := c.reg[providerName].(ModelDiscoverer); !ok {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	res := c.ensureProvider(ctx, providerName, false)
	if res.entry == nil {
		return nil
	}
	for i := range res.entry.Models {
		if res.entry.Models[i].ID == model {
			return cloneModel(&res.entry.Models[i])
		}
	}
	return nil
}

// DefaultModel returns the highest-priority (lowest Priority integer) visible
// non-cross-provider model ID for providerName, or "" when unavailable.
func (c *Catalog) DefaultModel(ctx context.Context, providerName string) string {
	if _, ok := c.reg[providerName].(ModelDiscoverer); !ok {
		return ""
	}
	if ctx == nil {
		ctx = context.Background()
	}
	res := c.ensureProvider(ctx, providerName, false)
	if res.entry == nil {
		return ""
	}
	var (
		found bool
		best  DiscoveredModel
	)
	for _, m := range res.entry.Models {
		if m.Hidden || m.CrossProvider {
			continue
		}
		if !found || m.Priority < best.Priority || (m.Priority == best.Priority && m.ID < best.ID) {
			best = m
			found = true
		}
	}
	if !found {
		return ""
	}
	return best.ID
}

// Snapshot returns the full structured catalog snapshot for dom models and
// list_models. When refresh is true, every discoverable provider is probed
// live, bypassing TTL, miss-refresh cooldown, and failure retry backoff.
func (c *Catalog) Snapshot(ctx context.Context, refresh bool) CatalogSnapshot {
	if ctx == nil {
		ctx = context.Background()
	}
	names := c.discoverableProviders()
	results := make(map[string]providerResult, len(names))
	if len(names) > 0 {
		var (
			wg sync.WaitGroup
			mu sync.Mutex
		)
		for _, name := range names {
			wg.Add(1)
			go func(p string) {
				defer wg.Done()
				res := c.ensureProvider(ctx, p, refresh)
				mu.Lock()
				results[p] = res
				mu.Unlock()
			}(name)
		}
		wg.Wait()
	}

	userAliases := make([]UserAliasEntry, 0, len(c.cfg.Aliases))
	for name, ac := range c.cfg.Aliases {
		userAliases = append(userAliases, UserAliasEntry{
			Alias:    name,
			Provider: ac.Provider,
			Model:    ac.Model,
			Effort:   ac.Effort,
		})
	}
	sort.Slice(userAliases, func(i, j int) bool {
		return userAliases[i].Alias < userAliases[j].Alias
	})

	evergreen := []EvergreenAliasEntry{}
	for _, p := range sortedNames(c.reg) {
		defaults := c.reg[p].DefaultAliases()
		keys := make([]string, 0, len(defaults))
		for k := range defaults {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			al := defaults[k]
			prov := al.Provider
			if prov == "" {
				prov = p
			}
			entry := EvergreenAliasEntry{
				Alias:    k,
				Provider: prov,
				Model:    al.Model,
				Effort:   al.Effort,
			}
			if entry.Model == "" {
				if res, ok := results[prov]; ok && res.entry != nil {
					entry.ResolvedModel = bestVisibleModelID(res.entry.Models)
				}
			}
			evergreen = append(evergreen, entry)
		}
	}

	providers := make([]ProviderCatalogView, 0, len(names))
	for _, p := range names {
		res := results[p]
		view := ProviderCatalogView{
			Provider: p,
			Models:   []DiscoveredModel{},
		}
		switch {
		case res.entry != nil && !res.stale:
			view.Status = "ok"
			t := res.entry.FetchedAt
			view.FetchedAt = &t
			view.Models = visibleModels(res.entry.Models)
		case res.entry != nil && res.stale:
			view.Status = "stale"
			view.Stale = true
			t := res.entry.FetchedAt
			view.FetchedAt = &t
			view.Error = res.errString
			view.Models = visibleModels(res.entry.Models)
		default:
			view.Status = "unavailable"
			view.Error = res.errString
		}
		providers = append(providers, view)
	}

	return CatalogSnapshot{
		UserAliases:       userAliases,
		EvergreenAliases:  evergreen,
		Providers:         providers,
		PrefixConventions: PrefixConventions(c.reg),
	}
}

func bestVisibleModelID(models []DiscoveredModel) string {
	var (
		found bool
		best  DiscoveredModel
	)
	for _, m := range models {
		if m.Hidden || m.CrossProvider {
			continue
		}
		if !found || m.Priority < best.Priority || (m.Priority == best.Priority && m.ID < best.ID) {
			best = m
			found = true
		}
	}
	if !found {
		return ""
	}
	return best.ID
}

func visibleModels(models []DiscoveredModel) []DiscoveredModel {
	out := make([]DiscoveredModel, 0, len(models))
	for _, m := range models {
		if m.Hidden {
			continue
		}
		out = append(out, *cloneModel(&m))
	}
	return out
}

func (c *Catalog) refreshOnMiss(ctx context.Context) bool {
	now := c.now()
	var toRefresh []string
	c.mu.Lock()
	for _, p := range c.discoverableProviders() {
		if last, ok := c.lastMissRefresh[p]; ok && now.Sub(last) < missRefreshCooldown {
			continue
		}
		if failAt, ok := c.failedAt[p]; ok && now.Sub(failAt) < failureRetryCooldown {
			continue
		}
		c.lastMissRefresh[p] = now
		toRefresh = append(toRefresh, p)
	}
	c.mu.Unlock()

	if len(toRefresh) == 0 {
		return false
	}
	var (
		wg        sync.WaitGroup
		mu        sync.Mutex
		refreshed bool
	)
	for _, p := range toRefresh {
		wg.Add(1)
		go func(name string) {
			defer wg.Done()
			res := c.ensureProvider(ctx, name, true)
			if res.entry != nil && !res.stale {
				mu.Lock()
				refreshed = true
				mu.Unlock()
			}
		}(p)
	}
	wg.Wait()
	return refreshed
}

func (c *Catalog) ensureProvider(ctx context.Context, name string, force bool) providerResult {
	adapter, ok := c.reg[name]
	if !ok {
		return providerResult{errString: fmt.Sprintf("unknown provider %q", name)}
	}
	discoverer, ok := adapter.(ModelDiscoverer)
	if !ok {
		return providerResult{}
	}

	c.mu.Lock()
	c.loadDiskLocked()
	c.mu.Unlock()

	bin, binErr := adapter.FindBinary(c.cfg.Providers[name].Binary)
	var binMtime, binSize int64
	if binErr == nil {
		st, statErr := os.Stat(bin)
		if statErr != nil {
			binErr = statErr
		} else {
			binMtime = st.ModTime().UnixNano()
			binSize = st.Size()
		}
	}

	now := c.now()
	c.mu.Lock()
	cached, hasCached := c.entries[name]
	binaryMatches := hasCached && binErr == nil &&
		cached.BinaryPath == bin &&
		cached.BinaryMtimeUnixNano == binMtime &&
		cached.BinarySize == binSize
	fresh := binaryMatches && now.Sub(cached.FetchedAt) >= 0 && now.Sub(cached.FetchedAt) < catalogTTL

	if !force && fresh {
		cp := cloneCached(cached)
		c.mu.Unlock()
		return providerResult{entry: &cp}
	}

	if binErr != nil {
		errStr := binErr.Error()
		c.lastErr[name] = errStr
		c.failedAt[name] = now
		c.mu.Unlock()
		return providerResult{errString: errStr}
	}

	if !force {
		if failAt, ok := c.failedAt[name]; ok && now.Sub(failAt) >= 0 && now.Sub(failAt) < failureRetryCooldown {
			errStr := c.lastErr[name]
			var cp *cachedProvider
			stale := false
			if binaryMatches {
				cl := cloneCached(cached)
				cp = &cl
				stale = true
			}
			c.mu.Unlock()
			return providerResult{entry: cp, stale: stale, errString: errStr}
		}
	}

	// Single-flight: join an existing probe for this provider if one is running.
	if call, ok := c.inflight[name]; ok {
		c.mu.Unlock()
		select {
		case <-call.done:
		case <-ctx.Done():
			return providerResult{errString: ctx.Err().Error()}
		}
		return c.currentState(name, bin, binMtime, binSize)
	}

	call := &probeCall{done: make(chan struct{})}
	c.inflight[name] = call
	c.mu.Unlock()

	models, probeErr := discoverer.DiscoverModels(ctx, bin)
	probeNow := c.now()

	c.mu.Lock()
	delete(c.inflight, name)
	close(call.done)

	if probeErr != nil {
		errStr := probeErr.Error()
		if ctx.Err() == nil {
			c.lastErr[name] = errStr
			c.failedAt[name] = probeNow
		}
		var cp *cachedProvider
		stale := false
		if binaryMatches {
			cl := cloneCached(cached)
			cp = &cl
			stale = true
		}
		c.mu.Unlock()
		return providerResult{entry: cp, stale: stale, errString: errStr}
	}

	tagCrossProvider(c.reg, name, models)
	entry := cachedProvider{
		BinaryPath:          bin,
		BinaryMtimeUnixNano: binMtime,
		BinarySize:          binSize,
		FetchedAt:           probeNow,
		Models:              models,
	}
	c.entries[name] = entry
	delete(c.lastErr, name)
	delete(c.failedAt, name)
	snapshotToWrite := cloneEntriesMap(c.entries)
	c.mu.Unlock()

	c.saveDisk(snapshotToWrite)
	cp := cloneCached(entry)
	return providerResult{entry: &cp}
}

func (c *Catalog) currentState(name, bin string, binMtime, binSize int64) providerResult {
	c.mu.Lock()
	defer c.mu.Unlock()
	cached, hasCached := c.entries[name]
	binaryMatches := hasCached &&
		cached.BinaryPath == bin &&
		cached.BinaryMtimeUnixNano == binMtime &&
		cached.BinarySize == binSize
	if errStr := c.lastErr[name]; errStr != "" {
		if binaryMatches {
			cp := cloneCached(cached)
			return providerResult{entry: &cp, stale: true, errString: errStr}
		}
		return providerResult{errString: errStr}
	}
	if binaryMatches {
		cp := cloneCached(cached)
		return providerResult{entry: &cp}
	}
	return providerResult{}
}

func tagCrossProvider(reg Registry, owner string, models []DiscoveredModel) {
	convs := PrefixConventions(reg)
	for i := range models {
		cross := false
		for _, pc := range convs {
			if pc.Provider != owner && strings.HasPrefix(models[i].ID, pc.Prefix) {
				cross = true
				break
			}
		}
		models[i].CrossProvider = cross
	}
}

func (c *Catalog) loadDiskLocked() {
	if c.loadedDisk {
		return
	}
	c.loadedDisk = true
	if c.cachePath == "" {
		return
	}
	data, err := os.ReadFile(c.cachePath)
	if err != nil {
		return
	}
	var dc diskCache
	if err := json.Unmarshal(data, &dc); err != nil || dc.Version != diskCacheVersion {
		return
	}
	for name, entry := range dc.Providers {
		tagCrossProvider(c.reg, name, entry.Models)
		c.entries[name] = entry
	}
}

func (c *Catalog) saveDisk(entries map[string]cachedProvider) {
	if c.cachePath == "" {
		return
	}
	dc := diskCache{
		Version:   diskCacheVersion,
		Providers: entries,
	}
	data, err := json.MarshalIndent(dc, "", "  ")
	if err != nil {
		return
	}
	data = append(data, '\n')
	_ = writeFileAtomic(c.cachePath, data)
}

func writeFileAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func cloneModel(m *DiscoveredModel) *DiscoveredModel {
	if m == nil {
		return nil
	}
	cp := *m
	if m.SupportedEfforts != nil {
		cp.SupportedEfforts = append([]policy.Effort(nil), m.SupportedEfforts...)
	}
	if m.ShortAliases != nil {
		cp.ShortAliases = append([]string(nil), m.ShortAliases...)
	}
	return &cp
}

func cloneCached(e cachedProvider) cachedProvider {
	cp := e
	if e.Models != nil {
		cp.Models = make([]DiscoveredModel, len(e.Models))
		for i := range e.Models {
			cp.Models[i] = *cloneModel(&e.Models[i])
		}
	}
	return cp
}

func cloneEntriesMap(m map[string]cachedProvider) map[string]cachedProvider {
	out := make(map[string]cachedProvider, len(m))
	for k, v := range m {
		out[k] = cloneCached(v)
	}
	return out
}
