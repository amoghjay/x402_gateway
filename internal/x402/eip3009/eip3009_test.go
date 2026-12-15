package eip3009

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/amoghjay/x402_gateway/internal/evm"
	"github.com/amoghjay/x402_gateway/internal/x402"
)

// vectorDomain is the EIP-712 domain the pinned vectors in this file were computed for:
// a token whose domain is name "Stable Coin", version "1", at the contract below, on the
// given chain id. The values are kept as they were signed; they name no network this
// build serves.
func vectorDomain(chainID uint64) Domain {
	c, _ := evm.ParseAddress("0x33ad9e4BD16B69B5BFdED37D8B5D9fF9aba014Fb")
	return Domain{Name: "Stable Coin", Version: "1", ChainID: chainID, VerifyingContract: c}
}

// The separators that token's DOMAIN_SEPARATOR() returned on its two chains on
// 2026-10-30: our encoding of the domain is the contract's, byte for byte.
func TestDomainSeparatorMatchesChain(t *testing.T) {
	cases := map[string]struct {
		chainID uint64
		want    string
	}{
		"chain 72344":  {72344, "0x153e02f2c4163dc3c9109ee8a3e7adb2a19e6071115ec74f8573c6638068081d"},
		"chain 723487": {723487, "0xad9d505934aea9cff020dd1fe24aafd01930aed2b6a477d2cd73d55d6f45cc27"},
	}
	for name, c := range cases {
		sep := vectorDomain(c.chainID).Separator()
		if got := evm.Hex(sep[:]); got != c.want {
			t.Errorf("%s: separator %s, chain says %s", name, got, c.want)
		}
	}
	if got := evm.Hex(TypeHash[:]); got != "0x7c7c6cdb67a18743f49ec6fa9b35f50d52ed05cbed4cc592e13b44501c1a2267" {
		t.Errorf("type hash %s", got)
	}
}

func loadVector(t *testing.T) (x402.EIP3009Payload, string) {
	t.Helper()
	b, err := os.ReadFile("../testdata/eip3009_signed_vector.json")
	if err != nil {
		t.Fatal(err)
	}
	var v struct {
		Signer        string             `json:"signer"`
		Signature     string             `json:"signature"`
		Authorization x402.Authorization `json:"authorization"`
	}
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatal(err)
	}
	return x402.EIP3009Payload{Signature: v.Signature, Authorization: v.Authorization}, v.Signer
}

// The vector was signed by eth_account; if our digest differs in any byte, the
// recovered address is not the signer.
func TestVectorRecoversToSigner(t *testing.T) {
	p, signer := loadVector(t)
	auth, err := Parse(p.Authorization)
	if err != nil {
		t.Fatal(err)
	}
	sig, err := evm.ParseSignature(p.Signature)
	if err != nil {
		t.Fatal(err)
	}
	got, err := evm.Recover(Digest(vectorDomain(72344), auth), sig)
	if err != nil {
		t.Fatal(err)
	}
	if got.String() != signer {
		t.Errorf("recovered %s, vector signer %s", got, signer)
	}
	// Under another chain id the same bytes recover someone else.
	if other, _ := evm.Recover(Digest(vectorDomain(723487), auth), sig); other == got {
		t.Error("chain id is not part of the digest")
	}
	if w := auth.Wire(); w != p.Authorization {
		t.Errorf("wire round trip:\n got  %+v\n want %+v", w, p.Authorization)
	}
}

func TestParseRejects(t *testing.T) {
	p, _ := loadVector(t)
	good := p.Authorization
	for name, mutate := range map[string]func(a *x402.Authorization){
		"from":        func(a *x402.Authorization) { a.From = "0x12" },
		"to":          func(a *x402.Authorization) { a.To = "" },
		"value":       func(a *x402.Authorization) { a.Value = "0x3e8" },
		"validAfter":  func(a *x402.Authorization) { a.ValidAfter = "-1" },
		"validBefore": func(a *x402.Authorization) { a.ValidBefore = "soon" },
		"nonce":       func(a *x402.Authorization) { a.Nonce = "0xabab" },
	} {
		a := good
		mutate(&a)
		if _, err := Parse(a); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}
