package chain

import "testing"

func TestLookup(t *testing.T) {
	got, err := Lookup("base-sepolia")
	if err != nil || got != BaseSepolia {
		t.Errorf("base-sepolia: %+v %v", got, err)
	}
	if _, err := Lookup("devnet"); err == nil {
		t.Error("unknown network accepted")
	}
}

func TestNetworkAndExplorer(t *testing.T) {
	if BaseSepolia.Network() != "eip155:84532" {
		t.Errorf("CAIP-2: %s", BaseSepolia.Network())
	}
	if BaseSepolia.TxURL("0xab") != "https://sepolia.basescan.org/tx/0xab" {
		t.Errorf("tx url: %s", BaseSepolia.TxURL("0xab"))
	}
}

// The requirements we advertise are the kind the x402.org facilitator lists under
// /supported for Base Sepolia (read 2026-12-14): x402 v2, exact, eip155:84532.
func TestExactRequirements(t *testing.T) {
	req := BaseSepolia.ExactRequirements("1000", "0x209693Bc6afc0C5328bA36FaF03C514EF312287C", 300)
	if req.Scheme != "exact" || req.Network != "eip155:84532" || req.Asset != BaseSepolia.Token.Address ||
		req.Extra == nil || req.Extra.Name != "USDC" || req.Extra.Version != "2" || req.Extra.AssetTransferMethod != "eip3009" {
		t.Errorf("requirements: %+v extra=%+v", req, req.Extra)
	}
}

func TestByNetwork(t *testing.T) {
	if got, err := ByNetwork(BaseSepolia.Network()); err != nil || got != BaseSepolia {
		t.Errorf("%s: %+v %v", BaseSepolia.Network(), got, err)
	}
	if _, err := ByNetwork("eip155:1"); err == nil {
		t.Error("unknown network accepted")
	}
}
