package extproc

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/amoghjay/x402_gateway/internal/balance"
	"github.com/amoghjay/x402_gateway/internal/buyer"
	"github.com/amoghjay/x402_gateway/internal/chain"
	"github.com/amoghjay/x402_gateway/internal/pricing"
	"github.com/amoghjay/x402_gateway/internal/x402"
)

// A second network is a profile: the same filter prices a route in that network's token,
// tells the buyer so in the 402, and recovers the signature against that token's EIP-712
// domain, not USDC's.

// otherNet is the second network: made up, a mainnet, its token with its own domain.
var otherNet = chain.Profile{
	Name: "othernet", Display: "Other net", Chain: "Other", ChainID: 99999,
	Token: chain.Token{Symbol: "OUSD", Address: "0x1111111111111111111111111111111111111111", Name: "Other USD", Version: "1", Decimals: 6, USD: true},
}

// otherPrices is the example table with the demo route moved to the second network.
func otherPrices(t *testing.T) *pricing.Store {
	t.Helper()
	b, err := os.ReadFile("../pricing/testdata/prices.json")
	if err != nil {
		t.Fatal(err)
	}
	var tbl map[string]any
	if err := json.Unmarshal(b, &tbl); err != nil {
		t.Fatal(err)
	}
	r := tbl["routes"].(map[string]any)["httproute/demo/httpbin"].(map[string]any)
	r["network"], r["asset"] = otherNet.Network(), otherNet.Token.Address
	b, _ = json.Marshal(tbl)
	p, err := pricing.Parse(b, chain.BaseSepolia, otherNet)
	if err != nil {
		t.Fatal(err)
	}
	s := pricing.NewStore()
	s.Set(p)
	return s
}

func setupOther(t *testing.T) *paid {
	t.Helper()
	return setupWith(t, 5000, 0, otherPrices(t), func(pay *Payments, node *chain.RPC) {
		first := pay.Balances[chain.BaseSepolia.Network()]
		pay.Balances[otherNet.Network()] = &balance.Cache{
			Redis: first.Redis, RPC: node, Token: otherNet.TokenAddress(), Log: first.Log,
		}
	})
}

// sign pays the demo route's terms as a wallet on the given network would.
func (p *paid) sign(network chain.Profile, terms x402.Requirements) string {
	p.t.Helper()
	w := &buyer.Wallet{Key: p.w.Key, Network: network}
	pp, err := w.Sign(terms, &x402.Resource{URL: "http://gateway.example/get"}, time.Now(), 5*time.Minute)
	if err != nil {
		p.t.Fatal(err)
	}
	hdr, err := pp.Encode()
	if err != nil {
		p.t.Fatal(err)
	}
	return hdr
}

func TestSecondNetworkRouteIsPricedInItsToken(t *testing.T) {
	p := setupOther(t)
	stream := open(t, p.conn)
	ir := roundTrip(t, stream, requestHeaders(priced)).GetImmediateResponse()
	if ir.GetStatus().GetCode() != 402 {
		t.Fatalf("status = %v, want 402", ir.GetStatus().GetCode())
	}
	pr, err := x402.DecodePaymentRequired(immediateHeaders(t, ir)["payment-required"])
	if err != nil || len(pr.Accepts) != 1 {
		t.Fatalf("PAYMENT-REQUIRED: %+v, %v", pr, err)
	}
	a := pr.Accepts[0]
	if a.Network != "eip155:99999" || !strings.EqualFold(a.Asset, otherNet.Token.Address) ||
		a.Extra == nil || a.Extra.Name != "Other USD" || a.Extra.Version != "1" {
		t.Errorf("offer = %+v (extra %+v), want the second network's token with its EIP-712 domain", a, a.Extra)
	}
	if pr.Error != "Payment required: 0.001 OUSD on Other net. Pay with any x402 v2 client (exact, EIP-3009)." {
		t.Errorf("error line = %q", pr.Error)
	}
}

func TestSecondNetworkPaymentIsVerifiedAgainstItsTokensDomain(t *testing.T) {
	p := setupOther(t)
	terms := otherNet.ExactRequirements("1000", "0x2a521BC1C1fda5C366aEf14A8326152de5EBfBe4", 300)

	_, resp := p.request(p.sign(otherNet, terms))
	if resp.GetRequestHeaders() == nil {
		t.Fatalf("a payment signed for the second network's token was not accepted: %v", resp)
	}
	p.decided(PaymentAccepted)

	// The same terms signed against USDC's domain on the same chain id: the recovered
	// signer is someone else, so it is refused. A filter that kept using one hard-coded
	// domain would accept this one and refuse the real one.
	wrong := otherNet
	wrong.Token.Name, wrong.Token.Version = chain.BaseSepolia.Token.Name, chain.BaseSepolia.Token.Version
	_, resp = p.request(p.sign(wrong, terms))
	if ir := resp.GetImmediateResponse(); ir.GetStatus().GetCode() != 402 || ir.GetDetails() != "x402_payment_invalid" {
		t.Errorf("a payment signed against the wrong token domain was not refused: %v", resp)
	}
}
