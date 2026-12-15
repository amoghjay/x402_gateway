// Package buyer is the paying side of x402 V2: it signs EIP-3009 authorizations and
// runs the 402 → pay → 200 loop against any x402 server. The CLI in cmd/x402-buyer is a thin wrapper.
//
// The key lives in the Wallet, in the caller's process. Nothing here logs it.
package buyer

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"strings"
	"time"

	"github.com/amoghjay/x402_gateway/internal/chain"
	"github.com/amoghjay/x402_gateway/internal/evm"
	"github.com/amoghjay/x402_gateway/internal/x402"
	"github.com/amoghjay/x402_gateway/internal/x402/eip3009"
)

// Wallet is a key and the network it pays on.
type Wallet struct {
	Key     *evm.PrivateKey
	Network chain.Profile
	HTTP    *http.Client
}

func (w *Wallet) client() *http.Client {
	if w.HTTP != nil {
		return w.HTTP
	}
	return http.DefaultClient
}

// Address of the wallet.
func (w *Wallet) Address() evm.Address { return w.Key.Address() }

// Domain is the EIP-712 domain of the wallet's network's token.
func (w *Wallet) Domain() eip3009.Domain {
	n := w.Network
	return eip3009.Domain{Name: n.Token.Name, Version: n.Token.Version, ChainID: n.ChainID, VerifyingContract: n.TokenAddress()}
}

// Sign builds the PaymentPayload for one `exact` EIP-3009 requirement: a fresh random
// nonce, validAfter 0 (the seller may sit behind a slow clock), validBefore now +
// validFor, capped at the requirement's maxTimeoutSeconds, which is also the default
// when validFor is 0. The payload echoes the
// requirement as `accepted`, including its transfer method, as the scheme spec asks.
func (w *Wallet) Sign(req x402.Requirements, resource *x402.Resource, now time.Time, validFor time.Duration) (x402.PaymentPayload, error) {
	if req.Scheme != x402.SchemeExact || req.TransferMethod() != x402.TransferEIP3009 {
		return x402.PaymentPayload{}, fmt.Errorf("buyer: can only pay exact/eip3009, offered %s/%s", req.Scheme, req.TransferMethod())
	}
	if req.Network != w.Network.Network() {
		return x402.PaymentPayload{}, fmt.Errorf("buyer: offer is on %s, wallet is on %s", req.Network, w.Network.Network())
	}
	if !strings.EqualFold(req.Asset, w.Network.Token.Address) {
		return x402.PaymentPayload{}, fmt.Errorf("buyer: offer asset %s is not %s on %s", req.Asset, w.Network.Token.Symbol, w.Network.Name)
	}
	to, err := evm.ParseAddress(req.PayTo)
	if err != nil {
		return x402.PaymentPayload{}, fmt.Errorf("buyer: offer payTo: %w", err)
	}
	value, err := evm.ParseUint256(req.Amount)
	if err != nil {
		return x402.PaymentPayload{}, fmt.Errorf("buyer: offer amount: %w", err)
	}
	// validFor <= 0 means the offer's own window, which is what x402 client SDKs
	// sign; a shorter window only shortens the time the settler has to recover a job.
	window := time.Duration(req.MaxTimeoutSeconds) * time.Second
	if window <= 0 {
		window = time.Minute
	}
	if validFor <= 0 || validFor > window {
		validFor = window
	}
	auth := eip3009.Authorization{
		From:        w.Address(),
		To:          to,
		Value:       value,
		ValidAfter:  big.NewInt(0),
		ValidBefore: big.NewInt(now.Add(validFor).Unix()),
	}
	if _, err := rand.Read(auth.Nonce[:]); err != nil {
		return x402.PaymentPayload{}, err
	}
	sig := w.Key.Sign(eip3009.Digest(w.Domain(), auth))
	payload, err := json.Marshal(x402.EIP3009Payload{Signature: evm.Hex(sig), Authorization: auth.Wire()})
	if err != nil {
		return x402.PaymentPayload{}, err
	}
	return x402.PaymentPayload{X402Version: x402.Version, Resource: resource, Accepted: req, Payload: payload}, nil
}

// Choose picks the offer this wallet can pay: exact, eip3009, its network's token, and
// no dearer than maxAmount (atomic units; nil means any price).
func (w *Wallet) Choose(pr x402.PaymentRequired, maxAmount *big.Int) (x402.Requirements, error) {
	var seen []string
	for _, req := range pr.Accepts {
		seen = append(seen, fmt.Sprintf("%s/%s on %s for %s", req.Scheme, req.TransferMethod(), req.Network, req.Amount))
		if req.Scheme != x402.SchemeExact || req.TransferMethod() != x402.TransferEIP3009 ||
			req.Network != w.Network.Network() || !strings.EqualFold(req.Asset, w.Network.Token.Address) {
			continue
		}
		amount, err := evm.ParseUint256(req.Amount)
		if err != nil {
			continue
		}
		if maxAmount != nil && amount.Cmp(maxAmount) > 0 {
			return x402.Requirements{}, fmt.Errorf("buyer: offer asks %s %s, above the threshold %s", w.Network.Token.Format(amount), w.Network.Token.Symbol, w.Network.Token.Format(maxAmount))
		}
		return req, nil
	}
	return x402.Requirements{}, fmt.Errorf("buyer: no payable offer among [%s]", strings.Join(seen, "; "))
}

// Outcome is what one paid request produced.
type Outcome struct {
	Required   x402.PaymentRequired // the 402 that was answered
	Paid       x402.Requirements    // the offer that was paid
	Status     int                  // status of the retried request
	Body       []byte
	Header     http.Header
	Settlement *x402.SettleResponse // decoded PAYMENT-RESPONSE, if present
}

// Pay performs the x402 loop: request, read the 402, sign the chosen offer, retry with
// PAYMENT-SIGNATURE. A first response that is not a 402 is returned as-is with no
// payment. The request body, if any, is sent on both attempts.
func (w *Wallet) Pay(ctx context.Context, method, url string, body []byte, headers http.Header, maxAmount *big.Int, validFor time.Duration) (Outcome, error) {
	do := func(extra http.Header) (*http.Response, []byte, error) {
		req, err := http.NewRequestWithContext(ctx, method, url, bytes.NewReader(body))
		if err != nil {
			return nil, nil, err
		}
		for k, vs := range headers {
			req.Header[k] = vs
		}
		for k, vs := range extra {
			req.Header[k] = vs
		}
		resp, err := w.client().Do(req)
		if err != nil {
			return nil, nil, err
		}
		defer func() { _ = resp.Body.Close() }()
		b, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
		return resp, b, err
	}

	first, firstBody, err := do(nil)
	if err != nil {
		return Outcome{}, err
	}
	if first.StatusCode != http.StatusPaymentRequired {
		return Outcome{Status: first.StatusCode, Body: firstBody, Header: first.Header}, nil
	}
	hdr := first.Header.Get(x402.HeaderPaymentRequired)
	if hdr == "" {
		return Outcome{Status: first.StatusCode, Body: firstBody, Header: first.Header}, errors.New("buyer: 402 without a PAYMENT-REQUIRED header")
	}
	pr, err := x402.DecodePaymentRequired(hdr)
	if err != nil {
		return Outcome{Status: first.StatusCode, Body: firstBody, Header: first.Header}, err
	}
	offer, err := w.Choose(pr, maxAmount)
	if err != nil {
		return Outcome{Required: pr, Status: first.StatusCode, Body: firstBody, Header: first.Header}, err
	}
	pp, err := w.Sign(offer, &pr.Resource, time.Now(), validFor)
	if err != nil {
		return Outcome{Required: pr}, err
	}
	sigHeader, err := pp.Encode()
	if err != nil {
		return Outcome{Required: pr}, err
	}
	second, secondBody, err := do(http.Header{x402.HeaderPaymentSignature: {sigHeader}})
	if err != nil {
		return Outcome{Required: pr, Paid: offer}, err
	}
	out := Outcome{Required: pr, Paid: offer, Status: second.StatusCode, Body: secondBody, Header: second.Header}
	if h := second.Header.Get(x402.HeaderPaymentResponse); h != "" {
		if s, err := x402.DecodeSettleResponse(h); err == nil {
			out.Settlement = &s
		}
	}
	return out, nil
}
