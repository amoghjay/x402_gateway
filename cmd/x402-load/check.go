package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/amoghjay/x402_gateway/internal/chain"
	"github.com/amoghjay/x402_gateway/internal/evm"
)

// Verdicts for one paid request: what the gate answered against what the chain says.
const (
	paidServed       = "paid_served"
	refusedUncharged = "refused_not_charged"
	servedUnpaid     = "SERVED_UNPAID"    // 200, nonce never used: content given away
	chargedUnserved  = "CHARGED_UNSERVED" // nonce used, no 200: the buyer paid for nothing
)

// verdict joins the gate's answer and the chain's. No answer at all (status 0) counts as
// unserved: the buyer did not get the response either way.
func verdict(status int, used bool) string {
	switch {
	case status == http.StatusOK && used:
		return paidServed
	case status == http.StatusOK:
		return servedUnpaid
	case used:
		return chargedUnserved
	default:
		return refusedUncharged
	}
}

// checkCmd reads a run's output, waits until every signed authorization has expired (after
// that nothing can still settle it, so the chain's answer is final), reads each nonce's
// authorizationState, and prints the verdicts. It exits non-zero on any served-unpaid or
// charged-unserved request, and lists them.
func checkCmd(args []string) error {
	fs := flag.NewFlagSet("check", flag.ContinueOnError)
	in := fs.String("in", "", "a run's JSON lines (required; - for stdin)")
	network := fs.String("network", chain.BaseSepolia.Name, "the network the run paid on")
	rpcURL := fs.String("rpc-url", os.Getenv("X402_RPC_URL"), "JSON-RPC URL (default $X402_RPC_URL, then the network's public endpoint)")
	par := fs.Int("parallel", 8, "authorizationState reads in flight")
	if err := fs.Parse(args); err != nil {
		return err
	}
	p, err := chain.Lookup(*network)
	if err != nil {
		return err
	}
	if *rpcURL == "" {
		*rpcURL = p.RPC
	}
	recs, err := readPaid(*in)
	if err != nil {
		return err
	}
	if len(recs) == 0 {
		return errors.New("no paid requests with a nonce in the input")
	}
	var last int64
	for _, r := range recs {
		last = max(last, r.ValidBefore)
	}
	if wait := time.Until(time.Unix(last, 0).Add(5 * time.Second)); wait > 0 {
		fmt.Fprintf(os.Stderr, "waiting %s for the last authorization to expire\n", wait.Round(time.Second))
		time.Sleep(wait)
	}

	rpc := &chain.RPC{URL: *rpcURL, HTTP: &http.Client{Timeout: 10 * time.Second}}
	used := make([]bool, len(recs))
	errs := make([]error, len(recs))
	sem := make(chan struct{}, max(*par, 1))
	var wg sync.WaitGroup
	for i, r := range recs {
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			used[i], errs[i] = nonceUsed(rpc, p, r)
		}()
	}
	wg.Wait()

	counts := map[string]int{}
	var bad []any
	for i, r := range recs {
		if errs[i] != nil {
			return fmt.Errorf("request %d (step %g): %w", r.I, r.Step, errs[i])
		}
		v := verdict(r.Status, used[i])
		counts[v]++
		if v == servedUnpaid || v == chargedUnserved {
			bad = append(bad, map[string]any{"verdict": v, "record": r})
		}
	}
	out := json.NewEncoder(os.Stdout)
	for _, b := range bad {
		_ = out.Encode(b)
	}
	_ = out.Encode(map[string]any{"check": true, "paid_requests": len(recs), "verdicts": counts})
	if len(bad) > 0 {
		return fmt.Errorf("%d requests broke the money rule; a CHARGED_UNSERVED one may be a held payment the settler refunds or reports: read the outcomes stream", len(bad))
	}
	return nil
}

func nonceUsed(rpc *chain.RPC, p chain.Profile, r record) (bool, error) {
	payer, err := evm.ParseAddress(r.Payer)
	if err != nil {
		return false, err
	}
	nonce, err := evm.ParseBytes32(r.Nonce)
	if err != nil {
		return false, err
	}
	var lastErr error
	for range 3 {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		used, err := rpc.AuthorizationState(ctx, p.TokenAddress(), payer, nonce)
		cancel()
		if err == nil {
			return used, nil
		}
		lastErr = err
		time.Sleep(time.Second)
	}
	return false, lastErr
}

// readPaid returns the paid request lines that carry a nonce (summary lines and other
// classes are skipped).
func readPaid(path string) ([]record, error) {
	f := os.Stdin
	if path == "" {
		return nil, errors.New("-in is required")
	}
	if path != "-" {
		var err error
		if f, err = os.Open(path); err != nil { //nolint:gosec // the operator names the file
			return nil, err
		}
		defer func() { _ = f.Close() }()
	}
	var out []record
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		var r record
		if json.Unmarshal(sc.Bytes(), &r) != nil || r.Class != classPaid || r.Nonce == "" {
			continue
		}
		out = append(out, r)
	}
	return out, sc.Err()
}
