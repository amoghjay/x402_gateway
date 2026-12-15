package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/google/uuid"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/yaml"

	"github.com/amoghjay/x402_gateway/api/v1alpha1"
	"github.com/amoghjay/x402_gateway/internal/buildinfo"
	"github.com/amoghjay/x402_gateway/internal/chain"
	"github.com/amoghjay/x402_gateway/internal/controller"
	"github.com/amoghjay/x402_gateway/internal/pricing"
	"github.com/amoghjay/x402_gateway/internal/webbotauth"
)

// runCompile is `x402-controller compile -f policy.yaml -out DIR -route NAME`: it compiles a
// rules PaymentPolicy manifest, with the controller's own compiler, into the files a filter
// reads with -prices-dir, with no Kubernetes. It writes policy-<id>.json, puts the route in
// prices.json (keeping whatever else that file holds), and, when the rules name signature
// agents, fetches their key directories once into agents.json: run it again to refresh
// them. It returns the exit code.
//
// A file has no UID and no generation, so the document id is derived from the manifest's
// namespace and name (the same on every run) and the version is metadata.generation if the
// file states one, else 1.
func runCompile(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("compile", flag.ContinueOnError)
	fs.SetOutput(stderr)
	file := fs.String("f", "", "a PaymentPolicy manifest with spec.rules (YAML or JSON)")
	out := fs.String("out", "", "the directory the filter reads with -prices-dir")
	route := fs.String("route", "", "the route the policy decides, as the filter keys it: an Envoy route name, or with the filter's -route-from, the metadata value or the host")
	network := fs.String("networks", chain.BaseSepolia.Name, "comma-separated networks a policy may charge on, as the filter's -networks")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *file == "" || *out == "" || *route == "" || fs.NArg() != 0 {
		_, _ = fmt.Fprintln(stderr, "usage: x402-controller compile -f policy.yaml -out DIR -route NAME [-networks "+chain.BaseSepolia.Name+"]")
		return 2
	}
	if err := compileTo(*file, *out, *route, *network, stdout); err != nil {
		_, _ = fmt.Fprintln(stderr, "compile:", err)
		return 1
	}
	return 0
}

func compileTo(file, dir, route, networks string, stdout io.Writer) error {
	profiles, err := parseNetworks(networks)
	if err != nil {
		return err
	}
	raw, err := os.ReadFile(filepath.Clean(file))
	if err != nil {
		return err
	}
	// The file may hold other objects too (the route, say): the one PaymentPolicy is taken.
	var pp v1alpha1.PaymentPolicy
	found := 0
	for _, doc := range bytes.Split(raw, []byte("\n---")) {
		var kind metav1.TypeMeta
		if yaml.Unmarshal(doc, &kind) != nil || kind.Kind != "PaymentPolicy" {
			continue
		}
		if found++; found > 1 {
			break
		}
		if err := yaml.UnmarshalStrict(doc, &pp); err != nil {
			return fmt.Errorf("%s: %w", file, err)
		}
	}
	if found != 1 || len(pp.Spec.Rules) == 0 {
		return fmt.Errorf("%s: want one PaymentPolicy with spec.rules (a policy with a single price is a route in prices.json)", file)
	}
	if pp.UID == "" {
		pp.UID = types.UID(uuid.NewSHA1(uuid.NameSpaceURL, []byte("x402.dev/paymentpolicy/"+pp.Namespace+"/"+pp.Name)).String())
	}
	pp.Generation = max(pp.Generation, 1)
	doc, err := controller.Compile(&pp, profiles)
	if err != nil {
		return err
	}

	// prices.json: the route under the table's policy section, everything else kept.
	table := map[string]json.RawMessage{"schemaVersion": json.RawMessage("1"), "routes": json.RawMessage("{}")}
	if old, err := os.ReadFile(filepath.Join(dir, pricing.ConfigMapKey)); err == nil { //nolint:gosec // the operator's table directory
		if err := json.Unmarshal(old, &table); err != nil {
			return fmt.Errorf("%s: %w", pricing.ConfigMapKey, err)
		}
	}
	section := map[string]pricing.PlatformRoute{}
	if raw, ok := table["platform"]; ok {
		if err := json.Unmarshal(raw, &section); err != nil {
			return fmt.Errorf("%s: platform: %w", pricing.ConfigMapKey, err)
		}
	}
	section[route] = pricing.PlatformRoute{Project: doc.ID, NoPolicy: "deny"}
	if table["platform"], err = json.Marshal(section); err != nil {
		return err
	}
	prices, err := json.MarshalIndent(table, "", "  ")
	if err != nil {
		return err
	}
	if _, err := pricing.ParseKeys(prices, pricing.KeysName, profiles...); err != nil {
		return err
	}

	// The policy and the keys before the table, so the filter never reads a route before
	// its document.
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return err
	}
	if err := put(dir, pricing.PolicyKey(doc.ID), doc.Body, stdout); err != nil {
		return err
	}
	var fetchErr error
	if len(doc.Origins) > 0 {
		agents := map[string]*webbotauth.Directory{}
		if old, err := os.ReadFile(filepath.Join(dir, pricing.AgentsKey)); err == nil { //nolint:gosec // the operator's table directory
			_ = json.Unmarshal(old, &agents) // unreadable: replaced
		}
		var fetched map[string]*webbotauth.Directory
		fetched, fetchErr = controller.FetchOnce(context.Background(), doc.Origins, "x402-controller/"+buildinfo.Version)
		for o, d := range fetched {
			agents[o] = d
		}
		b, err := json.Marshal(agents)
		if err != nil {
			return err
		}
		if err := put(dir, pricing.AgentsKey, b, stdout); err != nil {
			return err
		}
	}
	if err := put(dir, pricing.ConfigMapKey, append(prices, '\n'), stdout); err != nil {
		return err
	}
	return fetchErr // the files are written; signatures for that origin do not verify yet
}

// put replaces one file atomically: the filter never reads half of it.
func put(dir, name string, content []byte, stdout io.Writer) error {
	tmp, err := os.CreateTemp(dir, "."+name+".*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }() // gone after the rename; cleans up after a failure
	if _, err := tmp.Write(content); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o644); err != nil { //nolint:gosec // the filter, another user in compose, reads it; a policy is not a secret
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), filepath.Join(dir, name)); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(stdout, "wrote %s (%d bytes)\n", filepath.Join(dir, name), len(content))
	return nil
}
