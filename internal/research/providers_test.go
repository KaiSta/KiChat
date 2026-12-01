package research

import (
	"testing"

	"kichat/internal/config"
)

// TestChainHasEveryProviderTheSettingsCanName pins the one seam the provider list cannot check for
// itself: a name the settings offer but the chain does not construct is skipped silently — the
// search falls through to the next provider and the panel keeps offering a provider that can never
// answer.
func TestChainHasEveryProviderTheSettingsCanName(t *testing.T) {
	chain := NewChain(nil, Options{ProviderOrder: config.SearchProviders}, "")
	available := chain.ProviderAvailability()
	for _, name := range config.SearchProviders {
		if _, ok := available[name]; !ok {
			t.Errorf("%q is offered in the settings but the chain has no provider for it", name)
		}
	}
	for name := range available {
		found := false
		for _, known := range config.SearchProviders {
			found = found || known == name
		}
		if !found {
			t.Errorf("the chain has %q but the settings cannot name it", name)
		}
	}
}
