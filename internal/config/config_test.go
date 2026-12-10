package config_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kshitijskumar/dom/internal/config"
	"github.com/kshitijskumar/dom/internal/policy"
)

func write(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestMissingFileGivesDefaults(t *testing.T) {
	p := filepath.Join(t.TempDir(), "absent.toml")
	c, err := config.Load(p)
	if err != nil {
		t.Fatal(err)
	}
	d := config.Default()
	if c.DefaultEffort != policy.EffortMedium || c.DefaultWaitSeconds != 25 || c.DefaultTimeoutSeconds != 900 ||
		c.MaxDepth != 3 || c.MaxInlineOutputBytes != 32768 || c.RetentionDays != 30 || c.AllowFullAccess {
		t.Fatalf("unexpected defaults: %+v", c)
	}
	if d.DefaultTimeoutSeconds != c.DefaultTimeoutSeconds {
		t.Fatal("Load of a missing file differs from Default")
	}
	if _, err := os.Stat(p); err == nil {
		t.Fatal("Load created the config file")
	}
}

func TestFileOverridesKeys(t *testing.T) {
	p := write(t, `
default_effort = "high"
default_wait_seconds = 5
default_timeout_seconds = 60
max_depth = 5
max_inline_output_bytes = 100
retention_days = 7
allow_full_access = true

[aliases.review]
provider = "fake"
model = "m1"
effort = "low"

[providers.fake]
binary = "/opt/fake"
`)
	c, err := config.Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if c.DefaultEffort != policy.EffortHigh || c.DefaultWaitSeconds != 5 || c.DefaultTimeoutSeconds != 60 ||
		c.MaxDepth != 5 || c.MaxInlineOutputBytes != 100 || c.RetentionDays != 7 || !c.AllowFullAccess {
		t.Fatalf("overrides not applied: %+v", c)
	}
	if a := c.Aliases["review"]; a.Provider != "fake" || a.Model != "m1" || a.Effort != policy.EffortLow {
		t.Fatalf("alias: %+v", a)
	}
	if c.Providers["fake"].Binary != "/opt/fake" {
		t.Fatalf("binary override: %+v", c.Providers)
	}
	if err := c.Validate([]string{"fake"}); err != nil {
		t.Fatal(err)
	}
}

func TestUnknownKeysIgnored(t *testing.T) {
	c, err := config.Load(write(t, "something_new = 1\nmax_depth = 4\n"))
	if err != nil {
		t.Fatal(err)
	}
	if c.MaxDepth != 4 {
		t.Fatalf("max_depth = %d", c.MaxDepth)
	}
}

func TestInvalidConfigNamesKey(t *testing.T) {
	cases := []struct {
		name, body, key string
		loadFails       bool
	}{
		{"wrong type", "max_depth = \"deep\"\n", "max_depth", true},
		{"malformed toml", "max_depth = \n", "", true},
		{"bad effort", "default_effort = \"extreme\"\n", "default_effort", false},
		{"zero wait", "default_wait_seconds = 0\n", "default_wait_seconds", false},
		{"zero timeout", "default_timeout_seconds = 0\n", "default_timeout_seconds", false},
		{"zero depth", "max_depth = 0\n", "max_depth", false},
		{"zero inline", "max_inline_output_bytes = 0\n", "max_inline_output_bytes", false},
		{"zero retention", "retention_days = -1\n", "retention_days", false},
		{"alias no provider", "[aliases.a]\nmodel = \"m\"\n", "aliases.a.provider", false},
		{"alias no model", "[aliases.a]\nprovider = \"fake\"\n", "aliases.a.model", false},
		{"alias bad effort", "[aliases.a]\nprovider = \"fake\"\nmodel = \"m\"\neffort = \"x\"\n", "aliases.a.effort", false},
		{"alias unknown provider", "[aliases.a]\nprovider = \"nope\"\nmodel = \"m\"\n", "aliases.a.provider", false},
		{"unknown provider section", "[providers.nope]\nbinary = \"x\"\n", "providers.nope", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, err := config.Load(write(t, tc.body))
			if tc.loadFails {
				if err == nil {
					t.Fatal("expected a load error")
				}
				if tc.key != "" && !strings.Contains(err.Error(), tc.key) {
					t.Fatalf("error %q does not name %q", err, tc.key)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			err = c.Validate([]string{"fake"})
			if err == nil || !strings.Contains(err.Error(), tc.key) {
				t.Fatalf("Validate error %v does not name %q", err, tc.key)
			}
		})
	}
}

func TestSecondsDoesNotOverflow(t *testing.T) {
	if d := config.Seconds(1 << 62); d <= 0 {
		t.Fatalf("overflowed to %v", d)
	}
	if config.Seconds(25).Seconds() != 25 {
		t.Fatal("small values must be exact")
	}
}

func TestRetentionTTLDoesNotOverflow(t *testing.T) {
	c := config.Default()
	c.RetentionDays = 1000000
	if c.RetentionTTL() < 365*24*time.Hour {
		t.Fatalf("huge retention_days produced %v", c.RetentionTTL())
	}
	c.RetentionDays = 30
	if c.RetentionTTL() != 30*24*time.Hour {
		t.Fatalf("got %v", c.RetentionTTL())
	}
}
