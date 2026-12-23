package provider_test

import (
	"context"
	"strings"
	"testing"

	"github.com/kshitijskumar/dom/internal/config"
	"github.com/kshitijskumar/dom/internal/errs"
	"github.com/kshitijskumar/dom/internal/policy"
	"github.com/kshitijskumar/dom/internal/provider"
	"github.com/kshitijskumar/dom/internal/testutil/fakeprovider"
)

func reg() provider.Registry { return fakeprovider.Registry(&fakeprovider.Adapter{}) }

func newCat(r provider.Registry, cfg config.Config) *provider.Catalog {
	return provider.NewCatalog(provider.CatalogOptions{
		Registry: r,
		Config:   cfg,
	})
}

func TestResolveDefaultAlias(t *testing.T) {
	cat := newCat(reg(), config.Default())
	_, al, err := cat.Resolve(context.Background(), "", "fake-deep")
	if err != nil || al.Provider != "fake" || al.Model != "fake-model-deep" || al.Effort != policy.EffortHigh {
		t.Fatalf("%+v %v", al, err)
	}
}

func TestConfigAliasOverridesDefault(t *testing.T) {
	cfg := config.Default()
	cfg.Aliases["fake-fast"] = config.AliasConfig{Provider: "fake", Model: "override"}
	cat := newCat(reg(), cfg)
	_, al, err := cat.Resolve(context.Background(), "", "fake-fast")
	if err != nil || al.Model != "override" {
		t.Fatalf("%+v %v", al, err)
	}
}

func TestRawPassthrough(t *testing.T) {
	cat := newCat(reg(), config.Default())
	_, al, err := cat.Resolve(context.Background(), "fake", "brand-new-model")
	if err != nil || al.Model != "brand-new-model" {
		t.Fatalf("%+v %v", al, err)
	}
}

func TestParseProviderPrefix(t *testing.T) {
	r := provider.Registry{
		"claude": &twin{name: "claude"},
		"agy":    &twin{name: "agy"},
		"codex":  &twin{name: "codex"},
	}

	t.Run("explicit prefix routes", func(t *testing.T) {
		p, m, err := provider.ParseProviderPrefix(r, "", "agy:claude-opus-5-5")
		if err != nil || p != "agy" || m != "claude-opus-5-5" {
			t.Fatalf("got (%q, %q, %v)", p, m, err)
		}
	})
	t.Run("redundant matching prefix stripped", func(t *testing.T) {
		p, m, err := provider.ParseProviderPrefix(r, "agy", "agy:claude-opus-5-5")
		if err != nil || p != "agy" || m != "claude-opus-5-5" {
			t.Fatalf("got (%q, %q, %v)", p, m, err)
		}
	})
	t.Run("conflicting prefix rejected", func(t *testing.T) {
		_, _, err := provider.ParseProviderPrefix(r, "claude", "agy:claude-opus-5-5")
		if errs.CodeOf(err) != errs.CodeInvalidRequest {
			t.Fatalf("got %v, want invalid_request", err)
		}
	})
	t.Run("empty model after prefix rejected", func(t *testing.T) {
		_, _, err := provider.ParseProviderPrefix(r, "", "agy:")
		if errs.CodeOf(err) != errs.CodeInvalidRequest {
			t.Fatalf("got %v, want invalid_request", err)
		}
	})
	t.Run("non-provider colon left untouched", func(t *testing.T) {
		p, m, err := provider.ParseProviderPrefix(r, "", "foo:bar")
		if err != nil || p != "" || m != "foo:bar" {
			t.Fatalf("got (%q, %q, %v)", p, m, err)
		}
	})
}

func TestPrefixConventionsRouting(t *testing.T) {
	r := provider.Registry{
		"claude": &twin{name: "claude"},
		"agy":    &twin{name: "agy"},
		"codex":  &twin{name: "codex"},
	}
	cat := newCat(r, config.Default())
	cases := []struct {
		model        string
		wantProvider string
	}{
		{"claude-opus-5-6", "claude"},
		{"claude-fable-5-2", "claude"},
		{"gemini-future", "agy"},
		{"gpt-7-new", "codex"},
		{"o1-pro", "codex"},
		{"o3-mini", "codex"},
		{"o4-mini", "codex"},
		{"codex-mini", "codex"},
	}
	for _, tc := range cases {
		_, al, err := cat.Resolve(context.Background(), "", tc.model)
		if err != nil || al.Provider != tc.wantProvider || al.Model != tc.model {
			t.Errorf("Resolve(%q) = (%+v, %v), want provider %q", tc.model, al, err, tc.wantProvider)
		}
	}
}

func TestResolveErrors(t *testing.T) {
	cat := newCat(reg(), config.Default())
	for _, tc := range []struct {
		provider, model string
		want            errs.Code
	}{
		{"", "no-such-alias", errs.CodeUnknownModel},
		{"", "fake-model-fast", errs.CodeUnknownModel}, // bare raw id, no provider
		{"nope", "m", errs.CodeUnknownProvider},
		{"fake", "", errs.CodeInvalidRequest},
		{"fake", "fake:", errs.CodeInvalidRequest},
		{"", "fake:", errs.CodeInvalidRequest},
	} {
		_, _, err := cat.Resolve(context.Background(), tc.provider, tc.model)
		if errs.CodeOf(err) != tc.want {
			t.Errorf("%+v: got %v want %s", tc, err, tc.want)
		}
		if tc.want == errs.CodeUnknownModel {
			msg := err.Error()
			for _, hint := range []string{"provider", "provider:model", "[aliases.", "dom models", "list_models"} {
				if !strings.Contains(msg, hint) {
					t.Errorf("unknown_model error %q missing hint %q", msg, hint)
				}
			}
		}
	}
}

func TestEffortClamp(t *testing.T) {
	_, eff, err := (&fakeprovider.Adapter{}).Resolve("m", policy.EffortMax, nil)
	if err != nil || eff != policy.EffortHigh {
		t.Fatalf("%v %v", eff, err)
	}
}

type twin struct {
	fakeprovider.Adapter
	name string
}

func (t *twin) Name() string { return t.name }
func (t *twin) DefaultAliases() map[string]provider.Alias {
	return map[string]provider.Alias{"shared": {Model: "m-" + t.name}}
}

func TestAmbiguousDefaultAlias(t *testing.T) {
	r := provider.Registry{"one": &twin{name: "one"}, "two": &twin{name: "two"}}
	if _, _, err := newCat(r, config.Default()).Resolve(context.Background(), "", "shared"); errs.CodeOf(err) != errs.CodeAmbiguousModel {
		t.Fatalf("got %v", err)
	}
	// A config alias of that name wins, and an explicit provider needs no alias.
	cfg := config.Default()
	cfg.Aliases["shared"] = config.AliasConfig{Provider: "two", Model: "chosen"}
	if _, al, err := newCat(r, cfg).Resolve(context.Background(), "", "shared"); err != nil || al.Provider != "two" || al.Model != "chosen" {
		t.Fatalf("%+v %v", al, err)
	}
	if _, al, err := newCat(r, config.Default()).Resolve(context.Background(), "one", "shared"); err != nil || al.Model != "shared" {
		t.Fatalf("%+v %v", al, err)
	}
}
