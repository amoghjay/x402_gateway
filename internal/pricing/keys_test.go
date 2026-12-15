package pricing

import (
	"strings"
	"testing"

	"github.com/amoghjay/x402_gateway/internal/chain"
)

// A standalone table is keyed by Envoy route names; the cluster's by HTTPRoute.
func TestKeyStyles(t *testing.T) {
	named := strings.Replace(string(example(t)), "httproute/demo/httpbin", "weather", 1)

	p, err := ParseKeys([]byte(named), KeysName, chain.BaseSepolia)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := p.Lookup("weather"); !ok {
		t.Error("a route-name key was not loaded")
	}
	if p, err := ParseKeys([]byte(named), KeysHTTPRoute, chain.BaseSepolia); err == nil || p.Len() != 0 {
		t.Errorf("an HTTPRoute-keyed table took a plain name: %v", err)
	}
	bad := strings.Replace(string(example(t)), "httproute/demo/httpbin", "has space", 1)
	if p, err := ParseKeys([]byte(bad), KeysName, chain.BaseSepolia); err == nil || p.Len() != 0 {
		t.Errorf("a name with a space was loaded: %v", err)
	}

	for _, c := range []struct {
		style KeyStyle
		xds   string
		key   string
		ok    bool
	}{
		{KeysName, "weather", "weather", true},
		{KeysName, "api/v1:paid", "api/v1:paid", true},
		{KeysName, "", "", false},
		{KeysName, strings.Repeat("a", 129), "", false},
		{KeysHTTPRoute, "httproute/demo/httpbin/rule/0/match/0", "httproute/demo/httpbin", true},
		{KeysHTTPRoute, "weather", "", false},
		{KeysHost, "api.example.com", "api.example.com", true},
		{KeysHost, "API.Example.COM:8443", "api.example.com", true},
		{KeysHost, "api.example.com.", "api.example.com", true},
		{KeysHost, "203.0.113.5:80", "203.0.113.5", true},
		{KeysHost, "[2001:DB8::1]:8443", "2001:db8::1", true},
		{KeysHost, "[::1]", "::1", true},
		{KeysHost, "[::1]x", "", false},
		{KeysHost, "[::1", "", false},
		{KeysHost, "[fe80::1%eth0]", "", false},
		{KeysHost, "[203.0.113.5]", "", false},
		{KeysHost, "user@api.example.com", "", false},
		{KeysHost, "api.example.com/x", "", false},
		{KeysHost, ":8080", "", false},
		{KeysHost, "", "", false},
		{KeysHost, strings.Repeat("a", 129), "", false},
	} {
		k, ok := c.style.Key(c.xds)
		if ok != c.ok || (ok && k != c.key) {
			t.Errorf("%s.Key(%q) = %q, %v; want %q, %v", c.style, c.xds, k, ok, c.key, c.ok)
		}
	}
	// A host-keyed table takes only keys a request's host can turn into.
	for key, ok := range map[string]bool{
		"api.example.com": true, "2001:db8::1": true, "203.0.113.5": true,
		"API.example.com": false, "api.example.com:8443": false, "api.example.com.": false,
		"[2001:db8::1]": false, "2001:DB8::1": false, "2001:db8:0::1": false, "a/b": false,
	} {
		hosted := strings.Replace(string(example(t)), "httproute/demo/httpbin", key, 1)
		p, err := ParseKeys([]byte(hosted), KeysHost, chain.BaseSepolia)
		if _, loaded := p.Lookup(key); loaded != ok {
			t.Errorf("host key %q: loaded %v, want %v (%v)", key, loaded, ok, err)
		}
	}
	if KeysHost.String() != "host" {
		t.Errorf("KeysHost prints as %q", KeysHost)
	}
	for _, s := range []string{"httproute", "name"} {
		if k, err := ParseKeyStyle(s); err != nil || k.String() != s {
			t.Errorf("ParseKeyStyle(%q) = %v, %v", s, k, err)
		}
	}
	if _, err := ParseKeyStyle("names"); err == nil {
		t.Error("ParseKeyStyle took an unknown style")
	}
}
