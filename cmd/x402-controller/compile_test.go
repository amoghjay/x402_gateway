package main

import (
	"bytes"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/amoghjay/x402_gateway/internal/chain"
	"github.com/amoghjay/x402_gateway/internal/pricing"
)

const demoRules = "../../deploy/k8s/demo-rules/rules.yaml"

// loadDir reads a directory the way a filter with -prices-dir does.
func loadDir(t *testing.T, dir string) *pricing.Prices {
	t.Helper()
	data, err := pricing.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	p, err := pricing.Build(data, nil, pricing.KeysName, []chain.Profile{chain.BaseSepolia}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// `compile` turns the demo manifest (route and policy in one file) into a directory the
// filter loads: the route on its document, and the document's five rules.
func TestCompileWritesAFilterDirectory(t *testing.T) {
	dir := t.TempDir()
	var out, errOut bytes.Buffer
	if code := runCompile([]string{"-f", demoRules, "-out", dir, "-route", "rules"}, &out, &errOut); code != 0 {
		t.Fatalf("exit %d: %s%s", code, out.String(), errOut.String())
	}
	p := loadDir(t, dir)
	r, ok := p.Platform("rules")
	if !ok || r.NoPolicy != "deny" {
		t.Fatalf("route = %+v, %v", r, ok)
	}
	pol := p.Policy(r.Project)
	if pol == nil || len(pol.Rules) != 5 || pol.Version != 1 || pol.Rules[4].Action.Accepts[0].Amount != "1000" {
		t.Fatalf("policy = %+v", pol)
	}
	if !strings.Contains(out.String(), pricing.PolicyKey(r.Project)) || !strings.Contains(out.String(), pricing.ConfigMapKey) {
		t.Errorf("output does not name the files written: %s", out.String())
	}
	if _, err := os.Stat(filepath.Join(dir, pricing.AgentsKey)); err == nil {
		t.Error("agents.json written for a policy that names no signature agent")
	}

	// Again: the same document id (a file has no UID; it comes from the namespace and
	// name), so the same file is replaced and the counters carry on.
	if code := runCompile([]string{"-f", demoRules, "-out", dir, "-route", "rules"}, &out, &errOut); code != 0 {
		t.Fatalf("second run: exit %d: %s", code, errOut.String())
	}
	if again, _ := loadDir(t, dir).Platform("rules"); again.Project != r.Project {
		t.Errorf("the document id changed between runs: %s, %s", r.Project, again.Project)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 2 {
		t.Errorf("%d files in the directory, want prices.json and one policy", len(entries))
	}
}

// A prices.json already there keeps its priced routes, and other routes their documents.
func TestCompileKeepsTheRestOfTheTable(t *testing.T) {
	dir := t.TempDir()
	existing, err := os.ReadFile("../../internal/pricing/testdata/prices.json")
	if err != nil {
		t.Fatal(err)
	}
	existing = bytes.Replace(existing, []byte("httproute/demo/httpbin"), []byte("weather"), 1)
	if err := os.WriteFile(filepath.Join(dir, "prices.json"), existing, 0o600); err != nil { //nolint:gosec // the test's own temp dir
		t.Fatal(err)
	}
	for _, route := range []string{"rules", "more-rules"} {
		var out, errOut bytes.Buffer
		if code := runCompile([]string{"-f", demoRules, "-out", dir, "-route", route}, &out, &errOut); code != 0 {
			t.Fatalf("exit %d: %s", code, errOut.String())
		}
	}
	p := loadDir(t, dir)
	if _, ok := p.Lookup("weather"); !ok || p.Len() != 1 || p.PlatformLen() != 2 {
		t.Errorf("priced %v, rules routes %v", p.Keys(), p.PlatformKeys())
	}
}

func TestCompileRefuses(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	const head = "apiVersion: x402.dev/v1alpha1\nkind: PaymentPolicy\nmetadata: {name: a, namespace: demo}\nspec:\n  targetRef: {name: a}\n  network: base-sepolia\n  payTo: \"0x2a521BC1C1fda5C366aEf14A8326152de5EBfBe4\"\n"
	simple := write("simple.yaml", head+"  price: \"1000\"\n")
	invalid := write("invalid.yaml", head+"  rules:\n  - {name: paid, match: {path: /x}, action: Charge}\n")
	typo := write("typo.yaml", head+"  rules:\n  - {name: free, match: {path: /x}, action: Allow, rate_limit: {key: IP, quota: 1, window: 1m}}\n")
	two := write("two.yaml", head+"  rules:\n  - {name: free, match: {path: /x}, action: Allow}\n---\n"+head+"  rules:\n  - {name: free, match: {path: /x}, action: Allow}\n")
	outDir := filepath.Join(dir, "out")

	for _, c := range []struct {
		name string
		args []string
		code int
		want string
	}{
		{"no arguments", nil, 2, "usage"},
		{"no route", []string{"-f", demoRules, "-out", outDir}, 2, "usage"},
		{"an extra argument", []string{"-f", demoRules, "-out", outDir, "-route", "rules", "x"}, 2, "usage"},
		{"an unknown flag", []string{"-project", "p"}, 2, ""},
		{"a missing file", []string{"-f", filepath.Join(dir, "none.yaml"), "-out", outDir, "-route", "rules"}, 1, "no such file"},
		{"a policy without rules", []string{"-f", simple, "-out", outDir, "-route", "rules"}, 1, "spec.rules"},
		{"rules that do not compile", []string{"-f", invalid, "-out", outDir, "-route", "rules"}, 1, "price"},
		{"a misspelled field", []string{"-f", typo, "-out", outDir, "-route", "rules"}, 1, "rate_limit"},
		{"two policies in one file", []string{"-f", two, "-out", outDir, "-route", "rules"}, 1, "one PaymentPolicy"},
		{"a route name the filter cannot key on", []string{"-f", demoRules, "-out", outDir, "-route", "has space"}, 1, "has space"},
		{"a network this build does not know", []string{"-f", demoRules, "-out", outDir, "-route", "rules", "-networks", "nowhere"}, 1, "nowhere"},
	} {
		var out, errOut bytes.Buffer
		if code := runCompile(c.args, &out, &errOut); code != c.code || !strings.Contains(errOut.String(), c.want) {
			t.Errorf("%s: exit %d, want %d with %q in: %s", c.name, code, c.code, c.want, errOut.String())
		}
	}
	// Nothing was written for any of them.
	if entries, _ := os.ReadDir(outDir); len(entries) != 0 {
		t.Errorf("a refused compile left %d files", len(entries))
	}
}
