package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"math/big"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/amoghjay/x402_gateway/internal/buyer"
	"github.com/amoghjay/x402_gateway/internal/chain"
	"github.com/amoghjay/x402_gateway/internal/evm"
	"github.com/amoghjay/x402_gateway/internal/facilitator"
	"github.com/amoghjay/x402_gateway/internal/x402"
)

// loadWallets reads every *.key file in dir (one hex key per file, as x402-buyer keygen
// writes them), in name order.
func loadWallets(dir string, p chain.Profile, hc *http.Client) ([]*buyer.Wallet, error) {
	if dir == "" {
		return nil, errors.New("-keys is required for -class paid")
	}
	files, err := filepath.Glob(filepath.Join(dir, "*.key"))
	if err != nil {
		return nil, err
	}
	sort.Strings(files)
	var ws []*buyer.Wallet
	for _, f := range files {
		b, err := os.ReadFile(f) //nolint:gosec // the operator names the key directory
		if err != nil {
			return nil, err
		}
		k, err := evm.ParsePrivateKey(strings.TrimSpace(string(b)))
		if err != nil {
			return nil, fmt.Errorf("%s: %w", f, err)
		}
		ws = append(ws, &buyer.Wallet{Key: k, Network: p, HTTP: hc})
	}
	if len(ws) == 0 {
		return nil, fmt.Errorf("no *.key files in %s; run x402-load fund first", dir)
	}
	return ws, nil
}

// fundCmd makes the load keys and tops each up to -each from the main buyer, paying
// through the network's facilitator as an ordinary EIP-3009 transfer.
func fundCmd(args []string) error {
	fs := flag.NewFlagSet("fund", flag.ContinueOnError)
	dir := fs.String("keys", "", "directory for the load keys (required; created 0700)")
	k := fs.Int("k", 10, "how many keys")
	each := fs.String("each", "0.01", "how much of the network's token (USDC) each key should hold")
	network := fs.String("network", chain.BaseSepolia.Name, "testnets only")
	from := fs.String("from", "", "the funding key file (default ~/.x402/buyer-<network>.key)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	p, err := chain.Lookup(*network)
	if err != nil {
		return err
	}
	if !p.Testnet {
		return fmt.Errorf("-network %s: testnets only", p.Name)
	}
	if *dir == "" || *k <= 0 {
		return errors.New("-keys and a positive -k are required")
	}
	target, err := chain.ParseAmount(*each)
	if err != nil {
		return err
	}
	if *from == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return err
		}
		*from = filepath.Join(home, ".x402", "buyer-"+p.Name+".key")
	}
	fb, err := os.ReadFile(*from)
	if err != nil {
		return err
	}
	fk, err := evm.ParsePrivateKey(strings.TrimSpace(string(fb)))
	if err != nil {
		return fmt.Errorf("%s: %w", *from, err)
	}
	if err := os.MkdirAll(*dir, 0o700); err != nil {
		return err
	}
	for i := range *k {
		path := filepath.Join(*dir, fmt.Sprintf("load-%02d.key", i))
		if _, err := os.Stat(path); err == nil {
			continue
		}
		nk, err := evm.GeneratePrivateKey()
		if err != nil {
			return err
		}
		if err := os.WriteFile(path, []byte(nk.Hex()+"\n"), 0o600); err != nil {
			return err
		}
	}
	hc := &http.Client{Timeout: 30 * time.Second}
	ws, err := loadWallets(*dir, p, hc)
	if err != nil {
		return err
	}
	funder := &buyer.Wallet{Key: fk, Network: p, HTTP: hc}
	rpc := &chain.RPC{URL: p.RPC, HTTP: hc}
	fac := &facilitator.Client{URL: p.Facilitator, HTTP: hc}
	ctx := context.Background()
	for _, w := range ws {
		bal, err := rpc.BalanceOf(ctx, p.TokenAddress(), w.Address())
		if err != nil {
			return err
		}
		need := new(big.Int).Sub(target, bal)
		if need.Sign() <= 0 {
			fmt.Printf("%s holds %s %s\n", w.Address(), chain.FormatAmount(bal), p.Token.Symbol)
			continue
		}
		req := p.ExactRequirements(need.String(), w.Address().String(), 300)
		pp, err := funder.Sign(req, &x402.Resource{URL: "urn:x402-load:fund"}, time.Now(), 0)
		if err != nil {
			return err
		}
		sr, err := fac.Settle(ctx, pp, req)
		if err != nil {
			return fmt.Errorf("funding %s: %w", w.Address(), err)
		}
		if !sr.Success {
			return fmt.Errorf("funding %s: %s", w.Address(), sr.ErrorReason)
		}
		fmt.Printf("%s +%s %s, tx %s\n", w.Address(), chain.FormatAmount(need), p.Token.Symbol, p.TxURL(sr.Transaction))
	}
	return nil
}
