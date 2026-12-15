package main

import (
	"maps"
	"testing"

	"github.com/amoghjay/x402_gateway/internal/chain"
)

func TestFacilitatorURLs(t *testing.T) {
	one := []chain.Profile{chain.BaseSepolia}
	two := []chain.Profile{{Name: "othernet", ChainID: 99999, Display: "Other net"}, chain.BaseSepolia}
	for name, c := range map[string]struct {
		v    string
		nets []chain.Profile
		want map[string]string // nil = an error
	}{
		"unset":                      {"", two, map[string]string{}},
		"bare URL, one network":      {"http://f:8080", one, map[string]string{"base-sepolia": "http://f:8080"}},
		"bare URL with a query":      {"https://f/x?k=v", one, map[string]string{"base-sepolia": "https://f/x?k=v"}},
		"bare URL, two networks":     {"http://f:8080", two, nil},
		"one pair, two networks":     {"othernet=http://f:8080", two, map[string]string{"othernet": "http://f:8080"}},
		"two pairs":                  {"othernet=http://a, base-sepolia=https://b", two, map[string]string{"othernet": "http://a", "base-sepolia": "https://b"}},
		"pair with a query":          {"othernet=https://f/x?k=v", two, map[string]string{"othernet": "https://f/x?k=v"}},
		"network not configured":     {"mainnet=http://f", two, nil},
		"typo in the network":        {"othernt=http://f", two, nil},
		"same network twice":         {"othernet=http://a,othernet=http://b", two, nil},
		"not a URL":                  {"othernet=f:8080", two, nil},
		"bare URL mixed into a list": {"http://a,othernet=http://b", one, nil},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := facilitatorURLs(c.v, c.nets)
			if c.want == nil {
				if err == nil {
					t.Fatalf("got %v, want an error", got)
				}
				return
			}
			if err != nil || !maps.Equal(got, c.want) {
				t.Fatalf("got %v, %v; want %v", got, err, c.want)
			}
		})
	}
}
