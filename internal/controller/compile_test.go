package controller

import (
	"bytes"
	"flag"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/yaml"

	"github.com/amoghjay/x402_gateway/api/v1alpha1"
	"github.com/amoghjay/x402_gateway/internal/chain"
	compiled "github.com/amoghjay/x402_gateway/internal/policy"
	"github.com/amoghjay/x402_gateway/internal/pricing"
)

var update = flag.Bool("update", false, "rewrite the golden files in testdata")

const (
	testUID  = "5f0c8a52-6c1e-4b7d-9a3e-2d1f4b6c8e90"
	otherUID = "0b9d7e31-45aa-4c02-8f17-6e2a9c3d5b48"
	testPay  = "0x2a521BC1C1fda5C366aEf14A8326152de5EBfBe4"
)

var testNetworks = []chain.Profile{chain.BaseSepolia}

// demoRules is the deployed sample (deploy/k8s/demo-rules/rules.yaml) as the API server
// would hand it over: with a UID and a generation.
func demoRules(t *testing.T) *v1alpha1.PaymentPolicy {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "deploy", "k8s", "demo-rules", "rules.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	docs := bytes.Split(raw, []byte("\n---\n"))
	var pp v1alpha1.PaymentPolicy
	if err := yaml.UnmarshalStrict(docs[len(docs)-1], &pp); err != nil {
		t.Fatal(err)
	}
	pp.UID, pp.Generation = testUID, 3
	return &pp
}

// rulesPolicy is a small rules policy for a route, for the tests that need one of their own.
func rulesPolicy(ns, name string, rules ...v1alpha1.Rule) *v1alpha1.PaymentPolicy {
	if len(rules) == 0 {
		rules = []v1alpha1.Rule{
			{Name: "free", Match: v1alpha1.RuleMatch{Path: "/free"}, Action: "Allow"},
			{Name: "paid", Match: v1alpha1.RuleMatch{Path: "/*"}, Action: "Charge", Price: "1000"},
		}
	}
	return &v1alpha1.PaymentPolicy{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name, Generation: 1},
		Spec: v1alpha1.PaymentPolicySpec{
			TargetRef: v1alpha1.TargetRef{Name: name},
			Network:   "base-sepolia",
			PayTo:     testPay,
			Rules:     rules,
		},
	}
}

// The demo policy compiles to exactly the golden document: every field of it is pinned,
// the rule uids included (a rule's counters are kept under its uid, so the derivation must
// not drift). Run with -update after an intended change.
func TestCompileDemoGolden(t *testing.T) {
	doc, err := Compile(demoRules(t), testNetworks)
	if err != nil {
		t.Fatal(err)
	}
	const golden = "testdata/demo-rules.policy.json"
	if *update {
		if err := os.WriteFile(golden, doc.Body, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(doc.Body, want) {
		t.Errorf("the compiled document differs from %s:\n%s", golden, doc.Body)
	}

	// The same, read back the way the filter reads it.
	pol, err := compiled.Parse(doc.Body)
	if err != nil {
		t.Fatalf("policy.Parse refuses the compiled document: %v", err)
	}
	if doc.ID != testUID || pol.ProjectID != testUID || pol.Version != 3 || pol.Schema != compiled.SchemaV1 {
		t.Errorf("id %q, document id %q, version %d, schema %q", doc.ID, pol.ProjectID, pol.Version, pol.Schema)
	}
	if d := pol.Defaults; d.Unmatched != compiled.Allow || d.Failure.CounterError != compiled.CounterOver || d.ClientIP.Header != "" || !d.Headers.RateLimit || !d.Headers.RetryAfter {
		t.Errorf("defaults %+v", d)
	}
	var ids []string
	uids := map[string]bool{}
	for _, r := range pol.Rules {
		ids = append(ids, r.ID)
		uids[r.UID] = true
	}
	if got := strings.Join(ids, ","); got != "free,blocked,limited,metered,paid" || len(uids) != 5 {
		t.Errorf("rules %s, %d distinct uids", got, len(uids))
	}
	if r := pol.Rules[0]; r.Action.Type != compiled.ActionAllow || len(r.Match.Endpoint.Methods) != 1 || r.Match.Endpoint.Methods[0] != "GET" || r.Match.Endpoint.Path != "/anything/rules/free" {
		t.Errorf("free: %+v", r)
	}
	if a := pol.Rules[1].Action; a.Type != compiled.ActionDeny || a.Status != 403 || a.Code != "not_for_sale" {
		t.Errorf("blocked: %+v", a)
	}
	if l := pol.Rules[2].RateLimit; l == nil || *l != (compiled.Limit{Key: compiled.KeyGlobal, Quota: 5, WindowS: 60}) || pol.Rules[2].FreeQuota != nil {
		t.Errorf("limited: %+v", l)
	}
	if l := pol.Rules[3].FreeQuota; l == nil || *l != (compiled.Limit{Key: compiled.KeyIP, Quota: 3, WindowS: 60}) || pol.Rules[3].RateLimit != nil {
		t.Errorf("metered: %+v", l)
	}
	for _, i := range []int{3, 4} {
		a := pol.Rules[i].Action
		if a.Type != compiled.ActionCharge || a.Price != "0.001" || len(a.Accepts) != 1 {
			t.Fatalf("%s: %+v", pol.Rules[i].ID, a)
		}
		o, usdc := a.Accepts[0], chain.BaseSepolia
		if o.Scheme != "exact" || o.Network != "eip155:84532" || o.Asset != usdc.Token.Address || o.Decimals != 6 || o.Amount != "1000" ||
			o.PayTo != testPay || o.Facilitator == nil || *o.Facilitator != usdc.Facilitator ||
			len(o.Extra) != 3 || o.Extra["assetTransferMethod"] != "eip3009" || o.Extra["name"] != "USDC" || o.Extra["version"] != "2" {
			t.Errorf("%s: option %+v", pol.Rules[i].ID, o)
		}
	}
	if d := pol.Rules[4].Action.Description; d != "One paid item through the Envoy gate" {
		t.Errorf("paid: description %q", d)
	}
	if len(doc.Origins) != 0 {
		t.Errorf("origins %v", doc.Origins)
	}
}

// The compiled demo policy, evaluated by the filter's evaluator, gives the behaviours the
// demo's README lists.
func TestCompileDemoBehaviours(t *testing.T) {
	doc, err := Compile(demoRules(t), testNetworks)
	if err != nil {
		t.Fatal(err)
	}
	pol := doc.Policy
	ip := netip.MustParseAddr("203.0.113.7")
	// decide evaluates a request whose counters, after counting it, all read n.
	decide := func(method, path string, n uint64) compiled.Decision {
		done, count := compiled.Select(pol, compiled.Request{Method: method, Path: path, ClientIP: ip, Now: 1_760_000_010})
		if done != nil {
			return *done
		}
		readings := make([]compiled.Reading, len(count.Counters))
		for i := range readings {
			readings[i].Count = n
		}
		return compiled.Decide(pol, count, readings)
	}
	for _, c := range []struct {
		what, method, path string
		n                  uint64
		want               string // type, then status/code or amount
	}{
		{"free", "GET", "/anything/rules/free", 0, "allow free"},
		{"free is GET only; POST is unmatched, which is allowed", "POST", "/anything/rules/free", 0, "allow "},
		{"blocked", "GET", "/anything/rules/blocked", 0, "deny blocked 403 not_for_sale"},
		{"blocked, any method", "DELETE", "/anything/rules/blocked", 0, "deny blocked 403 not_for_sale"},
		{"limited, 5th this minute", "GET", "/anything/rules/limited", 5, "allow limited"},
		{"limited, 6th this minute", "GET", "/anything/rules/limited", 6, "deny limited 429 rate_limited"},
		{"metered, 3rd this minute", "GET", "/anything/rules/metered", 3, "allow metered"},
		{"metered, 4th this minute", "GET", "/anything/rules/metered", 4, "payment_required metered 1000"},
		{"paid", "GET", "/anything/rules/paid/42", 0, "payment_required paid 1000"},
		{"paid, with a query", "GET", "/anything/rules/paid/42?x=1", 0, "payment_required paid 1000"},
		{"paid needs an id", "GET", "/anything/rules/paid", 0, "allow "},
		{"unmatched", "GET", "/anything/rules/other", 0, "allow "},
	} {
		d := decide(c.method, c.path, c.n)
		got := d.Type + " " + d.Rule
		switch d.Type {
		case compiled.TypeDeny:
			got += fmt.Sprintf(" %d %s", d.Status, d.Code)
		case compiled.TypePaymentRequired:
			got += " " + d.Accepts[0].Amount
		}
		if got != c.want {
			t.Errorf("%s: %s %s → %q, want %q", c.what, c.method, c.path, got, c.want)
		}
	}

	// The counters: limited shares one, metered has one per address; both a minute long.
	_, count := compiled.Select(pol, compiled.Request{Method: "GET", Path: "/anything/rules/limited", ClientIP: ip, Now: 1_760_000_010})
	if k := count.Counters[0].Key; !strings.HasPrefix(k, pol.Rules[2].UID+":rate:") || !strings.HasSuffix(k, ":global") {
		t.Errorf("limited counter %q", k)
	}
	_, count = compiled.Select(pol, compiled.Request{Method: "GET", Path: "/anything/rules/metered", ClientIP: ip, Now: 1_760_000_010})
	if k := count.Counters[0].Key; !strings.HasPrefix(k, pol.Rules[3].UID+":free:") || !strings.HasSuffix(k, ":ip:203.0.113.7") {
		t.Errorf("metered counter %q", k)
	}
	// A counter that cannot be read is over its limit: limited refuses, metered charges.
	if d := compiled.Decide(pol, count, []compiled.Reading{{Failed: true}}); d.Type != compiled.TypePaymentRequired {
		t.Errorf("metered with a failed counter: %+v", d)
	}
}

// Compiling is a pure function of the policy: the same bytes every time, so an unchanged
// policy never rewrites the ConfigMap.
func TestCompileIsDeterministic(t *testing.T) {
	a, err := Compile(demoRules(t), testNetworks)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := Compile(demoRules(t), testNetworks)
	if !bytes.Equal(a.Body, b.Body) {
		t.Error("two compiles of one policy differ")
	}
}

// Two policies with the same rule names share nothing: their documents have different ids
// and ConfigMap keys, and their rules different uids, so different counters. One policy's
// rule keeps its uid when the rules are reordered or its body changes, and loses it when
// renamed.
func TestCompileIdentifiers(t *testing.T) {
	one, two := rulesPolicy("shop", "a"), rulesPolicy("shop", "b")
	one.UID, two.UID = testUID, otherUID
	a, err := Compile(one, testNetworks)
	if err != nil {
		t.Fatal(err)
	}
	b, err := Compile(two, testNetworks)
	if err != nil {
		t.Fatal(err)
	}
	if a.ID == b.ID || pricing.PolicyKey(a.ID) == pricing.PolicyKey(b.ID) {
		t.Errorf("document ids %q and %q", a.ID, b.ID)
	}
	for i := range a.Policy.Rules {
		if a.Policy.Rules[i].UID == b.Policy.Rules[i].UID {
			t.Errorf("rule %q has the same uid in both policies", a.Policy.Rules[i].ID)
		}
	}

	free, paid := a.Policy.Rules[0].UID, a.Policy.Rules[1].UID
	one.Spec.Rules[0], one.Spec.Rules[1] = one.Spec.Rules[1], one.Spec.Rules[0]
	one.Spec.Rules[0].Price = "2000"
	one.Generation = 2
	c, err := Compile(one, testNetworks)
	if err != nil {
		t.Fatal(err)
	}
	if c.Policy.Rules[0].UID != paid || c.Policy.Rules[1].UID != free || c.Policy.Version != 2 || c.ID != a.ID {
		t.Errorf("after a reorder and an edit: uids %s %s, version %d", c.Policy.Rules[0].UID, c.Policy.Rules[1].UID, c.Policy.Version)
	}
	one.Spec.Rules[1].Name = "gratis"
	if c, _ = Compile(one, testNetworks); c.Policy.Rules[1].UID == free {
		t.Error("a renamed rule kept its uid")
	}
}

func TestCompileMatchAndLimits(t *testing.T) {
	pp := rulesPolicy("shop", "a", v1alpha1.Rule{
		Name: "agents",
		Match: v1alpha1.RuleMatch{
			Path: "/feed/*", Methods: []string{"GET", "POST"}, IPIn: []string{"10.0.0.0/8", "2001:db8::/32"},
			SignatureAgents: []string{"https://agent.example", "https://other.example:8443"},
		},
		RateLimit: &v1alpha1.RuleLimit{Key: "Agent", Quota: 100, Window: "1h30m"},
		FreeQuota: &v1alpha1.RuleLimit{Key: "IP", Quota: 2, Window: "90s"},
		Action:    "Deny",
	}, v1alpha1.Rule{
		Name:   "again",
		Match:  v1alpha1.RuleMatch{Path: "/other", SignatureAgents: []string{"https://agent.example"}},
		Action: "Allow",
	})
	pp.UID = testUID
	pp.Spec.ClientIP = &v1alpha1.ClientIP{Header: "X-Forwarded-For"}
	doc, err := Compile(pp, testNetworks)
	if err != nil {
		t.Fatal(err)
	}
	pol := doc.Policy
	if pol.Defaults.Unmatched != compiled.Deny || pol.Defaults.ClientIP.Header != "x-forwarded-for" {
		t.Errorf("defaults %+v", pol.Defaults)
	}
	r := pol.Rules[0]
	if strings.Join(r.Match.Endpoint.Methods, ",") != "GET,POST" || strings.Join(r.Match.IPIn, ",") != "10.0.0.0/8,2001:db8::/32" ||
		strings.Join(r.Match.Agent.SignatureAgent, ",") != "https://agent.example,https://other.example:8443" {
		t.Errorf("match %+v", r.Match)
	}
	if *r.RateLimit != (compiled.Limit{Key: compiled.KeyAgent, Quota: 100, WindowS: 5400}) || *r.FreeQuota != (compiled.Limit{Key: compiled.KeyIP, Quota: 2, WindowS: 90}) {
		t.Errorf("limits %+v %+v", r.RateLimit, r.FreeQuota)
	}
	if r.Action.Status != 403 || r.Action.Code != "denied" {
		t.Errorf("a deny without details: %+v", r.Action)
	}
	// Each origin once, in rule order: these are the directories fetched, and the filter
	// derives the same list from the document.
	if got := strings.Join(doc.Origins, ","); got != "https://agent.example,https://other.example:8443" {
		t.Errorf("origins %s", got)
	}
	if fromDoc, skipped := pricing.SignatureOrigins(pol); strings.Join(fromDoc, ",") != strings.Join(doc.Origins, ",") || len(skipped) != 0 {
		t.Errorf("the filter reads origins %v (skipped %v)", fromDoc, skipped)
	}
}

// What the schema refuses is refused here too (a manifest compiled from a file never met
// the schema), and so is what only the controller can tell.
func TestCompileRefuses(t *testing.T) {
	many := func(n int) []string {
		var out []string
		for i := range n {
			out = append(out, fmt.Sprintf("https://agent%d.example", i))
		}
		return out
	}
	cases := []struct {
		name string
		edit func(*v1alpha1.PaymentPolicy)
		want string
	}{
		{"no uid", func(p *v1alpha1.PaymentPolicy) { p.UID = "" }, "metadata.uid"},
		{"uid not a UUID", func(p *v1alpha1.PaymentPolicy) { p.UID = types.UID("httpbin-rules") }, "metadata.uid"},
		{"no generation", func(p *v1alpha1.PaymentPolicy) { p.Generation = 0 }, "metadata.generation"},
		{"unknown network", func(p *v1alpha1.PaymentPolicy) { p.Spec.Network = "mainnet" }, `network "mainnet"`},
		{"zero payTo", func(p *v1alpha1.PaymentPolicy) { p.Spec.PayTo = "0x0000000000000000000000000000000000000000" }, "zero address"},
		{"short payTo", func(p *v1alpha1.PaymentPolicy) { p.Spec.PayTo = "0xabc" }, "payTo"},
		{"a top-level price", func(p *v1alpha1.PaymentPolicy) { p.Spec.Price = "1000" }, "price is set with rules"},
		{"async", func(p *v1alpha1.PaymentPolicy) { p.Spec.CaptureMode = "Async" }, "captureMode"},
		{"no rules", func(p *v1alpha1.PaymentPolicy) { p.Spec.Rules = nil }, "rules is empty"},
		{"too many rules", func(p *v1alpha1.PaymentPolicy) {
			for i := range 64 {
				p.Spec.Rules = append(p.Spec.Rules, v1alpha1.Rule{Name: fmt.Sprintf("r%d", i), Match: v1alpha1.RuleMatch{Path: "/x"}, Action: "Allow"})
			}
		}, "at most 64"},
		{"unmatched", func(p *v1alpha1.PaymentPolicy) { p.Spec.Unmatched = "Maybe" }, "unmatched"},
		{"header", func(p *v1alpha1.PaymentPolicy) { p.Spec.ClientIP = &v1alpha1.ClientIP{Header: "x forwarded"} }, "clientIP.header"},
		{"duplicate name", func(p *v1alpha1.PaymentPolicy) { p.Spec.Rules[1].Name = "free" }, "appears twice"},
		{"bad name", func(p *v1alpha1.PaymentPolicy) { p.Spec.Rules[0].Name = "Free/1" }, "name"},
		{"unknown action", func(p *v1alpha1.PaymentPolicy) { p.Spec.Rules[0].Action = "Redirect" }, "action"},
		{"charge without a price", func(p *v1alpha1.PaymentPolicy) { p.Spec.Rules[1].Price = "" }, "price"},
		{"a zero price", func(p *v1alpha1.PaymentPolicy) { p.Spec.Rules[1].Price = "0" }, "positive integer"},
		{"a decimal price", func(p *v1alpha1.PaymentPolicy) { p.Spec.Rules[1].Price = "0.001" }, "positive integer"},
		{"a price past 2^53", func(p *v1alpha1.PaymentPolicy) { p.Spec.Rules[1].Price = "9007199254740992" }, "2^53"},
		{"a price on an allow", func(p *v1alpha1.PaymentPolicy) { p.Spec.Rules[0].Price = "1000" }, "only when action is Charge"},
		{"deny details on an allow", func(p *v1alpha1.PaymentPolicy) { p.Spec.Rules[0].Deny = &v1alpha1.RuleDeny{Status: 404} }, "only when action is Deny"},
		{"deny status", func(p *v1alpha1.PaymentPolicy) {
			p.Spec.Rules[0].Action, p.Spec.Rules[0].Deny = "Deny", &v1alpha1.RuleDeny{Status: 302}
		}, "deny.status"},
		{"deny code", func(p *v1alpha1.PaymentPolicy) {
			p.Spec.Rules[0].Action, p.Spec.Rules[0].Deny = "Deny", &v1alpha1.RuleDeny{Code: "Not For Sale"}
		}, "deny.code"},
		{"path without a slash", func(p *v1alpha1.PaymentPolicy) { p.Spec.Rules[0].Match.Path = "free" }, "endpoint.path"},
		{"a star in the middle", func(p *v1alpha1.PaymentPolicy) { p.Spec.Rules[0].Match.Path = "/a/*/b" }, "endpoint.path"},
		{"method", func(p *v1alpha1.PaymentPolicy) { p.Spec.Rules[0].Match.Methods = []string{"HEAD"} }, "endpoint.methods"},
		{"ipIn", func(p *v1alpha1.PaymentPolicy) { p.Spec.Rules[0].Match.IPIn = []string{"10.0.0.1"} }, "ip_in"},
		{"origin with a path", func(p *v1alpha1.PaymentPolicy) {
			p.Spec.Rules[0].Match.SignatureAgents = []string{"https://agent.example/"}
		}, "plain https origin"},
		{"origin in upper case", func(p *v1alpha1.PaymentPolicy) {
			p.Spec.Rules[0].Match.SignatureAgents = []string{"https://Agent.example"}
		}, "plain https origin"},
		{"origin with the default port", func(p *v1alpha1.PaymentPolicy) {
			p.Spec.Rules[0].Match.SignatureAgents = []string{"https://agent.example:443"}
		}, "plain https origin"},
		{"http origin", func(p *v1alpha1.PaymentPolicy) {
			p.Spec.Rules[0].Match.SignatureAgents = []string{"http://agent.example"}
		}, "plain https origin"},
		{"more origins than are fetched", func(p *v1alpha1.PaymentPolicy) {
			o := many(pricing.MaxSignatureOrigins + 1)
			p.Spec.Rules[0].Match.SignatureAgents, p.Spec.Rules[1].Match.SignatureAgents = o[:10], o[10:]
		}, "at most 16"},
		{"limit key", func(p *v1alpha1.PaymentPolicy) {
			p.Spec.Rules[0].RateLimit = &v1alpha1.RuleLimit{Key: "Caller", Quota: 1, Window: "1m"}
		}, "rateLimit: key"},
		{"quota", func(p *v1alpha1.PaymentPolicy) {
			p.Spec.Rules[0].FreeQuota = &v1alpha1.RuleLimit{Key: "IP", Quota: 0, Window: "1m"}
		}, "freeQuota: quota"},
		{"window not a duration", func(p *v1alpha1.PaymentPolicy) {
			p.Spec.Rules[0].RateLimit = &v1alpha1.RuleLimit{Key: "IP", Quota: 1, Window: "60"}
		}, "window"},
		{"window not whole seconds", func(p *v1alpha1.PaymentPolicy) {
			p.Spec.Rules[0].RateLimit = &v1alpha1.RuleLimit{Key: "IP", Quota: 1, Window: "1500ms"}
		}, "whole seconds"},
		{"window zero", func(p *v1alpha1.PaymentPolicy) {
			p.Spec.Rules[0].RateLimit = &v1alpha1.RuleLimit{Key: "IP", Quota: 1, Window: "0s"}
		}, "whole seconds"},
		{"window too long", func(p *v1alpha1.PaymentPolicy) {
			p.Spec.Rules[0].RateLimit = &v1alpha1.RuleLimit{Key: "IP", Quota: 1, Window: "745h"}
		}, "whole seconds"},
	}
	for _, c := range cases {
		pp := rulesPolicy("shop", "a")
		pp.UID = testUID
		c.edit(pp)
		doc, err := Compile(pp, testNetworks)
		if err == nil || doc != nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want one mentioning %q", c.name, err, c.want)
		}
	}
	// Exactly the number of origins that are fetched is fine.
	pp := rulesPolicy("shop", "a")
	pp.UID = testUID
	pp.Spec.Rules[0].Match.SignatureAgents = many(pricing.MaxSignatureOrigins)
	if _, err := Compile(pp, testNetworks); err != nil {
		t.Errorf("%d origins: %v", pricing.MaxSignatureOrigins, err)
	}
}
