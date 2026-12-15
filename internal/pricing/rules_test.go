package pricing

import (
	"io"
	"log/slog"
	"os"
	"strings"
	"testing"

	"github.com/amoghjay/x402_gateway/internal/chain"
)

const document = "00000000-0000-4000-8000-0000000000aa" // ../policy/testdata/three_options.json

func doc(t *testing.T, version string) string {
	t.Helper()
	b, err := os.ReadFile("../policy/testdata/three_options.json")
	if err != nil {
		t.Fatal(err)
	}
	return strings.Replace(string(b), `"version": 2`, `"version": `+version, 1)
}

func TestParseRules(t *testing.T) {
	table := `{"schemaVersion":1,"routes":{},"rules":{
		"httproute/shop/metered":{"document":"` + document + `","noPolicy":"deny"},
		"httproute/shop/free":{"document":"` + document + `","noPolicy":"allow"}}}`
	p, err := Parse([]byte(table))
	if err != nil {
		t.Fatal(err)
	}
	if r, ok := p.Rules("httproute/shop/metered"); !ok || r.Document != document || r.NoPolicy != "deny" {
		t.Errorf("metered: %+v, %v", r, ok)
	}
	if p.RulesLen() != 2 || p.Len() != 0 {
		t.Errorf("rules %d, priced %d", p.RulesLen(), p.Len())
	}
	if _, ok := (*Prices)(nil).Rules("x"); ok {
		t.Error("nil table has a rules route")
	}

	// A broken entry is blocked, never dropped (which would serve the route free).
	for name, entry := range map[string]string{
		"upper-case document": `{"document":"` + strings.ToUpper(document) + `","noPolicy":"deny"}`,
		"bad noPolicy":        `{"document":"` + document + `","noPolicy":"Deny"}`,
		"unknown field":       `{"document":"` + document + `","noPolicy":"deny","extra":1}`,
		"not an object":       `"x"`,
	} {
		p, err := Parse([]byte(`{"schemaVersion":1,"routes":{},"rules":{"httproute/shop/a":` + entry + `}}`))
		if p == nil || err == nil {
			t.Errorf("%s: table %v, err %v; want loaded with the route blocked", name, p, err)
			continue
		}
		if _, ok := p.Blocked("httproute/shop/a"); !ok {
			t.Errorf("%s: not blocked", name)
		}
		if _, ok := p.Rules("httproute/shop/a"); ok {
			t.Errorf("%s: still a rules route", name)
		}
	}

	// A route both priced and under rules is blocked, as neither is clearly meant.
	both := strings.Replace(string(example(t)), `"routes"`, `"rules":{"httproute/demo/httpbin":{"document":"`+document+`","noPolicy":"deny"}},"routes"`, 1)
	p, err = Parse([]byte(both), chain.BaseSepolia)
	if err == nil {
		t.Fatal("a route with a price and a document loaded cleanly")
	}
	if _, ok := p.Blocked("httproute/demo/httpbin"); !ok {
		t.Error("a route with a price and a document is not blocked")
	}
	if _, ok := p.Lookup("httproute/demo/httpbin"); ok {
		t.Error("a route with a price and a document is priced")
	}

	// Blocked by the controller wins over a rules entry.
	p, _ = Parse([]byte(`{"schemaVersion":1,"routes":{},"blocked":{"httproute/shop/a":"conflict"},"rules":{"httproute/shop/a":{"document":"` + document + `","noPolicy":"deny"}}}`))
	if _, ok := p.Rules("httproute/shop/a"); ok {
		t.Error("a blocked route is a rules route")
	}
}

func TestLoadPolicies(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	table, err := Parse([]byte(`{"schemaVersion":1,"routes":{},"rules":{"httproute/shop/a":{"document":"` + document + `","noPolicy":"deny"}}}`))
	if err != nil {
		t.Fatal(err)
	}
	load := func(data map[string]string, prev *Prices) *Prices {
		p := *table
		p.LoadPolicies(data, prev, log)
		return &p
	}

	none := load(map[string]string{}, nil)
	if none.Policy(document) != nil {
		t.Fatal("a policy without a document")
	}
	v3 := load(map[string]string{PolicyKey(document): doc(t, "3")}, none)
	if pol := v3.Policy(strings.ToUpper(document)); pol == nil || pol.Version != 3 {
		t.Fatalf("v3 not loaded: %+v", pol)
	}

	for name, d := range map[string]string{
		"invalid":          strings.Replace(doc(t, "4"), `"type": "deny"`, `"type": "redirect"`, 1),
		"unknown schema":   strings.Replace(doc(t, "4"), "radius.policy/0.1", "radius.policy/0.9", 1),
		"older":            doc(t, "2"),
		"another document": strings.Replace(doc(t, "4"), document, "00000000-0000-4000-8000-0000000000bb", 1),
	} {
		if pol := load(map[string]string{PolicyKey(document): d}, v3).Policy(document); pol == nil || pol.Version != 3 {
			t.Errorf("%s: the policy in force was replaced or dropped: %+v", name, pol)
		}
	}
	if pol := load(map[string]string{}, v3).Policy(document); pol == nil || pol.Version != 3 {
		t.Error("a document missing from the ConfigMap dropped the policy in force")
	}
	if pol := load(map[string]string{PolicyKey(document): doc(t, "4")}, v3).Policy(document); pol == nil || pol.Version != 4 {
		t.Error("v4 not loaded")
	}

	// A document no route names any more is not carried over.
	empty, _ := Parse([]byte(`{"schemaVersion":1,"routes":{}}`))
	p := *empty
	p.LoadPolicies(map[string]string{PolicyKey(document): doc(t, "3")}, v3, log)
	if p.Policy(document) != nil {
		t.Error("a policy for a document no route names")
	}
}
