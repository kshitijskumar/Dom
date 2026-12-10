package provider_test

import (
	"errors"
	"testing"

	"github.com/kshitijskumar/dom/internal/config"
	"github.com/kshitijskumar/dom/internal/errs"
	"github.com/kshitijskumar/dom/internal/policy"
	"github.com/kshitijskumar/dom/internal/provider"
	"github.com/kshitijskumar/dom/internal/testutil/fakeprovider"
)

func reg() provider.Registry { return fakeprovider.Registry(&fakeprovider.Adapter{}) }

func code(err error) errs.Code {
	var re *errs.Error
	if errors.As(err, &re) {
		return re.Code
	}
	return ""
}

func TestResolveDefaultAlias(t *testing.T) {
	_, al, err := provider.Resolve(reg(), config.Default(), "", "fake-deep")
	if err != nil || al.Provider != "fake" || al.Model != "fake-model-deep" || al.Effort != policy.EffortHigh {
		t.Fatalf("%+v %v", al, err)
	}
}

func TestConfigAliasOverridesDefault(t *testing.T) {
	cfg := config.Default()
	cfg.Aliases["fake-fast"] = config.AliasConfig{Provider: "fake", Model: "override"}
	_, al, err := provider.Resolve(reg(), cfg, "", "fake-fast")
	if err != nil || al.Model != "override" {
		t.Fatalf("%+v %v", al, err)
	}
}

func TestRawPassthrough(t *testing.T) {
	_, al, err := provider.Resolve(reg(), config.Default(), "fake", "brand-new-model")
	if err != nil || al.Model != "brand-new-model" {
		t.Fatalf("%+v %v", al, err)
	}
}

func TestResolveErrors(t *testing.T) {
	for _, tc := range []struct {
		provider, model string
		want            errs.Code
	}{
		{"", "no-such-alias", errs.CodeUnknownModel},
		{"", "fake-model-fast", errs.CodeUnknownModel}, // bare raw id, no provider
		{"nope", "m", errs.CodeUnknownProvider},
		{"fake", "", errs.CodeInvalidRequest},
	} {
		_, _, err := provider.Resolve(reg(), config.Default(), tc.provider, tc.model)
		if code(err) != tc.want {
			t.Errorf("%+v: got %v want %s", tc, err, tc.want)
		}
	}
}

func TestEffortClamp(t *testing.T) {
	_, eff, err := (&fakeprovider.Adapter{}).Resolve("m", policy.EffortMax)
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
	if _, _, err := provider.Resolve(r, config.Default(), "", "shared"); code(err) != errs.CodeAmbiguousModel {
		t.Fatalf("got %v", err)
	}
	// A config alias of that name wins, and an explicit provider needs no alias.
	cfg := config.Default()
	cfg.Aliases["shared"] = config.AliasConfig{Provider: "two", Model: "chosen"}
	if _, al, err := provider.Resolve(r, cfg, "", "shared"); err != nil || al.Provider != "two" || al.Model != "chosen" {
		t.Fatalf("%+v %v", al, err)
	}
	if _, al, err := provider.Resolve(r, config.Default(), "one", "shared"); err != nil || al.Model != "shared" {
		t.Fatalf("%+v %v", al, err)
	}
}
