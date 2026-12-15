package controller

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-logr/logr"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"
	"sigs.k8s.io/yaml"

	"github.com/amoghjay/x402_gateway/api/v1alpha1"
	"github.com/amoghjay/x402_gateway/internal/chain"
	"github.com/amoghjay/x402_gateway/internal/pricing"
	"github.com/amoghjay/x402_gateway/internal/webbotauth"
)

// The reconciler against a real kube-apiserver and etcd (envtest), with the real CRDs:
// ours from deploy/k8s/crd, HTTPRoute and ReferenceGrant from the gateway-api module
// (the version the cluster runs), EnvoyExtensionPolicy from Envoy Gateway v1.9.2 in
// testdata. So a wrong field name in what the controller writes fails here, not on GKE.
//
// envtest runs no other controllers: nothing garbage-collects owned objects and nothing
// plays Envoy Gateway, so the test asserts owner references and writes the
// EnvoyExtensionPolicy status itself where the real controller would.
//
// Needs KUBEBUILDER_ASSETS (`make test-envtest`); skipped without it, except in CI.
func TestReconciler(t *testing.T) {
	if os.Getenv("KUBEBUILDER_ASSETS") == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("KUBEBUILDER_ASSETS is unset in CI: the envtest step is missing")
		}
		t.Skip("set KUBEBUILDER_ASSETS to run against envtest (make test-envtest)")
	}
	ctrl.SetLogger(logr.Discard())

	gatewayAPI, err := exec.Command("go", "list", "-m", "-f", "{{.Dir}}", "sigs.k8s.io/gateway-api").Output()
	if err != nil {
		t.Fatalf("locate the gateway-api module: %v", err)
	}
	crds := filepath.Join(strings.TrimSpace(string(gatewayAPI)), "config", "crd", "standard")
	env := &envtest.Environment{
		CRDDirectoryPaths: []string{
			filepath.Join("..", "..", "deploy", "k8s", "crd"),
			filepath.Join(crds, "gateway.networking.k8s.io_httproutes.yaml"),
			filepath.Join(crds, "gateway.networking.k8s.io_referencegrants.yaml"),
			filepath.Join("testdata", "gateway.envoyproxy.io_envoyextensionpolicies.yaml"),
		},
		ErrorIfCRDPathMissing: true,
	}
	cfg, err := env.Start()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = env.Stop() })

	scheme := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := v1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	mgr, err := ctrl.NewManager(cfg, ctrl.Options{
		Scheme:                 scheme,
		Metrics:                metricsserver.Options{BindAddress: "0"},
		HealthProbeBindAddress: "0",
	})
	if err != nil {
		t.Fatal(err)
	}
	fd := newFakeDirectory(t) // a Web Bot Auth key directory a rule can name
	directories := NewDirectories()
	directories.Client = fd.client()
	directories.Log = slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn + 8}))

	r := &Reconciler{
		Client:          mgr.GetClient(),
		Scheme:          scheme,
		Log:             slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn})),
		Filter:          Backend{Namespace: "x402-system", Name: "x402-filter", Port: 9002},
		PricesNamespace: "x402-system",
		PricesName:      "x402-prices",
		GrantName:       "extension-policies-to-filter",
		Networks:        []chain.Profile{chain.BaseSepolia},
		Directories:     directories,
	}
	if err := r.SetupWithManager(mgr); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() {
		if err := mgr.Start(ctx); err != nil {
			t.Error("manager:", err)
		}
	}()

	// Assertions read straight from the API server, never through the manager's cache.
	c, err := client.New(cfg, client.Options{Scheme: scheme})
	if err != nil {
		t.Fatal(err)
	}
	h := &harness{t: t, ctx: ctx, c: c}
	for _, ns := range []string{"demo", "shop", "x402-system"} {
		h.create(h.obj("v1", "Namespace", "", ns, nil))
	}

	// The subtests share state and run in order.
	t.Run("accept", func(t *testing.T) {
		h.t = t
		h.create(h.httpRoute("demo", "httpbin"))
		// The deployed sample, as applied: a bad edit to it fails here, not on the cluster.
		h.create(h.fromFile(filepath.Join("..", "..", "deploy", "k8s", "demo", "40-paymentpolicy.yaml")))

		h.eventually("policy accepted", func() error { return h.accepted("demo", "httpbin", metav1.ConditionTrue, v1alpha1.ReasonAccepted) })

		eep := h.get(eepGVK, "demo", "x402-httpbin")
		owner := metav1.GetControllerOf(eep)
		if owner == nil || owner.Kind != "PaymentPolicy" || owner.Name != "httpbin" {
			t.Errorf("EnvoyExtensionPolicy owner = %+v, want the PaymentPolicy", owner)
		}
		// What the API server stored, after the CRD's own validation and defaulting.
		raw, _ := json.Marshal(eep.Object["spec"])
		for _, want := range []string{`"messageTimeout":"10s"`, `"statusOnError":503`, `"failOpen":false`, `"xds.route_name"`} {
			if !strings.Contains(string(raw), want) {
				t.Errorf("EnvoyExtensionPolicy spec lacks %s: %s", want, raw)
			}
		}

		h.eventually("table has the route", func() error { return h.table("httproute/demo/httpbin") })
		h.eventually("grant lists demo", func() error { return h.grant("demo") })
	})

	t.Run("target not found, then found", func(t *testing.T) {
		h.t = t
		h.create(policy("shop", "catalog", "catalog", "2500"))
		h.eventually("TargetNotFound", func() error {
			return h.accepted("shop", "catalog", metav1.ConditionFalse, v1alpha1.ReasonTargetNotFound)
		})
		if err := h.table("httproute/demo/httpbin"); err != nil {
			t.Error(err)
		}
		if _, err := h.tryGet(eepGVK, "shop", "x402-catalog"); !apierrors.IsNotFound(err) {
			t.Errorf("EnvoyExtensionPolicy written for a missing route: %v", err)
		}

		h.create(h.httpRoute("shop", "catalog"))
		h.eventually("accepted once the route exists", func() error {
			return h.accepted("shop", "catalog", metav1.ConditionTrue, v1alpha1.ReasonAccepted)
		})
		h.eventually("table has both routes", func() error { return h.table("httproute/demo/httpbin", "httproute/shop/catalog") })
		h.eventually("grant lists both namespaces", func() error { return h.grant("demo", "shop") })
	})

	t.Run("price change", func(t *testing.T) {
		h.t = t
		var pp v1alpha1.PaymentPolicy
		h.must(c.Get(ctx, client.ObjectKey{Namespace: "shop", Name: "catalog"}, &pp))
		pp.Spec.Price = "3000"
		h.must(c.Update(ctx, &pp))
		h.eventually("new price in the table", func() error {
			prices, err := h.prices()
			if err != nil {
				return err
			}
			e, ok := prices.Lookup("httproute/shop/catalog")
			if !ok || e.Price.String() != "3000" {
				return fmt.Errorf("price = %v", e)
			}
			return nil
		})
	})

	// A policy the schema allows but this controller refuses (the zero address as payTo:
	// the schema checks only its shape). Its route must not go free: the EnvoyExtensionPolicy stays and the
	// table blocks the route, so the filter answers 503. Fixed, it is priced again.
	t.Run("invalid policy blocks its route", func(t *testing.T) {
		h.t = t
		var pp v1alpha1.PaymentPolicy
		h.must(c.Get(ctx, client.ObjectKey{Namespace: "shop", Name: "catalog"}, &pp))
		payTo := pp.Spec.PayTo
		pp.Spec.PayTo = "0x0000000000000000000000000000000000000000"
		h.must(c.Update(ctx, &pp))
		h.eventually("Invalid", func() error { return h.accepted("shop", "catalog", metav1.ConditionFalse, v1alpha1.ReasonInvalid) })
		h.eventually("route blocked, not priced", func() error {
			prices, err := h.prices()
			if err != nil {
				return err
			}
			if _, priced := prices.Lookup("httproute/shop/catalog"); priced {
				return errors.New("still priced")
			}
			if why, blocked := prices.Blocked("httproute/shop/catalog"); !blocked || !strings.Contains(why, "zero address") {
				return fmt.Errorf("blocked = %v (%q)", blocked, why)
			}
			if _, ok := prices.Lookup("httproute/demo/httpbin"); !ok {
				return errors.New("the other route lost its price")
			}
			return nil
		})
		if _, err := h.tryGet(eepGVK, "shop", "x402-catalog"); err != nil {
			t.Errorf("EnvoyExtensionPolicy removed for an invalid policy (the route would go free): %v", err)
		}
		if err := h.grant("demo", "shop"); err != nil {
			t.Error(err)
		}

		h.must(c.Get(ctx, client.ObjectKey{Namespace: "shop", Name: "catalog"}, &pp))
		pp.Spec.PayTo = payTo
		h.must(c.Update(ctx, &pp))
		h.eventually("accepted again", func() error { return h.accepted("shop", "catalog", metav1.ConditionTrue, v1alpha1.ReasonAccepted) })
		h.eventually("priced again", func() error { return h.table("httproute/demo/httpbin", "httproute/shop/catalog") })
	})

	t.Run("mirrors Envoy Gateway's verdict", func(t *testing.T) {
		h.t = t
		h.setEEPAccepted("demo", "x402-httpbin", "False", "Conflicted", "another policy targets the route")
		h.eventually("Conflicted mirrored", func() error {
			return h.accepted("demo", "httpbin", metav1.ConditionFalse, v1alpha1.ReasonConflicted)
		})
		h.setEEPAccepted("demo", "x402-httpbin", "True", "Accepted", "Policy has been accepted.")
		h.eventually("Accepted again", func() error {
			return h.accepted("demo", "httpbin", metav1.ConditionTrue, v1alpha1.ReasonAccepted)
		})
	})

	t.Run("delete policy", func(t *testing.T) {
		h.t = t
		h.must(c.Delete(ctx, policy("shop", "catalog", "catalog", "")))
		h.eventually("route dropped from the table", func() error { return h.table("httproute/demo/httpbin") })
		h.eventually("namespace dropped from the grant", func() error { return h.grant("demo") })
		// envtest has no garbage collector: the owner reference asserted above is what
		// deletes the EnvoyExtensionPolicy on a real cluster.
	})

	t.Run("delete route", func(t *testing.T) {
		h.t = t
		h.must(c.Delete(ctx, h.httpRoute("demo", "httpbin")))
		h.eventually("TargetNotFound after the route is gone", func() error {
			return h.accepted("demo", "httpbin", metav1.ConditionFalse, v1alpha1.ReasonTargetNotFound)
		})
		h.eventually("EnvoyExtensionPolicy removed", func() error {
			_, err := h.tryGet(eepGVK, "demo", "x402-httpbin")
			if !apierrors.IsNotFound(err) {
				return fmt.Errorf("still there: %w", err)
			}
			return nil
		})
		h.eventually("empty table", func() error { return h.table() })
		h.eventually("grant removed", func() error {
			_, err := h.tryGet(referenceGrantGVK, "x402-system", "extension-policies-to-filter")
			if !apierrors.IsNotFound(err) {
				return fmt.Errorf("still there: %w", err)
			}
			return nil
		})
	})

	t.Run("schema refuses", func(t *testing.T) {
		h.t = t
		cases := []struct {
			name string
			edit func(*v1alpha1.PaymentPolicy)
			want string
		}{
			{"unit mistake", func(p *v1alpha1.PaymentPolicy) { p.Spec.Price = "0.001" }, "spec.price"},
			{"short payTo", func(p *v1alpha1.PaymentPolicy) { p.Spec.PayTo = "0xabc" }, "spec.payTo"},
			{"timeout too long", func(p *v1alpha1.PaymentPolicy) { p.Spec.MaxTimeoutSeconds = 601 }, "spec.maxTimeoutSeconds"},
			{"network not in the enum", func(p *v1alpha1.PaymentPolicy) { p.Spec.Network = "mainnet" }, "spec.network"},
			{"other kind", func(p *v1alpha1.PaymentPolicy) { p.Spec.TargetRef.Kind = "GRPCRoute" }, "spec.targetRef.kind"},
		}
		for _, cs := range cases {
			p := policy("demo", "bad-"+strings.ReplaceAll(cs.name, " ", "-"), "httpbin", "1000")
			cs.edit(p)
			err := c.Create(ctx, p)
			if err == nil || !apierrors.IsInvalid(err) || !strings.Contains(err.Error(), cs.want) {
				t.Errorf("%s: err = %v, want Invalid mentioning %s", cs.name, err, cs.want)
			}
		}

		var pp v1alpha1.PaymentPolicy
		h.must(c.Get(ctx, client.ObjectKey{Namespace: "demo", Name: "httpbin"}, &pp))
		pp.Spec.TargetRef.Name = "other"
		if err := c.Update(ctx, &pp); err == nil || !strings.Contains(err.Error(), "immutable") {
			t.Errorf("targetRef change: err = %v, want immutable", err)
		}
	})

	// A route decided by rules: the controller compiles the policy into a document, stores
	// it beside the table, lists the route under the table's policy section, and reports
	// on it in Compiled.
	rulesKey := client.ObjectKey{Namespace: "demo", Name: "httpbin-rules"}
	const rulesRoute = "httproute/demo/httpbin-rules"
	// stored is the document the controller must have written for the policy as the API
	// server holds it now, with its ConfigMap key.
	stored := func() (key string, doc *Compiled) {
		var pp v1alpha1.PaymentPolicy
		h.must(c.Get(ctx, rulesKey, &pp))
		doc, err := Compile(&pp, r.Networks)
		h.must(err)
		return pricing.PolicyKey(string(pp.UID)), doc
	}
	t.Run("rules policy", func(t *testing.T) {
		h.t = t
		h.create(h.httpRoute("demo", "httpbin-rules"))
		// The deployed sample, as applied: a bad edit to it fails here, not on the cluster.
		h.create(h.fromFileDoc(filepath.Join("..", "..", "deploy", "k8s", "demo-rules", "rules.yaml"), 1))

		h.eventually("accepted", func() error {
			return h.accepted("demo", "httpbin-rules", metav1.ConditionTrue, v1alpha1.ReasonAccepted)
		})
		h.eventually("compiled at version 1", func() error {
			return h.compiled("demo", "httpbin-rules", metav1.ConditionTrue, v1alpha1.ReasonCompiled, "version 1: 5 rules")
		})
		key, doc := stored()
		h.eventually("document in the ConfigMap", func() error { return h.document(key, doc.Body) })
		h.eventually("route on the document in the table", func() error {
			prices, err := h.prices()
			if err != nil {
				return err
			}
			if r, ok := prices.Platform(rulesRoute); !ok || r.Project != doc.ID || r.NoPolicy != "deny" {
				return fmt.Errorf("rules route = %+v, %v", r, ok)
			}
			if _, priced := prices.Lookup(rulesRoute); priced {
				return errors.New("also priced")
			}
			return nil
		})
		// The filter's own loader takes the ConfigMap as written and has the document.
		cm := h.get(configMapGVK, "x402-system", "x402-prices")
		data, _, _ := unstructured.NestedStringMap(cm.Object, "data")
		table, err := pricing.Build(data, nil, pricing.KeysHTTPRoute, r.Networks, slog.New(slog.DiscardHandler))
		if err != nil || table.Policy(doc.ID) == nil || len(table.Policy(doc.ID).Rules) != 5 {
			t.Errorf("the filter's loader: %v, policy %v", err, table.Policy(doc.ID))
		}

		eep := h.get(eepGVK, "demo", "x402-httpbin-rules")
		raw, _ := json.Marshal(eep.Object["spec"])
		for _, want := range []string{`"messageTimeout":"10s"`, `"attributes":["xds.route_name","source.address"]`} {
			if !strings.Contains(string(raw), want) {
				t.Errorf("a rules route's EnvoyExtensionPolicy lacks %s: %s", want, raw)
			}
		}

		// An edit raises the generation, and with it the document's version.
		var pp v1alpha1.PaymentPolicy
		h.must(c.Get(ctx, rulesKey, &pp))
		pp.Spec.Rules[4].Price = "2000"
		h.must(c.Update(ctx, &pp))
		h.eventually("compiled at version 2", func() error {
			return h.compiled("demo", "httpbin-rules", metav1.ConditionTrue, v1alpha1.ReasonCompiled, "version 2: 5 rules")
		})
		key, doc = stored()
		if doc.Policy.Version != 2 || doc.Policy.Rules[4].Action.Accepts[0].Amount != "2000" {
			t.Fatalf("version %d, amount %s", doc.Policy.Version, doc.Policy.Rules[4].Action.Accepts[0].Amount)
		}
		h.eventually("version 2 reaches the ConfigMap", func() error { return h.document(key, doc.Body) })
	})

	// Rules the schema allows but the controller cannot compile (the zero address as payTo).
	// The route must not go free: the EnvoyExtensionPolicy stays, the table blocks the
	// route, and no document is offered for it. Fixed, it is decided by its rules again.
	t.Run("invalid rules block the route", func(t *testing.T) {
		h.t = t
		key, _ := stored()
		var pp v1alpha1.PaymentPolicy
		h.must(c.Get(ctx, rulesKey, &pp))
		payTo := pp.Spec.PayTo
		pp.Spec.PayTo = "0x0000000000000000000000000000000000000000"
		h.must(c.Update(ctx, &pp))
		h.eventually("Invalid", func() error {
			return h.accepted("demo", "httpbin-rules", metav1.ConditionFalse, v1alpha1.ReasonInvalid)
		})
		h.eventually("not Compiled", func() error {
			return h.compiled("demo", "httpbin-rules", metav1.ConditionFalse, v1alpha1.ReasonCompileInvalid, "zero address")
		})
		h.eventually("route blocked", func() error {
			prices, err := h.prices()
			if err != nil {
				return err
			}
			if _, ok := prices.Platform(rulesRoute); ok {
				return errors.New("still on its document")
			}
			if why, blocked := prices.Blocked(rulesRoute); !blocked || !strings.Contains(why, "zero address") {
				return fmt.Errorf("blocked = %v (%q)", blocked, why)
			}
			return h.noData(key)
		})
		if _, err := h.tryGet(eepGVK, "demo", "x402-httpbin-rules"); err != nil {
			t.Errorf("EnvoyExtensionPolicy removed for an invalid policy (the route would go free): %v", err)
		}

		h.must(c.Get(ctx, rulesKey, &pp))
		pp.Spec.PayTo = payTo
		h.must(c.Update(ctx, &pp))
		h.eventually("accepted again", func() error {
			return h.accepted("demo", "httpbin-rules", metav1.ConditionTrue, v1alpha1.ReasonAccepted)
		})
		key, doc := stored()
		h.eventually("its document is back", func() error { return h.document(key, doc.Body) })
	})

	// A second rules policy with the same rule names: its own document under its own key,
	// its own rule uids. And two policies on one route block it, whichever came first.
	t.Run("two rules policies", func(t *testing.T) {
		h.t = t
		h.create(h.httpRoute("shop", "metered"))
		other := rulesPolicy("shop", "metered",
			v1alpha1.Rule{Name: "free", Match: v1alpha1.RuleMatch{Path: "/free"}, Action: "Allow"},
			v1alpha1.Rule{Name: "paid", Match: v1alpha1.RuleMatch{Path: "/*"}, Action: "Charge", Price: "500"})
		h.create(other)
		h.eventually("accepted", func() error { return h.accepted("shop", "metered", metav1.ConditionTrue, v1alpha1.ReasonAccepted) })
		h.must(c.Get(ctx, client.ObjectKeyFromObject(other), other))
		otherDoc, err := Compile(other, r.Networks)
		h.must(err)
		key, doc := stored()
		if otherDoc.ID == doc.ID || otherDoc.Policy.Rules[0].UID == doc.Policy.Rules[0].UID {
			t.Fatalf("the two policies share an id or a rule uid: %s %s", otherDoc.ID, otherDoc.Policy.Rules[0].UID)
		}
		h.eventually("both documents, both routes", func() error {
			if err := h.document(pricing.PolicyKey(otherDoc.ID), otherDoc.Body); err != nil {
				return err
			}
			if err := h.document(key, doc.Body); err != nil {
				return err
			}
			prices, err := h.prices()
			if err != nil {
				return err
			}
			a, _ := prices.Platform(rulesRoute)
			b, _ := prices.Platform("httproute/shop/metered")
			if a.Project != doc.ID || b.Project != otherDoc.ID {
				return fmt.Errorf("routes on %q and %q", a.Project, b.Project)
			}
			return nil
		})

		dup := policy("shop", "metered-too", "metered", "1000")
		h.create(dup)
		h.eventually("a route with two policies is blocked", func() error {
			prices, err := h.prices()
			if err != nil {
				return err
			}
			if why, ok := prices.Blocked("httproute/shop/metered"); !ok || !strings.Contains(why, "both target this route") {
				return fmt.Errorf("blocked = %v (%q)", ok, why)
			}
			if _, ok := prices.Platform(rulesRoute); !ok {
				return errors.New("the other route was disturbed")
			}
			return nil
		})
		h.must(c.Delete(ctx, dup))
		h.eventually("decided by its rules again", func() error {
			prices, err := h.prices()
			if err != nil {
				return err
			}
			if b, ok := prices.Platform("httproute/shop/metered"); !ok || b.Project != otherDoc.ID {
				return fmt.Errorf("route = %+v, %v", b, ok)
			}
			return nil
		})

		h.must(c.Delete(ctx, other))
		h.eventually("its document and route removed, the other's kept", func() error {
			if err := h.noData(pricing.PolicyKey(otherDoc.ID)); err != nil {
				return err
			}
			prices, err := h.prices()
			if err != nil {
				return err
			}
			if _, ok := prices.Platform("httproute/shop/metered"); ok {
				return errors.New("route still listed")
			}
			return h.document(key, doc.Body)
		})
	})

	t.Run("rules schema refuses", func(t *testing.T) {
		h.t = t
		limit := func(key string, quota int64, window string) *v1alpha1.RuleLimit {
			return &v1alpha1.RuleLimit{Key: key, Quota: quota, Window: window}
		}
		cases := []struct {
			name string
			edit func(*v1alpha1.PaymentPolicy)
			want string
		}{
			{"rules and a price", func(p *v1alpha1.PaymentPolicy) { p.Spec.Price = "1000" }, "set either price"},
			{"neither", func(p *v1alpha1.PaymentPolicy) { p.Spec.Rules = nil }, "set either price"},
			{"no network", func(p *v1alpha1.PaymentPolicy) { p.Spec.Network = "" }, "spec.network"},
			{"no payTo", func(p *v1alpha1.PaymentPolicy) { p.Spec.PayTo = "" }, "spec.payTo"},
			{"async", func(p *v1alpha1.PaymentPolicy) { p.Spec.CaptureMode = "Async" }, "captureMode must be Sync"},
			{"unmatched", func(p *v1alpha1.PaymentPolicy) { p.Spec.Unmatched = "Maybe" }, "spec.unmatched"},
			{"header", func(p *v1alpha1.PaymentPolicy) { p.Spec.ClientIP = &v1alpha1.ClientIP{Header: "x forwarded"} }, "spec.clientIP.header"},
			{"65 rules", func(p *v1alpha1.PaymentPolicy) {
				for i := range 63 {
					p.Spec.Rules = append(p.Spec.Rules, v1alpha1.Rule{Name: fmt.Sprintf("r%d", i), Match: v1alpha1.RuleMatch{Path: "/x"}, Action: "Allow"})
				}
			}, "spec.rules"},
			{"duplicate name", func(p *v1alpha1.PaymentPolicy) { p.Spec.Rules[1].Name = "free" }, "Duplicate value"},
			{"rule name", func(p *v1alpha1.PaymentPolicy) { p.Spec.Rules[0].Name = "Free/1" }, "spec.rules[0].name"},
			{"action", func(p *v1alpha1.PaymentPolicy) { p.Spec.Rules[0].Action = "Redirect" }, "spec.rules[0].action"},
			{"charge without a price", func(p *v1alpha1.PaymentPolicy) { p.Spec.Rules[1].Price = "" }, "price is set exactly when action is Charge"},
			{"price on an allow", func(p *v1alpha1.PaymentPolicy) { p.Spec.Rules[0].Price = "1000" }, "price is set exactly when action is Charge"},
			{"unit mistake", func(p *v1alpha1.PaymentPolicy) { p.Spec.Rules[1].Price = "0.001" }, "spec.rules[1].price"},
			{"deny on an allow", func(p *v1alpha1.PaymentPolicy) { p.Spec.Rules[0].Deny = &v1alpha1.RuleDeny{Status: 404} }, "deny applies only when action is Deny"},
			{"description on an allow", func(p *v1alpha1.PaymentPolicy) { p.Spec.Rules[0].Description = "x" }, "description applies only when action is Charge"},
			{"deny status", func(p *v1alpha1.PaymentPolicy) {
				p.Spec.Rules[0].Action, p.Spec.Rules[0].Deny = "Deny", &v1alpha1.RuleDeny{Status: 302}
			}, "spec.rules[0].deny.status"},
			{"deny code", func(p *v1alpha1.PaymentPolicy) {
				p.Spec.Rules[0].Action, p.Spec.Rules[0].Deny = "Deny", &v1alpha1.RuleDeny{Code: "Not For Sale"}
			}, "spec.rules[0].deny.code"},
			{"path", func(p *v1alpha1.PaymentPolicy) { p.Spec.Rules[0].Match.Path = "free" }, "spec.rules[0].match.path"},
			{"path with a query", func(p *v1alpha1.PaymentPolicy) { p.Spec.Rules[0].Match.Path = "/free?x=1" }, "spec.rules[0].match.path"},
			{"method", func(p *v1alpha1.PaymentPolicy) { p.Spec.Rules[0].Match.Methods = []string{"HEAD"} }, "spec.rules[0].match.methods"},
			{"ipIn", func(p *v1alpha1.PaymentPolicy) { p.Spec.Rules[0].Match.IPIn = []string{"10.0.0.1"} }, "must be a CIDR range"},
			{"origin with a path", func(p *v1alpha1.PaymentPolicy) {
				p.Spec.Rules[0].Match.SignatureAgents = []string{"https://agent.example/"}
			}, "spec.rules[0].match.signatureAgents"},
			{"http origin", func(p *v1alpha1.PaymentPolicy) {
				p.Spec.Rules[0].Match.SignatureAgents = []string{"http://agent.example"}
			}, "spec.rules[0].match.signatureAgents"},
			{"limit key", func(p *v1alpha1.PaymentPolicy) { p.Spec.Rules[0].RateLimit = limit("Caller", 1, "1m") }, "spec.rules[0].rateLimit.key"},
			{"quota", func(p *v1alpha1.PaymentPolicy) { p.Spec.Rules[0].FreeQuota = limit("IP", 0, "1m") }, "spec.rules[0].freeQuota.quota"},
			{"window with a fraction", func(p *v1alpha1.PaymentPolicy) { p.Spec.Rules[0].RateLimit = limit("IP", 1, "1.5s") }, "spec.rules[0].rateLimit.window"},
			{"window without a unit", func(p *v1alpha1.PaymentPolicy) { p.Spec.Rules[0].RateLimit = limit("IP", 1, "60") }, "spec.rules[0].rateLimit.window"},
		}
		for _, cs := range cases {
			p := rulesPolicy("shop", "bad-"+strings.ReplaceAll(cs.name, " ", "-"))
			cs.edit(p)
			err := c.Create(ctx, p)
			if err == nil || !apierrors.IsInvalid(err) || !strings.Contains(err.Error(), cs.want) {
				t.Errorf("%s: err = %v, want Invalid mentioning %s", cs.name, err, cs.want)
			}
			if err == nil {
				_ = c.Delete(ctx, p)
			}
		}
		// unmatched and clientIP belong to rules.
		for name, edit := range map[string]func(*v1alpha1.PaymentPolicy){
			"unmatched": func(p *v1alpha1.PaymentPolicy) { p.Spec.Unmatched = "Allow" },
			"clientIP":  func(p *v1alpha1.PaymentPolicy) { p.Spec.ClientIP = &v1alpha1.ClientIP{Header: "x-forwarded-for"} },
		} {
			p := policy("shop", "bad-simple-"+strings.ToLower(name), "catalog", "1000")
			edit(p)
			if err := c.Create(ctx, p); err == nil || !strings.Contains(err.Error(), "apply only with rules") {
				t.Errorf("%s on a simple policy: err = %v", name, err)
			}
		}
		// A rules policy as a user writes it gets Sync and no unmatched default (Deny applies).
		var pp v1alpha1.PaymentPolicy
		h.must(c.Get(ctx, rulesKey, &pp))
		if pp.Spec.CaptureMode != "Sync" || pp.Spec.FailureMode != "Closed" || pp.Spec.Unmatched != "Allow" {
			t.Errorf("stored: captureMode %q, failureMode %q, unmatched %q", pp.Spec.CaptureMode, pp.Spec.FailureMode, pp.Spec.Unmatched)
		}
	})

	// A rule naming a signature agent: the controller fetches that origin's key directory
	// into the ConfigMap for the filter, says so in Compiled, and drops it when no rule
	// names the origin any more.
	t.Run("signature agent keys", func(t *testing.T) {
		h.t = t
		var pp v1alpha1.PaymentPolicy
		h.must(c.Get(ctx, rulesKey, &pp))
		pp.Spec.Rules[0].Match.SignatureAgents = []string{fd.URL}
		h.must(c.Update(ctx, &pp))
		h.eventually("keys in the ConfigMap", func() error {
			cm, err := h.tryGet(configMapGVK, "x402-system", "x402-prices")
			if err != nil {
				return err
			}
			got, _, _ := unstructured.NestedString(cm.Object, "data", pricing.AgentsKey)
			var dirs map[string]webbotauth.Directory
			if err := json.Unmarshal([]byte(got), &dirs); err != nil {
				return fmt.Errorf("%s: %w (%q)", pricing.AgentsKey, err, got)
			}
			if d := dirs[fd.URL]; len(d.Keys) != 1 || d.Keys[0].Thumbprint != dirKeyThumb {
				return fmt.Errorf("%s = %s", pricing.AgentsKey, got)
			}
			return nil
		})
		h.eventually("Compiled names the origin", func() error {
			return h.compiled("demo", "httpbin-rules", metav1.ConditionTrue, v1alpha1.ReasonCompiled, "signature agents: "+fd.URL+" 1 keys")
		})

		h.must(c.Get(ctx, rulesKey, &pp))
		pp.Spec.Rules[0].Match.SignatureAgents = nil
		h.must(c.Update(ctx, &pp))
		h.eventually("keys removed with the rule's match", func() error { return h.noData(pricing.AgentsKey) })
	})

	t.Run("rules policy deleted", func(t *testing.T) {
		h.t = t
		key, _ := stored()
		var pp v1alpha1.PaymentPolicy
		h.must(c.Get(ctx, rulesKey, &pp))
		h.must(c.Delete(ctx, &pp))
		h.eventually("document and route removed", func() error {
			if err := h.noData(key); err != nil {
				return err
			}
			prices, err := h.prices()
			if err != nil {
				return err
			}
			if _, ok := prices.Platform(rulesRoute); ok {
				return errors.New("route still listed")
			}
			return nil
		})
	})

	// A simple policy carries no Compiled condition.
	t.Run("no Compiled condition without rules", func(t *testing.T) {
		h.t = t
		var pp v1alpha1.PaymentPolicy
		h.must(c.Get(ctx, client.ObjectKey{Namespace: "demo", Name: "httpbin"}, &pp))
		if meta.FindStatusCondition(pp.Status.Ancestors[0].Conditions, v1alpha1.ConditionCompiled) != nil {
			t.Error("a simple policy has a Compiled condition")
		}
	})
}

// noData checks the ConfigMap has no such key.
func (h *harness) noData(key string) error {
	cm, err := h.tryGet(configMapGVK, "x402-system", "x402-prices")
	if err != nil {
		return err
	}
	if _, ok, _ := unstructured.NestedString(cm.Object, "data", key); ok {
		return fmt.Errorf("%s is still there", key)
	}
	return nil
}

// fromFileDoc is the i-th YAML document of a file.
func (h *harness) fromFileDoc(path string, i int) *unstructured.Unstructured {
	h.t.Helper()
	raw, err := os.ReadFile(filepath.Clean(path)) // a fixture in the repo, not user input
	h.must(err)
	u := &unstructured.Unstructured{}
	h.must(yaml.Unmarshal([]byte(strings.Split(string(raw), "\n---\n")[i]), &u.Object))
	return u
}

// compiled checks a rules policy's Compiled condition; the message must contain msg.
func (h *harness) compiled(ns, name string, status metav1.ConditionStatus, reason, msg string) error {
	var pp v1alpha1.PaymentPolicy
	if err := h.c.Get(h.ctx, client.ObjectKey{Namespace: ns, Name: name}, &pp); err != nil {
		return err
	}
	if len(pp.Status.Ancestors) != 1 {
		return fmt.Errorf("ancestors = %d", len(pp.Status.Ancestors))
	}
	cond := meta.FindStatusCondition(pp.Status.Ancestors[0].Conditions, v1alpha1.ConditionCompiled)
	if cond == nil || cond.Status != status || cond.Reason != reason || !strings.Contains(cond.Message, msg) {
		return fmt.Errorf("Compiled = %+v, want %s/%s containing %q", cond, status, reason, msg)
	}
	return nil
}

// document checks the ConfigMap holds exactly this policy document under key.
func (h *harness) document(key string, want []byte) error {
	cm, err := h.tryGet(configMapGVK, "x402-system", "x402-prices")
	if err != nil {
		return err
	}
	got, ok, _ := unstructured.NestedString(cm.Object, "data", key)
	if !ok {
		return fmt.Errorf("no %s key", key)
	}
	if got != string(want) {
		return fmt.Errorf("%s holds another document (%d bytes, want %d)", key, len(got), len(want))
	}
	return nil
}

// policy is a PaymentPolicy as a user would write it: the schema fills the defaults.
func policy(ns, name, route, price string) *v1alpha1.PaymentPolicy {
	return &v1alpha1.PaymentPolicy{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name},
		Spec: v1alpha1.PaymentPolicySpec{
			TargetRef: v1alpha1.TargetRef{Name: route},
			Network:   "base-sepolia",
			Price:     price,
			PayTo:     "0x2a521BC1C1fda5C366aEf14A8326152de5EBfBe4",
		},
	}
}

type harness struct {
	t   *testing.T
	ctx context.Context
	c   client.Client
}

func (h *harness) must(err error) {
	h.t.Helper()
	if err != nil {
		h.t.Fatal(err)
	}
}

func (h *harness) obj(apiVersion, kind, ns, name string, spec map[string]any) *unstructured.Unstructured {
	u := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": apiVersion,
		"kind":       kind,
		"metadata":   map[string]any{"name": name},
	}}
	if ns != "" {
		u.SetNamespace(ns)
	}
	if spec != nil {
		u.Object["spec"] = spec
	}
	return u
}

func (h *harness) fromFile(path string) *unstructured.Unstructured {
	h.t.Helper()
	raw, err := os.ReadFile(filepath.Clean(path)) // a fixture in the repo, not user input
	h.must(err)
	u := &unstructured.Unstructured{}
	h.must(yaml.Unmarshal(raw, &u.Object))
	return u
}

func (h *harness) httpRoute(ns, name string) *unstructured.Unstructured {
	return h.obj("gateway.networking.k8s.io/v1", "HTTPRoute", ns, name, map[string]any{
		"rules": []any{map[string]any{"backendRefs": []any{map[string]any{"name": name, "port": int64(80)}}}},
	})
}

func (h *harness) create(o client.Object) {
	h.t.Helper()
	h.must(h.c.Create(h.ctx, o))
}

func (h *harness) tryGet(gvk schema.GroupVersionKind, ns, name string) (*unstructured.Unstructured, error) {
	u := &unstructured.Unstructured{}
	u.SetGroupVersionKind(gvk)
	return u, h.c.Get(h.ctx, client.ObjectKey{Namespace: ns, Name: name}, u)
}

func (h *harness) get(gvk schema.GroupVersionKind, ns, name string) *unstructured.Unstructured {
	h.t.Helper()
	u, err := h.tryGet(gvk, ns, name)
	h.must(err)
	return u
}

func (h *harness) eventually(what string, check func() error) {
	h.t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	var err error
	for time.Now().Before(deadline) {
		if err = check(); err == nil {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	h.t.Fatalf("%s: %v", what, err)
}

func (h *harness) accepted(ns, name string, status metav1.ConditionStatus, reason gatewayv1.PolicyConditionReason) error {
	var pp v1alpha1.PaymentPolicy
	if err := h.c.Get(h.ctx, client.ObjectKey{Namespace: ns, Name: name}, &pp); err != nil {
		return err
	}
	if len(pp.Status.Ancestors) != 1 {
		return fmt.Errorf("ancestors = %d", len(pp.Status.Ancestors))
	}
	a := pp.Status.Ancestors[0]
	if a.ControllerName != v1alpha1.ControllerName || string(a.AncestorRef.Name) != pp.Spec.TargetRef.Name {
		return fmt.Errorf("ancestor = %+v", a)
	}
	cond := meta.FindStatusCondition(a.Conditions, "Accepted")
	if cond == nil || cond.Status != status || cond.Reason != string(reason) {
		return fmt.Errorf("Accepted = %+v, want %s/%s", cond, status, reason)
	}
	if cond.ObservedGeneration != pp.Generation {
		return fmt.Errorf("observedGeneration %d, generation %d", cond.ObservedGeneration, pp.Generation)
	}
	return nil
}

func (h *harness) prices() (*pricing.Prices, error) {
	cm, err := h.tryGet(configMapGVK, "x402-system", "x402-prices")
	if err != nil {
		return nil, err
	}
	data, _, _ := unstructured.NestedString(cm.Object, "data", pricing.ConfigMapKey)
	return pricing.Parse([]byte(data), chain.BaseSepolia)
}

// table checks the ConfigMap holds exactly these routes and parses as the filter would.
func (h *harness) table(keys ...string) error {
	prices, err := h.prices()
	if err != nil {
		return err
	}
	if prices.Len() != len(keys) {
		return fmt.Errorf("routes = %d, want %d", prices.Len(), len(keys))
	}
	for _, k := range keys {
		if _, ok := prices.Lookup(k); !ok {
			return fmt.Errorf("route %s missing", k)
		}
	}
	return nil
}

func (h *harness) grant(namespaces ...string) error {
	g, err := h.tryGet(referenceGrantGVK, "x402-system", "extension-policies-to-filter")
	if err != nil {
		return err
	}
	from, _, _ := unstructured.NestedSlice(g.Object, "spec", "from")
	var got []string
	for _, f := range from {
		m := f.(map[string]any)
		if m["kind"] != "EnvoyExtensionPolicy" {
			return fmt.Errorf("from kind = %v", m["kind"])
		}
		got = append(got, m["namespace"].(string))
	}
	if strings.Join(got, ",") != strings.Join(namespaces, ",") {
		return fmt.Errorf("from = %v, want %v", got, namespaces)
	}
	return nil
}

// setEEPAccepted plays Envoy Gateway: writes the Accepted condition on an
// EnvoyExtensionPolicy's status.
func (h *harness) setEEPAccepted(ns, name, status, reason, message string) {
	h.t.Helper()
	eep := h.get(eepGVK, ns, name)
	h.must(unstructured.SetNestedSlice(eep.Object, []any{map[string]any{
		"ancestorRef":    map[string]any{"group": "gateway.networking.k8s.io", "kind": "HTTPRoute", "name": "httpbin"},
		"controllerName": "gateway.envoyproxy.io/gatewayclass-controller",
		"conditions": []any{map[string]any{
			"type": "Accepted", "status": status, "reason": reason, "message": message,
			"lastTransitionTime": time.Now().UTC().Format(time.RFC3339),
		}},
	}}, "status", "ancestors"))
	h.must(h.c.Status().Update(h.ctx, eep))
}
