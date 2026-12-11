// Package adapters implements ProviderAdapter drivers for the supported local
// provider CLIs (claude, agy, codex).
package adapters

import "github.com/kshitijskumar/dom/internal/provider"

// DefaultRegistry returns a Registry populated with all v1 provider adapters.
func DefaultRegistry() provider.Registry {
	reg := provider.Registry{}
	for _, a := range []provider.Adapter{NewClaude(), NewAgy(), NewCodex()} {
		reg[a.Name()] = a
	}
	return reg
}
