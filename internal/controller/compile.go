package controller

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/amoghjay/x402_gateway/api/v1alpha1"
	"github.com/amoghjay/x402_gateway/internal/chain"
	"github.com/amoghjay/x402_gateway/internal/evm"
	compiled "github.com/amoghjay/x402_gateway/internal/policy"
	"github.com/amoghjay/x402_gateway/internal/pricing"
	"github.com/amoghjay/x402_gateway/internal/webbotauth"
	"github.com/amoghjay/x402_gateway/internal/x402"
)

// A rules policy (spec.rules) is compiled into a policy document: the format
// internal/policy reads and the filter enforces. The controller writes the document beside
// the price table, under pricing.PolicyKey(document id), and lists the route in the table's
// policy section; the filter picks both up through its watch.
//
// What the document's identifiers are, and why:
//
//   - The document id is the PaymentPolicy's UID. Two policies never share one, a policy
//     deleted and created again gets a new one, and the filter requires a UUID.
//   - The version is metadata.generation, which the API server raises on every spec change,
//     so the filter's rule (never load an older version than the one in force) holds.
//   - A rule's uid is a UUID derived from the policy's UID and the rule's name (RFC 4122
//     version 5). The rule's counters in Redis are keyed by it: it is the same on every
//     reconcile and in every replica, differs between policies that reuse a rule name, and
//     does not change when rules are reordered. Renaming a rule starts its counts from zero.
//
// Nothing in the output depends on the time or on map order, so compiling an unchanged
// policy gives the same bytes and the ConfigMap is not rewritten.

// Compiled is a rules policy's document.
type Compiled struct {
	ID      string           // the document id: the policy's UID, lower case
	Body    []byte           // the document, as written to the ConfigMap or a file
	Policy  *compiled.Policy // Body, parsed as the filter parses it
	Origins []string         // the signature-agent origins the rules name, in rule order
}

// Limits the schema states too. They are checked again here because a policy compiled from
// a file (x402-controller compile) never met the schema.
const (
	maxRules      = 64
	maxWindow     = 31 * 24 * time.Hour
	denyStatus    = 403
	denyCode      = "denied"
	maxDenyCodeLn = 64
)

var (
	ruleName   = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	denyCodeRe = regexp.MustCompile(`^[a-z0-9_]+$`)
	headerName = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
)

// The document as written. internal/policy's own types are for reading (they keep parsed
// forms beside the text), so the output has its own, with exactly the fields this compiler
// sets.
type (
	outDoc struct {
		Schema    string      `json:"schema"`
		Version   uint64      `json:"version"`
		ProjectID string      `json:"project_id"` // the format's name for the document id
		Defaults  outDefaults `json:"defaults"`
		Rules     []outRule   `json:"rules"`
	}
	outDefaults struct {
		Unmatched string            `json:"unmatched"`
		Failure   map[string]string `json:"failure"`
		ClientIP  any               `json:"client_ip"`
		Headers   map[string]bool   `json:"headers"`
	}
	outRule struct {
		UID       string    `json:"uid"`
		ID        string    `json:"id"`
		Match     outMatch  `json:"match"`
		RateLimit *outLimit `json:"rate_limit,omitempty"`
		FreeQuota *outLimit `json:"free_quota,omitempty"`
		Action    outAction `json:"action"`
	}
	outMatch struct {
		Endpoint outEndpoint `json:"endpoint"`
		IPIn     []string    `json:"ip_in,omitempty"`
		Agent    *outAgent   `json:"agent,omitempty"`
	}
	outEndpoint struct {
		Methods []string `json:"methods,omitempty"`
		Path    string   `json:"path"`
	}
	outAgent struct {
		SignatureAgent []string `json:"signature_agent"`
	}
	outLimit struct {
		Key     string `json:"key"`
		Quota   uint64 `json:"quota"`
		WindowS uint64 `json:"window_s"`
	}
	outAction struct {
		Type        string      `json:"type"`
		Status      int         `json:"status,omitempty"`
		Code        string      `json:"code,omitempty"`
		Price       string      `json:"price,omitempty"`
		Description string      `json:"description,omitempty"`
		Accepts     []outOption `json:"accepts,omitempty"`
	}
	outOption struct {
		Scheme      string          `json:"scheme"`
		Network     string          `json:"network"`
		Asset       string          `json:"asset"`
		Decimals    int             `json:"decimals"`
		Amount      string          `json:"amount"`
		PayTo       string          `json:"pay_to"`
		Facilitator string          `json:"facilitator"`
		Extra       x402.ExactExtra `json:"extra"`
	}
)

// Compile turns a rules policy into its document. networks lists the networks a policy may
// charge on. Any problem refuses the whole policy: a rule left out would change what every
// later rule means. The result has passed policy.Parse, the filter's own reader.
func Compile(pp *v1alpha1.PaymentPolicy, networks []chain.Profile) (*Compiled, error) {
	spec := &pp.Spec
	id, err := uuid.Parse(string(pp.UID))
	if err != nil || len(pp.UID) != 36 {
		return nil, fmt.Errorf("metadata.uid %q is not a UUID", pp.UID)
	}
	if pp.Generation < 1 {
		return nil, errors.New("metadata.generation must be at least 1")
	}
	profile, err := chargeNetwork(spec.Network, networks)
	if err != nil {
		return nil, err
	}
	payTo, err := evm.ParseAddress(spec.PayTo)
	if err != nil {
		return nil, fmt.Errorf("payTo: %w", err)
	}
	if payTo == (evm.Address{}) {
		return nil, errors.New("payTo is the zero address")
	}
	switch {
	case spec.Price != "":
		return nil, errors.New("price is set with rules: each charging rule has its own")
	case spec.CaptureMode != "" && spec.CaptureMode != pricing.CaptureSync:
		return nil, fmt.Errorf("captureMode %q: a rules policy always settles before releasing the response (Sync)", spec.CaptureMode)
	case spec.FailureMode != "" && spec.FailureMode != pricing.FailureClosed:
		return nil, fmt.Errorf("failureMode %q: only %q is built", spec.FailureMode, pricing.FailureClosed)
	case spec.AssetTransferMethod != "" && spec.AssetTransferMethod != x402.TransferEIP3009:
		return nil, fmt.Errorf("assetTransferMethod %q: only %q is built", spec.AssetTransferMethod, x402.TransferEIP3009)
	case len(spec.Rules) == 0:
		return nil, errors.New("rules is empty")
	case len(spec.Rules) > maxRules:
		return nil, fmt.Errorf("%d rules: at most %d", len(spec.Rules), maxRules)
	}

	doc := outDoc{
		Schema:    compiled.SchemaV1,
		Version:   uint64(pp.Generation), //nolint:gosec // checked positive above
		ProjectID: id.String(),
		Defaults: outDefaults{
			// failureMode Closed, the only one built: a count that cannot be read is over its
			// limit, so a rate limit refuses and a free quota charges while Redis is down.
			Failure:  map[string]string{"counter_error": compiled.CounterOver},
			ClientIP: "remote_addr",
			Headers:  map[string]bool{"ratelimit": true, "retry_after": true},
		},
	}
	switch spec.Unmatched {
	case "", "Deny":
		doc.Defaults.Unmatched = compiled.Deny
	case "Allow":
		doc.Defaults.Unmatched = compiled.Allow
	default:
		return nil, fmt.Errorf("unmatched %q: want Allow or Deny", spec.Unmatched)
	}
	if c := spec.ClientIP; c != nil {
		if !headerName.MatchString(c.Header) {
			return nil, fmt.Errorf("clientIP.header %q: want a header name", c.Header)
		}
		doc.Defaults.ClientIP = map[string]string{"header": strings.ToLower(c.Header)}
	}

	out := &Compiled{ID: doc.ProjectID}
	names, origins := map[string]bool{}, map[string]bool{}
	for i := range spec.Rules {
		r := &spec.Rules[i]
		if !ruleName.MatchString(r.Name) {
			return nil, fmt.Errorf("rules[%d]: name %q: want 1 to 63 of a-z 0-9 -, starting and ending with a letter or digit", i, r.Name)
		}
		if names[r.Name] {
			return nil, fmt.Errorf("rules[%d]: name %q appears twice", i, r.Name)
		}
		names[r.Name] = true
		rule, err := compileRule(r, id, profile, payTo.String())
		if err != nil {
			return nil, fmt.Errorf("rules[%d] (%s): %w", i, r.Name, err)
		}
		for _, o := range r.Match.SignatureAgents {
			if !origins[o] {
				origins[o] = true
				out.Origins = append(out.Origins, o)
			}
		}
		doc.Rules = append(doc.Rules, rule)
	}
	if len(out.Origins) > pricing.MaxSignatureOrigins {
		return nil, fmt.Errorf("the rules name %d signature agents: at most %d in one policy", len(out.Origins), pricing.MaxSignatureOrigins)
	}

	body, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return nil, err
	}
	out.Body = append(body, '\n')
	if out.Policy, err = compiled.Parse(out.Body); err != nil {
		return nil, err
	}
	return out, nil
}

// chargeNetwork is the profile of a network name, if the controller may charge on it.
func chargeNetwork(name string, networks []chain.Profile) (chain.Profile, error) {
	for _, p := range networks {
		if p.Name == name {
			return p, nil
		}
	}
	return chain.Profile{}, fmt.Errorf("network %q is not one this controller charges on", name)
}

func compileRule(r *v1alpha1.Rule, policyID uuid.UUID, profile chain.Profile, payTo string) (outRule, error) {
	rule := outRule{
		UID:   uuid.NewSHA1(policyID, []byte(r.Name)).String(),
		ID:    r.Name,
		Match: outMatch{Endpoint: outEndpoint{Methods: r.Match.Methods, Path: r.Match.Path}, IPIn: r.Match.IPIn},
	}
	if len(r.Match.SignatureAgents) > 0 {
		for _, o := range r.Match.SignatureAgents {
			// The filter compares a rule's origin as written with the origin a signature
			// verified for, which is always in this form. Any other spelling never matches.
			if n, err := webbotauth.Origin(webbotauth.Item{Value: o}); err != nil || n != o {
				return outRule{}, fmt.Errorf("match.signatureAgents: %q is not a plain https origin in lower case (no path, no default port)", o)
			}
		}
		rule.Match.Agent = &outAgent{SignatureAgent: r.Match.SignatureAgents}
	}
	var err error
	if rule.RateLimit, err = compileLimit(r.RateLimit); err != nil {
		return outRule{}, fmt.Errorf("rateLimit: %w", err)
	}
	if rule.FreeQuota, err = compileLimit(r.FreeQuota); err != nil {
		return outRule{}, fmt.Errorf("freeQuota: %w", err)
	}

	if r.Action != "Deny" && r.Deny != nil {
		return outRule{}, errors.New("deny applies only when action is Deny")
	}
	if r.Action != "Charge" && (r.Price != "" || r.Description != "") {
		return outRule{}, errors.New("price and description apply only when action is Charge")
	}
	switch r.Action {
	case "Allow":
		rule.Action = outAction{Type: compiled.ActionAllow}
	case "Deny":
		rule.Action = outAction{Type: compiled.ActionDeny, Status: denyStatus, Code: denyCode}
		if d := r.Deny; d != nil {
			if d.Status != 0 {
				rule.Action.Status = int(d.Status)
			}
			if d.Code != "" {
				rule.Action.Code = d.Code
			}
		}
		if s := rule.Action.Status; s < 400 || s > 599 {
			return outRule{}, fmt.Errorf("deny.status %d: want 400 to 599", s)
		}
		if c := rule.Action.Code; len(c) > maxDenyCodeLn || !denyCodeRe.MatchString(c) {
			return outRule{}, fmt.Errorf("deny.code %q: want 1 to %d of a-z 0-9 _", c, maxDenyCodeLn)
		}
	case "Charge":
		// "price" is atomic units, so "0.001" is a unit mistake, not a small price.
		price, err := evm.ParseUint256(r.Price)
		if err != nil || price.Sign() == 0 {
			return outRule{}, fmt.Errorf("price %q: want a positive integer of atomic units (\"1000\" = 0.001 %s)", r.Price, profile.Token.Symbol)
		}
		if price.Cmp(pricing.MaxPrice) > 0 {
			return outRule{}, fmt.Errorf("price %q: above %s (2^53 - 1), the limit of exact arithmetic in the filter's Redis scripts", r.Price, pricing.MaxPrice)
		}
		if len(r.Description) > 256 {
			return outRule{}, errors.New("description is longer than 256 bytes")
		}
		rule.Action = outAction{
			Type:        compiled.ActionCharge,
			Price:       profile.Token.Format(price), // for people: "0.001"
			Description: r.Description,
			Accepts: []outOption{{
				Scheme:      compiled.SchemeExact,
				Network:     profile.Network(),
				Asset:       profile.Token.Address,
				Decimals:    profile.Token.Decimals,
				Amount:      price.String(),
				PayTo:       payTo,
				Facilitator: profile.Facilitator,
				Extra:       x402.ExactExtra{AssetTransferMethod: x402.TransferEIP3009, Name: profile.Token.Name, Version: profile.Token.Version},
			}},
		}
	default:
		return outRule{}, fmt.Errorf("action %q: want Allow, Deny or Charge", r.Action)
	}
	return rule, nil
}

// compileLimit reads a rate limit or free quota; nil for nil.
func compileLimit(l *v1alpha1.RuleLimit) (*outLimit, error) {
	if l == nil {
		return nil, nil
	}
	var key string
	switch l.Key {
	case "IP":
		key = compiled.KeyIP
	case "Global":
		key = compiled.KeyGlobal
	case "Agent":
		key = compiled.KeyAgent
	default:
		return nil, fmt.Errorf("key %q: want IP, Global or Agent", l.Key)
	}
	if l.Quota < 1 {
		return nil, fmt.Errorf("quota %d: want at least 1", l.Quota)
	}
	w, err := time.ParseDuration(l.Window)
	if err != nil {
		return nil, fmt.Errorf("window %q: want a duration such as 30s, 1m or 1h", l.Window)
	}
	if w < time.Second || w > maxWindow || w%time.Second != 0 {
		return nil, fmt.Errorf("window %q: want whole seconds, from 1s to %s", l.Window, maxWindow)
	}
	return &outLimit{Key: key, Quota: uint64(l.Quota), WindowS: uint64(w / time.Second)}, nil
}
