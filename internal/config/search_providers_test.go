package config

import (
	"reflect"
	"testing"
)

// TestSearchOrderKeepsOnlyProvidersThisBuildHas: the order is decoded from a blob an older build
// may have written, and a name with no provider behind it can neither answer nor be drawn, so it is
// dropped rather than kept as a hole in the list.
func TestSearchOrderKeepsOnlyProvidersThisBuildHas(t *testing.T) {
	cases := []struct {
		name  string
		order []string
		want  []string
	}{
		{"kept in the order it was stored", []string{"startpage", "duckduckgo", "brave-web"}, []string{"startpage", "duckduckgo", "brave-web"}},
		{"unknown names go", []string{"brave", "yahoo", "brave-web"}, []string{"brave", "brave-web"}},
		{"repeats go", []string{"startpage", "startpage", "brave"}, []string{"startpage", "brave"}},
		{"nothing usable is the shipped order", []string{"yahoo"}, []string{"brave", "duckduckgo"}},
		{"empty is the shipped order", nil, []string{"brave", "duckduckgo"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := normaliseSearchProviders(tc.order); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("normaliseSearchProviders(%v) = %v, want %v", tc.order, got, tc.want)
			}
		})
	}
}

// TestTheDefaultLeavesTheScrapedProvidersOff: a provider that only costs a request still ships off
// when nobody asked for it, and both scraped ones are that kind — they are opted into in the panel.
func TestTheDefaultLeavesTheScrapedProvidersOff(t *testing.T) {
	order := Default().Search.ProviderOrder
	for _, name := range order {
		if name == "startpage" || name == "brave-web" {
			t.Errorf("the default order enables %q; scraping ships off", name)
		}
	}
	if len(order) != 2 {
		t.Errorf("default order = %v, want the two shipped providers", order)
	}
}
