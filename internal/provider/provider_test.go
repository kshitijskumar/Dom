package provider_test

import (
	"errors"
	"testing"

	"github.com/kshitijskumar/dom/internal/config"
	"github.com/kshitijskumar/dom/internal/policy"
	"github.com/kshitijskumar/dom/internal/provider"
	"github.com/kshitijskumar/dom/internal/testutil/fakeprovider"
)

func reg() provider.Registry { return fakeprovider.Registry(&fakeprovider.Adapter{}) }

func code(err error) string {
	var re *provider.ResolveError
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
	for _, tc := range []struct{ provider, model, want string }{
		{"", "no-such-alias", "unknown_model"},
		{"", "fake-model-fast", "unknown_model"}, // bare raw id, no provider
		{"nope", "m", "unknown_provider"},
		{"fake", "", "invalid_request"},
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
