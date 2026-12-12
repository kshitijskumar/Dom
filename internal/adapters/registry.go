// Package adapters implements ProviderAdapter drivers for the supported local
// provider CLIs (claude, agy, codex).
package adapters

import (
	"fmt"

	"github.com/kshitijskumar/dom/internal/policy"
	"github.com/kshitijskumar/dom/internal/provider"
)

const effortXHigh = policy.Effort("xhigh")

// DefaultRegistry returns a Registry populated with all v1 provider adapters.
func DefaultRegistry() provider.Registry {
	reg := provider.Registry{}
	for _, a := range []provider.Adapter{NewClaude(), NewAgy(), NewCodex()} {
		reg[a.Name()] = a
	}
	return reg
}

func checkSameID(kind, prevID, gotID string) error {
	if gotID == "" || gotID == prevID {
		return nil
	}
	return fmt.Errorf("expected %s %q, got %q", kind, prevID, gotID)
}
