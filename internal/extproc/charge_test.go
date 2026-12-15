package extproc

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	extprocv3 "github.com/envoyproxy/go-control-plane/envoy/service/ext_proc/v3"
	"google.golang.org/protobuf/types/known/structpb"

	"github.com/amoghjay/x402_gateway/internal/chain"
	"github.com/amoghjay/x402_gateway/internal/paywall"
	"github.com/amoghjay/x402_gateway/internal/policy"
	"github.com/amoghjay/x402_gateway/internal/pricing"
	"github.com/amoghjay/x402_gateway/internal/x402"
)

// A platform charge rule against a TLS fake facilitator that the compiled options name: the
// 402 offers every option, and a payment is taken through the option's own facilitator.

const sellerAddr = "0x5aAeb6053F3E94C9b9A09f33669435E7Ef1BeAed" // three_options.json's pay_to

// chargeDoc is the test document with every option's facilitator pointed at url, and a field
// this filter does not know added to the first option's extra.
func chargeDoc(t *testing.T, url string) string {
	t.Helper()
	var doc map[string]any
	if err := json.Unmarshal([]byte(compiledDoc(t)), &doc); err != nil {
		t.Fatal(err)
	}
	for _, r := range doc["rules"].([]any) {
		act := r.(map[string]any)["action"].(map[string]any)
		accepts, _ := act["accepts"].([]any)
		for i, o := range accepts {
			o.(map[string]any)["facilitator"] = url
			if i == 0 {
				o.(map[string]any)["extra"].(map[string]any)["futureExtra"] = map[string]any{"kept": true}
			}
		}
	}
	b, _ := json.Marshal(doc)
	return string(b)
}

func setupCharge(t *testing.T, opts ...func(*Payments)) (*paid, *fakeFacilitator) {
	t.Helper()
	f := newFakeFacilitator()
	srv := httptest.NewTLSServer(f.handler())
	t.Cleanup(srv.Close)
	p, err := pricing.Parse([]byte(`{"schemaVersion":1,"routes":{},"platform":{"httproute/shop/metered":{"project":"`+platformProject+`","noPolicy":"deny"}}}`), chain.BaseSepolia)
	if err != nil {
		t.Fatal(err)
	}
	p.LoadPolicies(map[string]string{pricing.PolicyKey(platformProject): chargeDoc(t, srv.URL)}, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	store := pricing.NewStore()
	store.Set(p)
	pd := setupWith(t, 5000, 0, store, func(pay *Payments, node *chain.RPC) {
		pay.RPCs = map[string]*chain.RPC{chain.BaseSepolia.Network(): node}
		pay.FacilitatorHTTP = srv.Client() // trusts the test server's certificate
		pay.ConfirmWait = 300 * time.Millisecond
		for _, o := range opts {
			o(pay)
		}
	})
	return pd, f
}

// chargeRequest sends a request for the paid rule, with a payment when hdr is set.
func (p *paid) chargeRequest(hdr string) (extprocv3.ExternalProcessor_ProcessClient, *extprocv3.ProcessingResponse) {
	p.t.Helper()
	kv := []string{":path", "/anything/platform/paid/42"}
	if hdr != "" {
		kv = append(kv, "payment-signature", hdr)
	}
	req := requestHeaders(platformRoute, kv...)
	req.Attributes[attributesKey].Fields[sourceAddressAttr] = structpb.NewStringValue("203.0.113.5:4711")
	stream := open(p.t, p.conn)
	return stream, roundTrip(p.t, stream, req)
}

// offered decodes a 402's PAYMENT-REQUIRED header, and its accepts as raw JSON.
func offered(t *testing.T, resp *extprocv3.ProcessingResponse) (x402.PaymentRequired, []map[string]any) {
	t.Helper()
	ir := resp.GetImmediateResponse()
	if ir == nil || ir.GetStatus().GetCode() != 402 {
		t.Fatalf("want a 402, got %v", resp)
	}
	h := immediateHeaders(t, ir)
	pr, err := x402.DecodePaymentRequired(h["payment-required"])
	if err != nil {
		t.Fatal(err)
	}
	var raw struct {
		Accepts []map[string]any `json:"accepts"`
	}
	if err := x402.DecodeHeader(h["payment-required"], &raw); err != nil {
		t.Fatal(err)
	}
	return pr, raw.Accepts
}

// signFor signs, as a buyer does, for the 402's i-th option.
func (p *paid) signFor(terms x402.Requirements) string {
	p.t.Helper()
	pp, err := p.w.Sign(terms, &x402.Resource{URL: "http://34.173.224.114/anything/platform/paid/42"}, time.Now(), time.Minute)
	if err != nil {
		p.t.Fatal(err)
	}
	hdr, err := pp.Encode()
	if err != nil {
		p.t.Fatal(err)
	}
	return hdr
}

func TestChargeOffersEveryOption(t *testing.T) {
	p, _ := setupCharge(t)
	_, resp := p.chargeRequest("")
	pr, raw := offered(t, resp)
	if len(pr.Accepts) != 3 {
		t.Fatalf("offered %d options, want all 3", len(pr.Accepts))
	}
	want := []struct{ network, asset, method string }{
		{"eip155:84532", "0x036CbD53842c5426634e7929541eC2318f3dCF7e", "eip3009"}, // USDC on Base Sepolia
		{"eip155:99999", "0x1111111111111111111111111111111111111111", "eip3009"}, // a network with no profile
		{"eip155:84532", "0x2222222222222222222222222222222222222222", "permit2"}, // not the network's token
	}
	for i, w := range want {
		a := pr.Accepts[i]
		if a.Network != w.network || a.Asset != w.asset || a.TransferMethod() != w.method || a.Amount != "1000" ||
			a.PayTo != sellerAddr || a.MaxTimeoutSeconds != 60 || a.Scheme != "exact" {
			t.Errorf("option %d = %+v", i, a)
		}
	}
	// extra exactly as the document wrote it, including a field this filter does not model.
	wantExtra := []string{
		`{"assetTransferMethod":"eip3009","futureExtra":{"kept":true},"name":"USDC","version":"2"}`,
		`{"assetTransferMethod":"eip3009","name":"Other USD","version":"1"}`,
		`{"assetTransferMethod":"permit2","name":"Third USD","version":"1"}`,
	}
	for i, want := range wantExtra {
		if got, _ := json.Marshal(raw[i]["extra"]); string(got) != want {
			t.Errorf("option %d's extra = %s, want %s", i, got, want)
		}
	}
	if pr.Resource.Description != "One paid item through the Envoy gate" {
		t.Errorf("description %q", pr.Resource.Description)
	}
	// The error line leads with the first option and says there are more.
	if pr.Error != "Payment required: 0.001 USDC on Base Sepolia. Pay with any x402 v2 client (exact, EIP-3009). (3 payment options; see the response body)" {
		t.Errorf("error line %q", pr.Error)
	}
	// The body describes the two tokens this build has no profile for by the option's own word.
	var body struct {
		Extensions map[string]struct {
			Info paywall.HowToPay `json:"info"`
		} `json:"extensions"`
	}
	if err := json.Unmarshal(resp.GetImmediateResponse().GetBody(), &body); err != nil {
		t.Fatal(err)
	}
	opts := body.Extensions[paywall.HowToPayExtension].Info.Options
	if len(opts) != 3 || opts[0].Asset != "USDC" || opts[0].Network != "Base Sepolia" ||
		opts[1].Asset != "tokens" || opts[1].Network != "eip155:99999" || opts[2].Asset != "tokens" || opts[2].Method != "permit2" {
		t.Errorf("body options %+v", opts)
	}
	p.decided(PaymentRequired)
}

// A buyer reads the 402, signs the first option, and is served once the option's
// facilitator settles. That facilitator gets the offered terms, extra passed through.
func TestChargePaidThroughTheOptionsFacilitator(t *testing.T) {
	p, f := setupCharge(t, func(pay *Payments) { pay.FacilitatorVerify = true })
	_, resp := p.chargeRequest("")
	pr, _ := offered(t, resp)

	hdr := p.signFor(pr.Accepts[0])
	stream, resp := p.chargeRequest(hdr)
	if resp.GetRequestHeaders() == nil {
		t.Fatalf("request phase: %v (logs %s)", resp, p.logs)
	}
	if f.verifyCalls.Load() != 1 {
		t.Errorf("/verify called %d times on the option's facilitator, want 1", f.verifyCalls.Load())
	}
	resp = p.respond(stream, "200")
	set, _ := mutations(t, resp.GetResponseHeaders().GetResponse())
	receipt, err := x402.DecodeSettleResponse(set["payment-response"])
	if err != nil || !receipt.Success || receipt.Transaction != "0xfeed" {
		t.Fatalf("receipt %+v, %v (response %v)", receipt, err, resp)
	}
	if f.calls.Load() != 1 {
		t.Fatalf("/settle called %d times on the option's facilitator", f.calls.Load())
	}
	body := f.last.Load().(string)
	for _, want := range []string{`"payTo":"` + sellerAddr + `"`, `"maxTimeoutSeconds":60`, `"futureExtra":{"kept":true}`} {
		if !strings.Contains(body, want) {
			t.Errorf("settle request lacks %s: %s", want, body)
		}
	}
	if p.inflight() != "" {
		t.Error("in-flight amount not released after settling")
	}
	p.decided(Settled)
	// Taken by this filter itself (the Sync path), not handed to the facilitator unchecked.
	if logs := p.logs.String(); strings.Contains(logs, `"via":"facilitator"`) {
		t.Errorf("the known EIP-3009 option went down the facilitator-only path:\n%s", logs)
	}

	// The same payment again: its nonce is claimed, so a 402, and nothing is settled.
	_, resp = p.chargeRequest(hdr)
	if got, _ := offered(t, resp); !strings.HasPrefix(got.Error, ReasonReplay) {
		t.Errorf("replay: error %q", got.Error)
	}
	if f.calls.Load() != 1 {
		t.Errorf("/settle called %d times after a replay", f.calls.Load())
	}
}

// The EIP-3009 option on a network this filter has no profile for: nothing is checked here
// (no domain, no balance), so its facilitator decides, as for Permit2.
func TestChargeUnknownNetworkGoesThroughItsFacilitator(t *testing.T) {
	p, f := setupCharge(t)
	_, resp := p.chargeRequest("")
	pr, _ := offered(t, resp)
	terms := pr.Accepts[1]
	// A wallet on that network, as the buyer's client knows it: the option's own domain.
	elsewhere := chain.Profile{Name: "othernet", ChainID: 99999, Token: chain.Token{Address: terms.Asset, Name: terms.Extra.Name, Version: terms.Extra.Version, Decimals: 6}}

	stream, resp := p.chargeRequest(p.sign(elsewhere, terms))
	if resp.GetRequestHeaders() == nil {
		t.Fatalf("request phase: %v (logs %s)", resp, p.logs)
	}
	if f.verifyCalls.Load() != 1 || f.calls.Load() != 0 {
		t.Fatalf("verify %d, settle %d before the backend answered", f.verifyCalls.Load(), f.calls.Load())
	}
	if p.inflight() != "" {
		t.Error("reserved against a balance this filter cannot read")
	}
	resp = p.respond(stream, "200")
	set, _ := mutations(t, resp.GetResponseHeaders().GetResponse())
	if receipt, err := x402.DecodeSettleResponse(set["payment-response"]); err != nil || !receipt.Success || f.calls.Load() != 1 {
		t.Fatalf("receipt %+v, %v; settle calls %d", receipt, err, f.calls.Load())
	}
	if body := f.last.Load().(string); !strings.Contains(body, `"network":"eip155:99999"`) || !strings.Contains(body, `"name":"Other USD"`) {
		t.Errorf("settle request: %s", body)
	}
	if logs := p.logs.String(); !strings.Contains(logs, `"via":"facilitator"`) {
		t.Errorf("not the facilitator-only path:\n%s", logs)
	}
	p.decided(Settled)
}

// A Permit2 payment, as a client builds it for the third option. The signature is not
// checked here: on this path only the facilitator checks it.
func permit2Payment(t *testing.T, terms x402.Requirements, from, nonce, deadline string) string {
	t.Helper()
	body := `{"signature":"0x` + strings.Repeat("ab", 65) + `","permit2Authorization":{"permitted":{"token":"` + terms.Asset +
		`","amount":"1000"},"from":"` + from + `","spender":"0x4020615294c913F045dc10f0a5cdEbd86c280001","nonce":"` + nonce +
		`","deadline":"` + deadline + `","witness":{"to":"` + terms.PayTo + `","validAfter":"0","extra":"0x"}}}`
	hdr, err := x402.PaymentPayload{X402Version: x402.Version, Accepted: terms, Payload: json.RawMessage(body)}.Encode()
	if err != nil {
		t.Fatal(err)
	}
	return hdr
}

const permit2Payer = "0x857b06519E91e3A54538791bDbb0E22373e36b66"

func future() string { return strconv.FormatInt(time.Now().Add(time.Minute).Unix(), 10) }

// The Permit2 option goes through its facilitator: /verify on the request, the response held
// while it settles, the receipt on release. A re-encoded copy of the same payment is a replay.
func TestChargeFacilitatorOnlyPath(t *testing.T) {
	p, f := setupCharge(t)
	_, resp := p.chargeRequest("")
	pr, _ := offered(t, resp)
	terms := pr.Accepts[2]

	stream, resp := p.chargeRequest(permit2Payment(t, terms, permit2Payer, "255", future()))
	if resp.GetRequestHeaders() == nil {
		t.Fatalf("request phase: %v (logs %s)", resp, p.logs)
	}
	if f.verifyCalls.Load() != 1 || f.calls.Load() != 0 {
		t.Fatalf("verify %d, settle %d before the backend answered", f.verifyCalls.Load(), f.calls.Load())
	}
	set, removed := mutations(t, resp.GetRequestHeaders().GetResponse())
	if !strings.EqualFold(set[HeaderPayer], permit2Payer) || len(set[HeaderPaymentID]) != 64 || !slices.Contains(removed, "payment-signature") {
		t.Errorf("request mutations: set %v, removed %v", set, removed)
	}

	resp = p.respond(stream, "200")
	set, _ = mutations(t, resp.GetResponseHeaders().GetResponse())
	receipt, err := x402.DecodeSettleResponse(set["payment-response"])
	if err != nil || !receipt.Success || receipt.Transaction != "0xfeed" || receipt.Network != "eip155:84532" {
		t.Fatalf("receipt %+v, %v (response %v)", receipt, err, resp)
	}
	if body := f.last.Load().(string); !strings.Contains(body, `"assetTransferMethod":"permit2"`) || !strings.Contains(body, `"permit2Authorization"`) {
		t.Errorf("settle request: %s", body)
	}
	p.decided(Settled)

	// The same payment, re-encoded (hex nonce, payer in upper case): refused before the
	// facilitator is asked.
	_, resp = p.chargeRequest(permit2Payment(t, terms, strings.ToUpper(permit2Payer[2:]), "0xff", future()))
	if got, _ := offered(t, resp); !strings.HasPrefix(got.Error, x402.ReasonInvalidPayload) && !strings.HasPrefix(got.Error, ReasonReplay) {
		t.Errorf("re-encoded copy: error %q", got.Error)
	}
	_, resp = p.chargeRequest(permit2Payment(t, terms, "0x"+strings.ToUpper(permit2Payer[2:]), "0xff", future()))
	if got, _ := offered(t, resp); !strings.HasPrefix(got.Error, ReasonReplay) {
		t.Errorf("re-encoded copy: error %q", got.Error)
	}
	if f.verifyCalls.Load() != 1 || f.calls.Load() != 1 {
		t.Errorf("a replay reached the facilitator: verify %d, settle %d", f.verifyCalls.Load(), f.calls.Load())
	}
}

func TestChargeFacilitatorOnlyRefusals(t *testing.T) {
	p, f := setupCharge(t)
	_, resp := p.chargeRequest("")
	pr, _ := offered(t, resp)
	terms := pr.Accepts[2]

	// /verify says no: a 402 with its reason, nothing settled.
	f.verifyStatus.Store(400)
	f.verifyBody.Store(`{"isValid":false,"invalidReason":"permit2_allowance_required"}`)
	_, resp = p.chargeRequest(permit2Payment(t, terms, permit2Payer, "1", future()))
	if got, _ := offered(t, resp); !strings.HasPrefix(got.Error, "permit2_allowance_required") || len(got.Accepts) != 3 {
		t.Errorf("verify refused: error %q", got.Error)
	}
	f.verifyStatus.Store(0)
	f.verifyBody.Store(`{"isValid":true}`)

	// No payer or nonce to claim on: refused without asking anyone.
	n := f.verifyCalls.Load()
	hdr, _ := x402.PaymentPayload{X402Version: x402.Version, Accepted: terms, Payload: json.RawMessage(`{"signature":"0x00"}`)}.Encode()
	_, resp = p.chargeRequest(hdr)
	if got, _ := offered(t, resp); !strings.HasPrefix(got.Error, x402.ReasonInvalidPayload) {
		t.Errorf("unidentifiable: error %q", got.Error)
	}
	// Expired, valid for longer than the offer's window, or silent about when it expires:
	// the claim could not outlive such a signature, so nothing is claimed for it.
	claims := func() (n int) {
		for _, k := range p.redis.Keys() {
			if strings.HasPrefix(k, "claim:") {
				n++
			}
		}
		return n
	}
	before := claims()
	for name, deadline := range map[string]string{
		"expired":     "1700000000",
		"a month":     strconv.FormatInt(time.Now().Add(30*24*time.Hour).Unix(), 10),
		"no deadline": "",
		"hex":         "0x7fffffff",
	} {
		_, resp = p.chargeRequest(permit2Payment(t, terms, permit2Payer, "2", deadline))
		if got, _ := offered(t, resp); !strings.HasPrefix(got.Error, x402.ReasonInvalidPayload) {
			t.Errorf("%s: error %q", name, got.Error)
		}
	}
	// A decoy member that another JSON reader would ignore must not make a new payment of
	// one already used ("255" above): the payload is refused, not given a new identity.
	_, resp = p.chargeRequest(permit2Payment(t, terms, permit2Payer, `255","Nonce":"77`, future()))
	if got, _ := offered(t, resp); !strings.HasPrefix(got.Error, x402.ReasonInvalidPayload) {
		t.Errorf("decoy nonce: error %q", got.Error)
	}
	if after := claims(); after != before {
		t.Errorf("claims in Redis went from %d to %d for payments refused at the door", before, after)
	}
	if f.verifyCalls.Load() != n {
		t.Error("the facilitator was asked about a payment refused at the door")
	}

	// The backend fails: nothing settled.
	stream, _ := p.chargeRequest(permit2Payment(t, terms, permit2Payer, "3", future()))
	if resp := p.respond(stream, "502"); resp.GetResponseHeaders() == nil || f.calls.Load() != 0 {
		t.Errorf("unserved: %v, settle calls %d", resp, f.calls.Load())
	}

	// Settle refused: a 402 in place of the response, every option offered.
	f.answer(400, `{"success":false,"errorReason":"insufficient_funds","transaction":"","network":"eip155:84532"}`)
	stream, _ = p.chargeRequest(permit2Payment(t, terms, permit2Payer, "4", future()))
	if got, _ := offered(t, p.respond(stream, "200")); !strings.HasPrefix(got.Error, "insufficient_funds") || len(got.Accepts) != 3 {
		t.Errorf("settle refused: error %q", got.Error)
	}

	// Settle unclear: withheld with a 503.
	f.answer(500, `oops`)
	stream, _ = p.chargeRequest(permit2Payment(t, terms, permit2Payer, "5", future()))
	resp = p.respond(stream, "200")
	if ir := resp.GetImmediateResponse(); ir == nil || ir.GetStatus().GetCode() != 503 || !strings.Contains(string(ir.GetBody()), ReasonSettlementUnknown) {
		t.Errorf("settle unclear: %v", resp)
	}
	p.decided(SettlementUnknown)
}

// /verify moves no money, so a payment it did not accept is unspent: its claim is released,
// and a resend gets the real answer, not payment_already_used. A payment let through keeps
// its claim.
func TestChargeFacilitatorOnlyReleasesUnverifiedClaims(t *testing.T) {
	p, f := setupCharge(t)
	_, resp := p.chargeRequest("")
	pr, _ := offered(t, resp)
	terms := pr.Accepts[2]

	// Refused: the same payment again is refused for the same reason, by the facilitator.
	f.verifyStatus.Store(400)
	f.verifyBody.Store(`{"isValid":false,"invalidReason":"permit2_allowance_required"}`)
	refused := permit2Payment(t, terms, permit2Payer, "10", future())
	for i := range 2 {
		_, resp = p.chargeRequest(refused)
		if got, _ := offered(t, resp); !strings.HasPrefix(got.Error, "permit2_allowance_required") {
			t.Errorf("verify refused, attempt %d: error %q", i+1, got.Error)
		}
	}
	if f.verifyCalls.Load() != 2 {
		t.Errorf("/verify called %d times, want 2: the resend was not checked", f.verifyCalls.Load())
	}

	// No answer: a 503, and the retry it asks for is checked and accepted.
	f.verifyStatus.Store(503)
	f.verifyBody.Store(`busy`)
	unanswered := permit2Payment(t, terms, permit2Payer, "11", future())
	_, resp = p.chargeRequest(unanswered)
	if ir := resp.GetImmediateResponse(); ir == nil || ir.GetStatus().GetCode() != 503 {
		t.Fatalf("verify unanswered: %v", resp)
	}
	f.verifyStatus.Store(0)
	f.verifyBody.Store(`{"isValid":true}`)
	stream, resp := p.chargeRequest(unanswered)
	if resp.GetRequestHeaders() == nil {
		t.Fatalf("retry after a 503: %v (logs %s)", resp, p.logs)
	}

	// Let through: the claim stays, so the same payment is a replay, not asked about again.
	n := f.verifyCalls.Load()
	_, resp = p.chargeRequest(unanswered)
	if got, _ := offered(t, resp); !strings.HasPrefix(got.Error, ReasonReplay) {
		t.Errorf("resend of an accepted payment: error %q", got.Error)
	}
	if f.verifyCalls.Load() != n {
		t.Error("a replay reached the facilitator")
	}
	p.respond(stream, "200")
	p.decided(Settled)

	// The request's path survives the path's own log key.
	if logs := p.logs.String(); !strings.Contains(logs, `"via":"facilitator"`) || strings.Contains(logs, `"path":"facilitator"`) {
		t.Errorf("log keys:\n%s", logs)
	}
}

// A payment for terms that were never offered.
func TestChargeAcceptedMatchesNoOption(t *testing.T) {
	p, _ := setupCharge(t)
	_, resp := p.chargeRequest("")
	pr, _ := offered(t, resp)
	terms := pr.Accepts[0]
	terms.Amount = "999"
	_, resp = p.chargeRequest(p.signFor(terms))
	got, _ := offered(t, resp)
	if !strings.HasPrefix(got.Error, x402.ReasonInvalidRequirements) {
		t.Errorf("error %q", got.Error)
	}
	if p.inflight() != "" {
		t.Error("reserved for an unmatched payment")
	}
}

// A refused settle withholds the response with a 402 that still offers every option.
func TestChargeRefusedSettleOffersEveryOptionAgain(t *testing.T) {
	p, f := setupCharge(t)
	f.answer(400, `{"success":false,"errorReason":"insufficient_funds","transaction":"","network":"eip155:84532"}`)
	_, resp := p.chargeRequest("")
	pr, _ := offered(t, resp)
	stream, _ := p.chargeRequest(p.signFor(pr.Accepts[0]))
	got, _ := offered(t, p.respond(stream, "200"))
	if len(got.Accepts) != 3 || !strings.HasPrefix(got.Error, "insufficient_funds") {
		t.Errorf("withheld 402: error %q, %d options", got.Error, len(got.Accepts))
	}
	p.decided(SettleRefused)
}

// One token offered by two methods: a payment is matched by its method too, so it never runs
// the other method's checks.
func TestMatchOfferComparesTheTransferMethod(t *testing.T) {
	terms := func(method string) x402.Requirements {
		return x402.Requirements{Scheme: "exact", Network: "eip155:84532", Amount: "1000", Asset: sellerAddr, PayTo: sellerAddr,
			Extra: &x402.ExactExtra{AssetTransferMethod: method}}
	}
	offers := []offer{{req: terms(x402.TransferEIP3009), why: "first"}, {req: terms(x402.TransferPermit2), why: "second"}}
	if o, ok := matchOffer(offers, terms(x402.TransferPermit2)); !ok || o.why != "second" {
		t.Errorf("a Permit2 payment matched %q, %v", o.why, ok)
	}
	if o, ok := matchOffer(offers, terms(x402.TransferEIP3009)); !ok || o.why != "first" {
		t.Errorf("an EIP-3009 payment matched %q, %v", o.why, ok)
	}
	if _, ok := matchOffer(offers[:1], terms(x402.TransferPermit2)); ok {
		t.Error("a Permit2 payment matched an EIP-3009-only offer")
	}
}

// A compiled option's decimals are the document's word: nonsense must not crash the 402.
func TestHelpEntrySurvivesBadDecimals(t *testing.T) {
	req := x402.Requirements{Scheme: "exact", Network: "eip155:1", Amount: "1000", Asset: sellerAddr, PayTo: sellerAddr}
	for _, decimals := range []int{-1, 2_000_000_000} {
		d := policy.Decision{Accepts: []policy.Option{{Decimals: decimals}}}
		e := helpEntry("httproute/demo/x", d, []offer{{req: req}})
		if got := e.Network.Token.Decimals; got < 0 || got > maxTokenDecimals {
			t.Errorf("decimals %d kept as %d", decimals, got)
		}
		_ = e.Network.Token.Format(e.Price) // must not panic
	}
}

// extra reaches the buyer byte for byte, so an integer past 2^53 keeps its digits.
func TestExtraAsWrittenKeepsLargeIntegers(t *testing.T) {
	var o policy.Option
	if err := json.Unmarshal([]byte(`{"scheme":"exact","extra":{"name":"T","maxAmount":12345678901234567890}}`), &o); err != nil {
		t.Fatal(err)
	}
	if got := extraAsWritten(o); !strings.Contains(got, "12345678901234567890") {
		t.Errorf("extra = %s", got)
	}
}
