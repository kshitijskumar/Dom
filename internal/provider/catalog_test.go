package provider_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kshitijskumar/dom/internal/config"
	"github.com/kshitijskumar/dom/internal/errs"
	"github.com/kshitijskumar/dom/internal/policy"
	"github.com/kshitijskumar/dom/internal/provider"
	"github.com/kshitijskumar/dom/internal/testutil/fakeprovider"
)

type stubDiscoverer struct {
	fakeprovider.Adapter
	name     string
	binary   string
	defaults map[string]provider.Alias
	probeFn  func(ctx context.Context, binary string) ([]provider.DiscoveredModel, error)
	calls    atomic.Int32
}

func (s *stubDiscoverer) Name() string { return s.name }

func (s *stubDiscoverer) DefaultAliases() map[string]provider.Alias { return s.defaults }

func (s *stubDiscoverer) FindBinary(override string) (string, error) {
	if override != "" {
		return override, nil
	}
	return s.binary, nil
}

func (s *stubDiscoverer) DiscoverModels(ctx context.Context, binary string) ([]provider.DiscoveredModel, error) {
	s.calls.Add(1)
	return s.probeFn(ctx, binary)
}

func writeFakeBinary(t *testing.T, dir, name, content string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(content), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestCatalogTTLDiskPersistenceAndInvalidation(t *testing.T) {
	dir := t.TempDir()
	bin := writeFakeBinary(t, dir, "agy", "v1")
	cachePath := filepath.Join(dir, "models-cache.json")

	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }

	agy := &stubDiscoverer{
		name:   "agy",
		binary: bin,
		probeFn: func(context.Context, string) ([]provider.DiscoveredModel, error) {
			return []provider.DiscoveredModel{
				{ID: "gemini-4-neon", ShortAliases: []string{"neon"}, SupportedEfforts: []policy.Effort{policy.EffortLow, policy.EffortHigh}},
			}, nil
		},
	}
	reg := provider.Registry{"agy": agy}
	cat := provider.NewCatalog(provider.CatalogOptions{
		Registry:  reg,
		Config:    config.Default(),
		CachePath: cachePath,
		Now:       clock,
	})

	// First resolve probes once.
	_, al, err := cat.Resolve(context.Background(), "", "neon")
	if err != nil || al.Provider != "agy" || al.Model != "gemini-4-neon" {
		t.Fatalf("resolve neon: %+v %v", al, err)
	}
	if agy.calls.Load() != 1 {
		t.Fatalf("calls = %d, want 1", agy.calls.Load())
	}

	// Second fresh Catalog loads from disk cache within 1h TTL without probing.
	agy2 := &stubDiscoverer{
		name:    "agy",
		binary:  bin,
		probeFn: agy.probeFn,
	}
	cat2 := provider.NewCatalog(provider.CatalogOptions{
		Registry:  provider.Registry{"agy": agy2},
		Config:    config.Default(),
		CachePath: cachePath,
		Now:       clock,
	})
	_, al, err = cat2.Resolve(context.Background(), "", "neon")
	if err != nil || al.Model != "gemini-4-neon" {
		t.Fatalf("cat2 resolve neon: %+v %v", al, err)
	}
	if agy2.calls.Load() != 0 {
		t.Fatalf("expected disk cache hit (0 probes), got %d", agy2.calls.Load())
	}

	// Advance past 1h TTL -> re-probes.
	now = now.Add(61 * time.Minute)
	_, _, err = cat2.Resolve(context.Background(), "", "neon")
	if err != nil {
		t.Fatalf("cat2 resolve after TTL: %v", err)
	}
	if agy2.calls.Load() != 1 {
		t.Fatalf("expected re-probe after TTL, got %d", agy2.calls.Load())
	}

	// Changing binary mtime invalidates immediately even within TTL.
	future := now.Add(5 * time.Minute)
	if err := os.Chtimes(bin, future, future); err != nil {
		t.Fatal(err)
	}
	_, _, err = cat2.Resolve(context.Background(), "", "neon")
	if err != nil {
		t.Fatalf("cat2 resolve after mtime change: %v", err)
	}
	if agy2.calls.Load() != 2 {
		t.Fatalf("expected re-probe after mtime change, got %d", agy2.calls.Load())
	}

	// Changing binary size invalidates immediately even within TTL.
	if err := os.WriteFile(bin, []byte("v2-longer-binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	_, _, err = cat2.Resolve(context.Background(), "", "neon")
	if err != nil {
		t.Fatalf("cat2 resolve after size change: %v", err)
	}
	if agy2.calls.Load() != 3 {
		t.Fatalf("expected re-probe after size change, got %d", agy2.calls.Load())
	}
}

func TestCatalogStaleOnTTLFailureAndBackoff(t *testing.T) {
	dir := t.TempDir()
	bin := writeFakeBinary(t, dir, "agy", "v1")
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

	var shouldFail atomic.Bool
	agy := &stubDiscoverer{
		name:   "agy",
		binary: bin,
		probeFn: func(context.Context, string) ([]provider.DiscoveredModel, error) {
			if shouldFail.Load() {
				return nil, errors.New("network timeout")
			}
			return []provider.DiscoveredModel{
				{ID: "gemini-4-neon", ShortAliases: []string{"neon"}},
			}, nil
		},
	}
	cat := provider.NewCatalog(provider.CatalogOptions{
		Registry: provider.Registry{"agy": agy},
		Config:   config.Default(),
		Now:      func() time.Time { return now },
	})

	// Initial success.
	fetchedAt := now
	if _, _, err := cat.Resolve(context.Background(), "", "neon"); err != nil {
		t.Fatalf("initial resolve: %v", err)
	}

	// TTL expires, binary unchanged, probe fails -> stale entry served, backoff applies for 60s.
	now = now.Add(61 * time.Minute)
	shouldFail.Store(true)
	_, al, err := cat.Resolve(context.Background(), "", "neon")
	if err != nil || al.Model != "gemini-4-neon" {
		t.Fatalf("expected stale resolve to succeed, got %+v %v", al, err)
	}
	if agy.calls.Load() != 2 {
		t.Fatalf("calls = %d, want 2", agy.calls.Load())
	}
	snap := cat.Snapshot(context.Background(), false)
	if len(snap.Providers) != 1 || snap.Providers[0].Status != "stale" || !snap.Providers[0].Stale ||
		snap.Providers[0].Error != "network timeout" || snap.Providers[0].FetchedAt == nil || !snap.Providers[0].FetchedAt.Equal(fetchedAt) {
		t.Fatalf("unexpected stale snapshot: %+v", snap.Providers)
	}
	// Snapshot(false) inside 60s backoff must not re-probe.
	if agy.calls.Load() != 2 {
		t.Fatalf("expected backoff to suppress probe, got %d calls", agy.calls.Load())
	}
	// Miss refresh inside 60s backoff must also not re-probe.
	_, _, err = cat.Resolve(context.Background(), "", "totally-unknown")
	if errs.CodeOf(err) != errs.CodeUnknownModel {
		t.Fatalf("got %v, want unknown_model", err)
	}
	if agy.calls.Load() != 2 {
		t.Fatalf("expected backoff to suppress miss refresh, got %d calls", agy.calls.Load())
	}

	// Explicit refresh=true bypasses backoff and recovers immediately.
	shouldFail.Store(false)
	snap = cat.Snapshot(context.Background(), true)
	if agy.calls.Load() != 3 || snap.Providers[0].Status != "ok" || snap.Providers[0].Stale {
		t.Fatalf("expected refresh=true to recover, calls=%d snap=%+v", agy.calls.Load(), snap.Providers)
	}

	// If binary changed and re-probe fails, stale cache is NOT served by Snapshot or Resolve.
	if err := os.WriteFile(bin, []byte("v2-new-binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	shouldFail.Store(true)
	snap = cat.Snapshot(context.Background(), false)
	if snap.Providers[0].Status != "unavailable" || len(snap.Providers[0].Models) != 0 {
		t.Fatalf("expected unavailable after binary change + failure, got %+v", snap.Providers[0])
	}
	if _, _, err := cat.Resolve(context.Background(), "", "neon"); errs.CodeOf(err) != errs.CodeUnknownModel {
		t.Fatalf("expected unknown_model after binary change + failure, got %v", err)
	}
}

func TestCatalogMissRefreshCooldown(t *testing.T) {
	dir := t.TempDir()
	bin := writeFakeBinary(t, dir, "agy", "v1")
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

	var includeHelium atomic.Bool
	agy := &stubDiscoverer{
		name:   "agy",
		binary: bin,
		probeFn: func(context.Context, string) ([]provider.DiscoveredModel, error) {
			out := []provider.DiscoveredModel{{ID: "gemini-4-neon", ShortAliases: []string{"neon"}}}
			if includeHelium.Load() {
				out = append(out, provider.DiscoveredModel{ID: "gemini-helium", ShortAliases: []string{"helium"}})
			}
			return out, nil
		},
	}
	cat := provider.NewCatalog(provider.CatalogOptions{
		Registry: provider.Registry{"agy": agy},
		Config:   config.Default(),
		Now:      func() time.Time { return now },
	})

	// Initial load sees only neon.
	if _, _, err := cat.Resolve(context.Background(), "", "neon"); err != nil {
		t.Fatal(err)
	}
	if agy.calls.Load() != 1 {
		t.Fatalf("calls = %d, want 1", agy.calls.Load())
	}

	// First miss triggers live refresh and finds newly added helium!
	includeHelium.Store(true)
	_, al, err := cat.Resolve(context.Background(), "", "helium")
	if err != nil || al.Model != "gemini-helium" {
		t.Fatalf("expected miss refresh to find helium, got %+v %v", al, err)
	}
	if agy.calls.Load() != 2 {
		t.Fatalf("calls = %d, want 2", agy.calls.Load())
	}

	// Repeated unknown miss within 60s does NOT re-probe.
	_, _, _ = cat.Resolve(context.Background(), "", "nonexistent-1")
	_, _, _ = cat.Resolve(context.Background(), "", "nonexistent-2")
	if agy.calls.Load() != 2 {
		t.Fatalf("expected 60s cooldown to suppress repeated miss probes, got %d", agy.calls.Load())
	}

	// After 60s, miss triggers re-probe again.
	now = now.Add(61 * time.Second)
	_, _, _ = cat.Resolve(context.Background(), "", "nonexistent-3")
	if agy.calls.Load() != 3 {
		t.Fatalf("expected re-probe after cooldown, got %d", agy.calls.Load())
	}
}

func TestCatalogCentralizedCrossProviderDetection(t *testing.T) {
	dir := t.TempDir()
	agyBin := writeFakeBinary(t, dir, "agy", "v1")

	agy := &stubDiscoverer{
		name:   "agy",
		binary: agyBin,
		probeFn: func(context.Context, string) ([]provider.DiscoveredModel, error) {
			return []provider.DiscoveredModel{
				{ID: "gemini-4-neon", ShortAliases: []string{"neon"}},
				{ID: "claude-opus-5-5"},
				{ID: "gpt-6-astra"},
			}, nil
		},
	}
	claude := &stubDiscoverer{
		name:     "claude",
		defaults: map[string]provider.Alias{"opus": {Provider: "claude", Model: "opus"}},
		probeFn:  func(context.Context, string) ([]provider.DiscoveredModel, error) { return nil, nil },
	}
	codex := &stubDiscoverer{
		name:     "codex",
		defaults: map[string]provider.Alias{"codex": {Provider: "codex", Model: ""}},
		probeFn:  func(context.Context, string) ([]provider.DiscoveredModel, error) { return nil, nil },
	}
	reg := provider.Registry{"agy": agy, "claude": claude, "codex": codex}
	cat := provider.NewCatalog(provider.CatalogOptions{Registry: reg, Config: config.Default()})

	// Unqualified claude-opus-5-5 routes to native claude, NOT agy.
	_, al, err := cat.Resolve(context.Background(), "", "claude-opus-5-5")
	if err != nil || al.Provider != "claude" {
		t.Fatalf("claude-opus-5-5 routed to %+v %v, want claude", al, err)
	}
	// Unqualified gpt-6-astra routes to native codex, NOT agy.
	_, al, err = cat.Resolve(context.Background(), "", "gpt-6-astra")
	if err != nil || al.Provider != "codex" {
		t.Fatalf("gpt-6-astra routed to %+v %v, want codex", al, err)
	}
	// Explicit agy:claude-opus-5-5 routes to agy.
	_, al, err = cat.Resolve(context.Background(), "", "agy:claude-opus-5-5")
	if err != nil || al.Provider != "agy" || al.Model != "claude-opus-5-5" {
		t.Fatalf("agy:claude-opus-5-5 routed to %+v %v, want agy", al, err)
	}
	// Snapshot marks claude-* and gpt-* under agy as cross_provider.
	snap := cat.Snapshot(context.Background(), false)
	for _, p := range snap.Providers {
		if p.Provider != "agy" {
			continue
		}
		for _, m := range p.Models {
			wantCross := m.ID == "claude-opus-5-5" || m.ID == "gpt-6-astra"
			if m.CrossProvider != wantCross {
				t.Errorf("model %s CrossProvider=%v, want %v", m.ID, m.CrossProvider, wantCross)
			}
		}
	}
}

func TestCatalogSingleFlightWarmup(t *testing.T) {
	dir := t.TempDir()
	bin := writeFakeBinary(t, dir, "agy", "v1")
	started := make(chan struct{})
	release := make(chan struct{})

	agy := &stubDiscoverer{
		name:   "agy",
		binary: bin,
		probeFn: func(context.Context, string) ([]provider.DiscoveredModel, error) {
			close(started)
			<-release
			return []provider.DiscoveredModel{{ID: "gemini-4-neon", ShortAliases: []string{"neon"}}}, nil
		},
	}
	cat := provider.NewCatalog(provider.CatalogOptions{
		Registry: provider.Registry{"agy": agy},
		Config:   config.Default(),
	})

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		cat.Warm(context.Background())
	}()
	<-started
	var resolved provider.Alias
	var resolveErr error
	go func() {
		defer wg.Done()
		_, resolved, resolveErr = cat.Resolve(context.Background(), "", "neon")
	}()
	time.Sleep(20 * time.Millisecond)
	close(release)
	wg.Wait()

	if resolveErr != nil || resolved.Model != "gemini-4-neon" {
		t.Fatalf("resolve during warm: %+v %v", resolved, resolveErr)
	}
	if agy.calls.Load() != 1 {
		t.Fatalf("expected single-flight probe (calls=1), got %d", agy.calls.Load())
	}
}

func TestCatalogCorruptCacheRecovered(t *testing.T) {
	dir := t.TempDir()
	bin := writeFakeBinary(t, dir, "agy", "v1")
	cachePath := filepath.Join(dir, "models-cache.json")
	if err := os.WriteFile(cachePath, []byte("{corrupt json"), 0o600); err != nil {
		t.Fatal(err)
	}
	agy := &stubDiscoverer{
		name:   "agy",
		binary: bin,
		probeFn: func(context.Context, string) ([]provider.DiscoveredModel, error) {
			return []provider.DiscoveredModel{{ID: "gemini-helium", ShortAliases: []string{"helium"}}}, nil
		},
	}
	cat := provider.NewCatalog(provider.CatalogOptions{
		Registry:  provider.Registry{"agy": agy},
		Config:    config.Default(),
		CachePath: cachePath,
	})
	_, al, err := cat.Resolve(context.Background(), "", "helium")
	if err != nil || al.Model != "gemini-helium" {
		t.Fatalf("expected recovery from corrupt cache, got %+v %v", al, err)
	}
	if !slices.Equal(cat.LookupModel(context.Background(), "agy", "gemini-helium").ShortAliases, []string{"helium"}) {
		t.Fatal("LookupModel failed after recovery")
	}
}

func TestCatalogCancelledCtxDoesNotPoisonBackoff(t *testing.T) {
	dir := t.TempDir()
	bin := writeFakeBinary(t, dir, "agy", "v1")
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

	agy := &stubDiscoverer{
		name:   "agy",
		binary: bin,
		probeFn: func(ctx context.Context, _ string) ([]provider.DiscoveredModel, error) {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			return []provider.DiscoveredModel{{ID: "gemini-4-neon", ShortAliases: []string{"neon"}}}, nil
		},
	}
	cat := provider.NewCatalog(provider.CatalogOptions{
		Registry: provider.Registry{"agy": agy},
		Config:   config.Default(),
		Now:      func() time.Time { return now },
	})

	cancelledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	_, _, err := cat.Resolve(cancelledCtx, "", "neon")
	if errs.CodeOf(err) != errs.CodeUnknownModel {
		t.Fatalf("expected unknown_model with cancelled ctx, got %v", err)
	}
	// Immediately afterward with a live ctx, the provider must NOT be backed off.
	_, al, err := cat.Resolve(context.Background(), "", "neon")
	if err != nil || al.Model != "gemini-4-neon" {
		t.Fatalf("expected immediate retry after cancelled ctx to succeed, got %+v %v", al, err)
	}
}
