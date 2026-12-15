package v1alpha1

import (
	"os"
	"reflect"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"
)

// The generated CRD is what the API server enforces. This pins the rules the filter and
// the paywall rely on, so a dropped or mistyped marker fails here, not at `kubectl apply`.
func TestGeneratedCRD(t *testing.T) {
	raw, err := os.ReadFile("../../deploy/k8s/crd/x402.dev_paymentpolicies.yaml")
	if err != nil {
		t.Fatalf("read CRD (run `make generate`): %v", err)
	}
	var crd map[string]any
	if err := yaml.Unmarshal(raw, &crd); err != nil {
		t.Fatal(err)
	}

	if got := path(crd, "spec", "names", "shortNames"); !reflect.DeepEqual(got, []any{"pp"}) {
		t.Errorf("shortNames = %v, want [pp]", got)
	}
	versions, _ := path(crd, "spec", "versions").([]any)
	if len(versions) != 1 {
		t.Fatalf("versions = %d, want 1", len(versions))
	}
	v := versions[0].(map[string]any)
	if path(v, "subresources", "status") == nil {
		t.Error("status subresource missing")
	}
	if got := path(v, "name"); got != "v1alpha1" {
		t.Errorf("version = %v", got)
	}

	spec := path(v, "schema", "openAPIV3Schema", "properties", "spec").(map[string]any)
	// network and payTo are required in both forms; price or rules is a CEL rule, below.
	if got := spec["required"]; !reflect.DeepEqual(got, []any{"network", "payTo", "targetRef"}) {
		t.Errorf("spec.required = %v", got)
	}
	var specRules []string
	for _, r := range spec["x-kubernetes-validations"].([]any) {
		specRules = append(specRules, path(r, "rule").(string))
	}
	if len(specRules) != 3 || specRules[0] != "has(self.price) != has(self.rules)" ||
		specRules[1] != "!has(self.rules) || !has(self.captureMode) || self.captureMode == 'Sync'" ||
		specRules[2] != "has(self.rules) || (!has(self.unmatched) && !has(self.clientIP))" {
		t.Errorf("spec rules = %q", specRules)
	}
	props := spec["properties"].(map[string]any)

	checks := []struct {
		field string
		key   string
		want  any
	}{
		{"price", "pattern", "^[0-9]+$"},
		{"price", "maxLength", float64(15)},
		{"payTo", "pattern", "^0x[0-9a-fA-F]{40}$"},
		{"network", "enum", []any{"base-sepolia"}},
		{"assetTransferMethod", "enum", []any{"eip3009"}},
		{"assetTransferMethod", "default", "eip3009"},
		{"maxTimeoutSeconds", "minimum", float64(30)},
		{"maxTimeoutSeconds", "maximum", float64(600)},
		{"maxTimeoutSeconds", "default", float64(300)},
		{"failureMode", "enum", []any{"Closed"}},
		{"failureMode", "default", "Closed"},
		{"captureMode", "enum", []any{"Async", "Sync"}},
		{"captureMode", "default", "Sync"},
		{"description", "maxLength", float64(256)},
		{"unmatched", "enum", []any{"Allow", "Deny"}},
		{"unmatched", "default", nil}, // a default would be stamped on simple policies too
		{"rules", "minItems", float64(1)},
		{"rules", "maxItems", float64(64)},
		{"rules", "x-kubernetes-list-type", "map"},
		{"rules", "x-kubernetes-list-map-keys", []any{"name"}}, // rule names are unique
	}
	for _, c := range checks {
		if got := path(props, c.field, c.key); !reflect.DeepEqual(got, c.want) {
			t.Errorf("spec.%s.%s = %#v, want %#v", c.field, c.key, got, c.want)
		}
	}

	rules, _ := path(props, "targetRef", "x-kubernetes-validations").([]any)
	if len(rules) != 1 || path(rules[0], "rule") != "self == oldSelf" {
		t.Errorf("targetRef immutability rule missing: %v", rules)
	}
	if got := path(props, "targetRef", "properties", "kind", "enum"); !reflect.DeepEqual(got, []any{"HTTPRoute"}) {
		t.Errorf("targetRef.kind.enum = %v", got)
	}
	if got := path(props, "targetRef", "properties", "group", "default"); got != "gateway.networking.k8s.io" {
		t.Errorf("targetRef.group.default = %v", got)
	}
	if got := path(props, "help", "properties", "message", "maxLength"); got != float64(200) {
		t.Errorf("help.message.maxLength = %v", got)
	}
	for _, gone := range []string{"platform"} {
		if _, ok := props[gone]; ok {
			t.Errorf("spec.%s is still in the schema", gone)
		}
	}

	rule := path(props, "rules", "items").(map[string]any)
	if got := rule["required"]; !reflect.DeepEqual(got, []any{"action", "match", "name"}) {
		t.Errorf("rule.required = %v", got)
	}
	var ruleRules []string
	for _, r := range rule["x-kubernetes-validations"].([]any) {
		ruleRules = append(ruleRules, path(r, "rule").(string))
	}
	if want := []string{
		"(self.action == 'Charge') == has(self.price)",
		"!has(self.deny) || self.action == 'Deny'",
		"!has(self.description) || self.action == 'Charge'",
	}; !reflect.DeepEqual(ruleRules, want) {
		t.Errorf("rule rules = %q", ruleRules)
	}
	rp := rule["properties"].(map[string]any)
	limit := []any{"key", "quota", "window"}
	for _, c := range []struct {
		field []string
		want  any
	}{
		{[]string{"name", "pattern"}, "^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$"},
		{[]string{"action", "enum"}, []any{"Allow", "Deny", "Charge"}},
		// The same pattern and bound as spec.price.
		{[]string{"price", "pattern"}, "^[0-9]+$"},
		{[]string{"price", "maxLength"}, float64(15)},
		{[]string{"description", "maxLength"}, float64(256)},
		{[]string{"deny", "properties", "status", "minimum"}, float64(400)},
		{[]string{"deny", "properties", "status", "maximum"}, float64(599)},
		{[]string{"deny", "properties", "code", "pattern"}, "^[a-z0-9_]+$"},
		{[]string{"match", "required"}, []any{"path"}},
		{[]string{"match", "properties", "path", "pattern"}, `^/[^\s?#]*$`},
		{[]string{"match", "properties", "path", "maxLength"}, float64(512)},
		{[]string{"match", "properties", "methods", "items", "enum"}, []any{"GET", "POST", "PUT", "PATCH", "DELETE"}},
		{[]string{"match", "properties", "methods", "maxItems"}, float64(5)},
		{[]string{"match", "properties", "ipIn", "maxItems"}, float64(64)},
		{[]string{"match", "properties", "signatureAgents", "maxItems"}, float64(16)},
		{[]string{"match", "properties", "signatureAgents", "items", "pattern"}, "^https://[a-z0-9.-]+(:[0-9]{1,5})?$"},
		{[]string{"rateLimit", "required"}, limit},
		{[]string{"freeQuota", "required"}, limit},
		// "Caller" is not offered: the filter does not authenticate callers.
		{[]string{"rateLimit", "properties", "key", "enum"}, []any{"IP", "Global", "Agent"}},
		{[]string{"freeQuota", "properties", "key", "enum"}, []any{"IP", "Global", "Agent"}},
		{[]string{"rateLimit", "properties", "quota", "minimum"}, float64(1)},
		{[]string{"rateLimit", "properties", "window", "pattern"}, "^([0-9]{1,5}h)?([0-9]{1,5}m)?([0-9]{1,7}s)?$"},
		{[]string{"rateLimit", "properties", "window", "minLength"}, float64(2)},
	} {
		if got := path(rp, c.field...); !reflect.DeepEqual(got, c.want) {
			t.Errorf("rule.%s = %#v, want %#v", strings.Join(c.field, "."), got, c.want)
		}
	}
	cidr, _ := path(rp, "match", "properties", "ipIn", "x-kubernetes-validations").([]any)
	if len(cidr) != 1 || path(cidr[0], "rule") != "self.all(c, isCIDR(c))" {
		t.Errorf("ipIn rule = %v", cidr)
	}
	if got := path(props, "clientIP", "properties", "header", "pattern"); got != "^[A-Za-z0-9_-]+$" {
		t.Errorf("clientIP.header.pattern = %v", got)
	}

	// Status is the Gateway API PolicyStatus: ancestors, capped at 16 (GEP-713).
	status := path(v, "schema", "openAPIV3Schema", "properties", "status").(map[string]any)
	if got := path(status, "properties", "ancestors", "maxItems"); got != float64(16) {
		t.Errorf("status.ancestors.maxItems = %v, want 16", got)
	}

	cols, _ := v["additionalPrinterColumns"].([]any)
	var names []any
	for _, c := range cols {
		names = append(names, path(c, "name"))
	}
	if want := []any{"Route", "Network", "Price", "Accepted", "Reason", "Compiled", "Age"}; !reflect.DeepEqual(names, want) {
		t.Errorf("printer columns = %v, want %v", names, want)
	}
}

func path(v any, keys ...string) any {
	for _, k := range keys {
		m, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		v = m[k]
	}
	return v
}
