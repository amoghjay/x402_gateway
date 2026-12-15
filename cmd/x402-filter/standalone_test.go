package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/amoghjay/x402_gateway/internal/extproc"
	"github.com/amoghjay/x402_gateway/internal/pricing"
)

func example(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile("../../internal/pricing/testdata/prices.json")
	if err != nil {
		t.Fatal(err)
	}
	return strings.Replace(string(b), "httproute/demo/httpbin", name, 1)
}

func TestValidate(t *testing.T) {
	dir := t.TempDir()
	good := filepath.Join(dir, "good")
	if err := os.Mkdir(good, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(good, "prices.json"), []byte(example(t, "weather")), 0o600); err != nil {
		t.Fatal(err)
	}
	blocked := filepath.Join(dir, "blocked.json")
	if err := os.WriteFile(blocked, []byte(strings.Replace(example(t, "weather"), "eip155:84532", "eip155:1", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	broken := filepath.Join(dir, "broken.json")
	if err := os.WriteFile(broken, []byte(`{"schemaVersion":`), 0o600); err != nil {
		t.Fatal(err)
	}

	// A host key no request can match: an upper-case letter and a port.
	blockedHost := filepath.Join(dir, "host.json")
	if err := os.WriteFile(blockedHost, []byte(example(t, "Weather.example.com:8080")), 0o600); err != nil {
		t.Fatal(err)
	}

	// A route decided by policy rules: the table names the document, and the document (the
	// controller's golden output for the demo policy) is beside it.
	const docID = "5f0c8a52-6c1e-4b7d-9a3e-2d1f4b6c8e90"
	rulesTable := `{"schemaVersion":1,"routes":{},"platform":{"rules":{"project":"` + docID + `","noPolicy":"deny"}}}`
	doc, err := os.ReadFile("../../internal/controller/testdata/demo-rules.policy.json")
	if err != nil {
		t.Fatal(err)
	}
	rules, noDoc := filepath.Join(dir, "rules"), filepath.Join(dir, "nodoc")
	for d, files := range map[string]map[string]string{
		rules: {"prices.json": rulesTable, "policy-" + docID + ".json": string(doc)},
		noDoc: {"prices.json": rulesTable},
	} {
		if err := os.Mkdir(d, 0o750); err != nil {
			t.Fatal(err)
		}
		for name, content := range files {
			if err := os.WriteFile(filepath.Join(d, name), []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}

	for _, c := range []struct {
		args []string
		code int
		out  string
	}{
		{[]string{rules}, 0, "rules     rules: policy document " + docID + ", version 3, 5 rules"},
		{[]string{rules}, 0, "ok: 0 priced, 1 rules"},
		{[]string{noDoc}, 1, "NO POLICY rules: no loadable policy-" + docID + ".json beside the table"},
		{[]string{good}, 0, "priced    weather: 0.001 USDC on base-sepolia (eip155:84532)"},
		{[]string{filepath.Join(good, "prices.json")}, 0, "ok: 1 priced, 0 rules"},
		{[]string{blocked}, 1, "BLOCKED   weather"},
		{[]string{broken}, 1, "unreadable"},
		{[]string{filepath.Join(dir, "missing")}, 1, "unreadable"},
		{[]string{"-route-keys", "httproute", good}, 1, "BLOCKED   weather"},
		{[]string{"-route-from", "host", good}, 0, "priced    weather"},
		{[]string{"-route-from", "host", blockedHost}, 1, "BLOCKED   Weather.example.com:8080"},
		{[]string{"-route-from", "metadata", good}, 0, "priced    weather"},
		{[]string{"-route-from", "auto", good}, 2, ""},
		{[]string{}, 2, ""},
		{[]string{"-networks", "nowhere", good}, 2, ""},
	} {
		var out, errOut bytes.Buffer
		if code := validate(c.args, &out, &errOut); code != c.code || !strings.Contains(out.String(), c.out) {
			t.Errorf("validate %v = %d, want %d with %q\n%s%s", c.args, code, c.code, c.out, out.String(), errOut.String())
		}
	}
}

func TestResolveDefaultsFollowTheMode(t *testing.T) {
	for _, c := range []struct {
		name   string
		c      config
		keys   pricing.KeyStyle
		from   extproc.RouteSource
		refuse bool
		err    bool
	}{
		{"configmap", config{namespace: "x402-system"}, pricing.KeysHTTPRoute, extproc.RouteFromXDS, false, false},
		{"configmap needs a namespace", config{}, 0, 0, false, true},
		{"standalone needs no namespace", config{pricesDir: "/etc/x402"}, pricing.KeysName, extproc.RouteFromXDS, true, false},
		{"standalone, served free on purpose", config{pricesDir: "/etc/x402", unpriced: "serve"}, pricing.KeysName, extproc.RouteFromXDS, false, false},
		{"a mounted ConfigMap", config{pricesDir: "/etc/x402", routeKeys: "httproute"}, pricing.KeysHTTPRoute, extproc.RouteFromXDS, true, false},
		{"bad -unpriced", config{pricesDir: "/etc/x402", unpriced: "free"}, 0, 0, false, true},
		{"bad -route-keys", config{pricesDir: "/etc/x402", routeKeys: "names"}, 0, 0, false, true},

		{"-route-from=xds, spelled out", config{pricesDir: "/etc/x402", routeFrom: "xds"}, pricing.KeysName, extproc.RouteFromXDS, true, false},
		{"host", config{pricesDir: "/etc/x402", routeFrom: "host"}, pricing.KeysHost, extproc.RouteFromHost, true, false},
		{"host, -route-keys=name is redundant", config{pricesDir: "/etc/x402", routeFrom: "host", routeKeys: "name"}, pricing.KeysHost, extproc.RouteFromHost, true, false},
		{"host never serves unpriced", config{pricesDir: "/etc/x402", routeFrom: "host", unpriced: "serve"}, 0, 0, false, true},
		{"host needs -prices-dir", config{namespace: "x402-system", routeFrom: "host"}, 0, 0, false, true},
		{"metadata", config{pricesDir: "/etc/x402", routeFrom: "metadata"}, pricing.KeysName, extproc.RouteFromMetadata, true, false},
		{"metadata may serve unpriced", config{pricesDir: "/etc/x402", routeFrom: "metadata", unpriced: "serve"}, pricing.KeysName, extproc.RouteFromMetadata, false, false},
		{"metadata with HTTPRoute keys", config{pricesDir: "/etc/x402", routeFrom: "metadata", routeKeys: "httproute"}, 0, 0, false, true},
		{"metadata needs -prices-dir", config{namespace: "x402-system", routeFrom: "metadata"}, 0, 0, false, true},
		{"bad -route-from", config{pricesDir: "/etc/x402", routeFrom: "auto"}, 0, 0, false, true},
	} {
		keys, from, refuse, err := c.c.resolve()
		if (err != nil) != c.err || (err == nil && (keys != c.keys || from != c.from || refuse != c.refuse)) {
			t.Errorf("%s: %v, %v, %v, %v; want %v, %v, %v, error %v", c.name, keys, from, refuse, err, c.keys, c.from, c.refuse, c.err)
		}
	}
}
