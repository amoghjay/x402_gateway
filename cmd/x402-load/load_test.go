package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/amoghjay/x402_gateway/internal/chain"
	"github.com/amoghjay/x402_gateway/internal/evm"
	"github.com/amoghjay/x402_gateway/internal/x402"
)

func TestVerdict(t *testing.T) {
	for _, c := range []struct {
		status int
		used   bool
		want   string
	}{
		{200, true, paidServed},
		{200, false, servedUnpaid},
		{402, true, chargedUnserved},
		{503, true, chargedUnserved},
		{0, true, chargedUnserved}, // no answer, but charged
		{402, false, refusedUncharged},
		{0, false, refusedUncharged},
	} {
		if got := verdict(c.status, c.used); got != c.want {
			t.Errorf("verdict(%d, %v) = %s, want %s", c.status, c.used, got, c.want)
		}
	}
}

func TestSummarize(t *testing.T) {
	var recs []record
	for i := 1; i <= 100; i++ {
		recs = append(recs, record{Status: 200, Ms: float64(i)})
	}
	recs[0].Status, recs[0].Reason = 503, "settlement_unknown"
	s := summarize(classPaid, 5, recs, 1, 20*time.Second)
	if s.P50 != 50 || s.P90 != 90 || s.P99 != 99 || s.Max != 100 {
		t.Errorf("percentiles %v %v %v %v", s.P50, s.P90, s.P99, s.Max)
	}
	if s.OK != 99 || s.Statuses["503"] != 1 || s.Reasons["settlement_unknown"] != 1 {
		t.Errorf("counts %+v", s)
	}
	// 1 error + 1 dropped out of 101 attempts.
	if s.ErrPct != 1.98 || s.Achieved != 5 {
		t.Errorf("error %v achieved %v", s.ErrPct, s.Achieved)
	}
	if u := summarize(classUnpaid, 1, []record{{Status: 402}}, 0, time.Second); u.OK != 1 {
		t.Errorf("unpaid expects 402: %+v", u)
	}
}

func TestDelta(t *testing.T) {
	text := func(decisions, count, sum string) map[string]float64 {
		m := map[string]float64{"pods": 1, "at": 100}
		parseMetrics(strings.NewReader(`# HELP x
x402_filter_decisions_total{decision="settled",phase="response",reason="",route="r"} `+decisions+`
x402_filter_phase_duration_seconds_bucket{decision="settled",phase="response",route="r",le="1"} 9
x402_filter_phase_duration_seconds_sum{decision="settled",phase="response",route="r"} `+sum+`
x402_filter_phase_duration_seconds_count{decision="settled",phase="response",route="r"} `+count+`
go_goroutines 12
process_cpu_seconds_total 3
`), m)
		return m
	}
	after := text("12", "12", "7.2")
	after["at"] = 110                        // 10 s later
	after["process_cpu_seconds_total"] = 4.5 // 1.5 CPU seconds in 10 s
	d := delta(5, text("2", "2", "1.2"), after)
	if d.CPUCores != 0.15 {
		t.Errorf("cpu cores %v, want 0.15", d.CPUCores)
	}
	if d.Counters[`x402_filter_decisions_total{decision="settled",phase="response",reason="",route="r"}`] != 10 {
		t.Errorf("counters %v", d.Counters)
	}
	h := d.Timings[`x402_filter_phase_duration_seconds{decision="settled",phase="response",route="r"}`]
	if h.Count != 10 || h.MeanMs != 600 {
		t.Errorf("timings %v", d.Timings)
	}
	if len(d.Counters) != 2 || len(d.Timings) != 1 {
		t.Errorf("unwanted series: %v %v", d.Counters, d.Timings)
	}
}

// A fake gate: 402 without a payment, 200 with one. The run must keep its rate, sign a
// fresh nonce per request, rotate keys, and record what check needs.
func TestPaidRun(t *testing.T) {
	seller := "0x2a521BC1C1fda5C366aEf14A8326152de5EBfBe4"
	req := chain.BaseSepolia.ExactRequirements("1", seller, 60)
	var (
		paid atomic.Int64
		mu   sync.Mutex
	)
	nonces := map[string]bool{}
	payers := map[string]bool{}
	gate := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != "gate.example" {
			http.Error(w, "wrong host", http.StatusNotFound)
			return
		}
		h := r.Header.Get(x402.HeaderPaymentSignature)
		if h == "" {
			pr, _ := x402.PaymentRequired{X402Version: x402.Version, Resource: x402.Resource{URL: "http://gate.example/x"}, Accepts: []x402.Requirements{req}}.Encode()
			w.Header().Set(x402.HeaderPaymentRequired, pr)
			w.WriteHeader(http.StatusPaymentRequired)
			return
		}
		pp, err := x402.DecodePaymentPayload(h)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		p, _ := pp.EIP3009()
		mu.Lock()
		defer mu.Unlock()
		if nonces[p.Authorization.Nonce] {
			http.Error(w, "replay", http.StatusConflict)
			return
		}
		nonces[p.Authorization.Nonce], payers[p.Authorization.From] = true, true
		paid.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer gate.Close()

	dir := t.TempDir()
	for i := range 3 {
		k, _ := evm.GeneratePrivateKey()
		if err := os.WriteFile(filepath.Join(dir, "k"+string(rune('a'+i))+".key"), []byte(k.Hex()+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	f := newLoadFlags("run")
	if err := f.fs.Parse([]string{"-class", "paid", "-url", gate.URL + "/x", "-host", "gate.example", "-keys", dir, "-max-inflight", "10"}); err != nil {
		t.Fatal(err)
	}
	l, err := f.loader(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	l.out = json.NewEncoder(&out)
	recs, dropped := l.step(context.Background(), 50, 200*time.Millisecond)
	// Enough room in flight that a slow CI runner drops nothing: round-robin then uses
	// every key.
	if len(recs) != 10 || dropped != 0 || paid.Load() != 10 {
		t.Fatalf("sent %d dropped %d paid %d", len(recs), dropped, paid.Load())
	}
	if len(payers) != 3 {
		t.Errorf("%d payers, want all 3 keys used", len(payers))
	}
	for _, r := range recs {
		if r.Status != 200 || r.Nonce == "" || r.ValidBefore < time.Now().Unix() || r.Payer == "" {
			t.Errorf("record %+v", r)
		}
	}
	if strings.Count(out.String(), "\n") != len(recs) {
		t.Errorf("want one JSON line per request:\n%s", out.String())
	}
}

func TestGateReason(t *testing.T) {
	pr := func(msg string) *http.Response {
		h, _ := x402.PaymentRequired{X402Version: x402.Version, Error: msg, Accepts: []x402.Requirements{chain.BaseSepolia.ExactRequirements("1", "0x2a521BC1C1fda5C366aEf14A8326152de5EBfBe4", 60)}}.Encode()
		hd := http.Header{}
		hd.Set(x402.HeaderPaymentRequired, h)
		return &http.Response{Header: hd}
	}
	for _, c := range []struct {
		resp *http.Response
		body string
		want string
	}{
		{pr("Payment required: 0.001 USDC on Base Sepolia. Pay with any x402 v2 client (exact, EIP-3009)."), "", "payment_required"},
		{pr("payment_already_used: payment refused. Payment required: …"), "", "payment_already_used"},
		{&http.Response{Header: http.Header{}}, `{"code":"settlement_unknown"}`, "settlement_unknown"},
		{&http.Response{Header: http.Header{}}, `not json`, ""},
	} {
		if got := gateReason(c.resp, []byte(c.body)); got != c.want {
			t.Errorf("gateReason = %q, want %q", got, c.want)
		}
	}
}

func TestQuantileEmpty(t *testing.T) {
	if quantile(nil, .99) != 0 || quantile([]float64{7}, .5) != 7 {
		t.Error("quantile edge cases")
	}
}
