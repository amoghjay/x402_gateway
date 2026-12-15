// Package chain holds the network profiles: everything chain-specific the filter, the
// settler and the buyer need (chain id, RPC, facilitator, and the token routes are priced
// in, with its EIP-712 domain), so that another network is a profile and no address or
// URL is hard-coded anywhere else. Any EVM chain whose stablecoin has EIP-3009 and whose
// facilitator speaks x402 v2 is one more Profile.
package chain

import (
	"fmt"
	"math/big"
	"strings"

	"github.com/amoghjay/x402_gateway/internal/evm"
	"github.com/amoghjay/x402_gateway/internal/x402"
)

// Token is the stablecoin a network's routes are priced in. It must expose EIP-3009
// (transferWithAuthorization, authorizationState). Name and Version are its EIP-712
// domain, which a buyer signs against and the filter recovers against: a wrong value
// here makes every signature look forged.
type Token struct {
	Symbol   string // for people: "USDC"
	Address  string
	Name     string
	Version  string
	Decimals int
	USD      bool // a dollar stablecoin: the 402 page shows its price as $0.001
}

// Format renders atomic units as a decimal amount ("1000" → "0.001" at 6 decimals).
func (t Token) Format(atomic *big.Int) string {
	s := atomic.String()
	d := max(t.Decimals, 0) // a negative count would slice past the end
	if len(s) <= d {
		s = strings.Repeat("0", d-len(s)+1) + s
	}
	whole, frac := s[:len(s)-d], strings.TrimRight(s[len(s)-d:], "0")
	if frac == "" {
		return whole
	}
	return whole + "." + frac
}

// Profile is one network.
type Profile struct {
	Name        string // the name a PaymentPolicy and the -networks flag use
	Display     string // for people: "Base Sepolia"
	Chain       string // the chain without its side, for the 402 page: "Base"
	ChainID     uint64
	RPC         string // JSON-RPC over HTTPS; a keyed URL is a secret (see RPC)
	Facilitator string // x402 facilitator base URL (/verify, /settle, /supported)
	Explorer    string // base URL for TxURL
	Token       Token
	Docs        string // where the 402 sends a buyer to read how to pay
	Testnet     bool
}

// BaseSepolia is Base's testnet, priced in Circle's test USDC, settled through the
// x402 Foundation's public test facilitator (no account). Checked live on 2026-11-19:
// eth_chainId is 84532; the token's name() is "USDC", version() "2", decimals() 6; the
// facilitator's /supported lists exact on eip155:84532 for x402 v2. The public RPC is
// rate-limited: fine for drills, not for load (give the filter and the settler a keyed
// one with -rpc-url).
var BaseSepolia = Profile{
	Name:        "base-sepolia",
	Display:     "Base Sepolia",
	Chain:       "Base",
	ChainID:     84532,
	RPC:         "https://sepolia.base.org",
	Facilitator: "https://x402.org/facilitator",
	Explorer:    "https://sepolia.basescan.org",
	Token:       Token{Symbol: "USDC", Address: "0x036CbD53842c5426634e7929541eC2318f3dCF7e", Name: "USDC", Version: "2", Decimals: 6, USD: true},
	Docs:        "https://docs.x402.org",
	Testnet:     true,
}

// Profiles is every network this build knows.
var Profiles = []Profile{BaseSepolia}

// Lookup returns the profile for a name ("base-sepolia").
func Lookup(name string) (Profile, error) {
	for _, p := range Profiles {
		if p.Name == name {
			return p, nil
		}
	}
	return Profile{}, fmt.Errorf("chain: unknown network %q", name)
}

// ByNetwork returns the profile for a CAIP-2 identifier ("eip155:84532").
func ByNetwork(caip2 string) (Profile, error) {
	for _, p := range Profiles {
		if p.Network() == caip2 {
			return p, nil
		}
	}
	return Profile{}, fmt.Errorf("chain: unknown network %q", caip2)
}

// TokenAddress is the token's contract as a typed address.
func (p Profile) TokenAddress() evm.Address { a, _ := evm.ParseAddress(p.Token.Address); return a }

// Network is the CAIP-2 identifier the x402 wire uses.
func (p Profile) Network() string { return fmt.Sprintf("eip155:%d", p.ChainID) }

// TxURL links a transaction hash on the explorer.
func (p Profile) TxURL(hash string) string { return p.Explorer + "/tx/" + hash }

// ExactRequirements builds the `exact` EIP-3009 requirements for a price on this
// network, in its token: the kind its facilitator advertises under /supported.
func (p Profile) ExactRequirements(amount, payTo string, maxTimeoutSeconds int) x402.Requirements {
	return x402.Requirements{
		Scheme:            x402.SchemeExact,
		Network:           p.Network(),
		Amount:            amount,
		Asset:             p.Token.Address,
		PayTo:             payTo,
		MaxTimeoutSeconds: maxTimeoutSeconds,
		Extra:             &x402.ExactExtra{AssetTransferMethod: x402.TransferEIP3009, Name: p.Token.Name, Version: p.Token.Version},
	}
}
