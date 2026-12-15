// x402-load drives a live gate at a fixed request rate and reports what it answered and
// how long it took. It answers the question "where is the ceiling: filter, facilitator
// or chain?", and with `check` it also asks whether load ever served a request unpaid or
// charged one without serving it.
//
//	x402-load fund  -keys DIR -k 10 -each 0.01           make K buyer keys, pay each from the main buyer
//	x402-load run   -class paid -url U -rate 5 -duration 60s -keys DIR
//	x402-load ramp  -class paid -url U -steps 1,2,5,10,20 -step 60s -keys DIR
//	x402-load check -in results.jsonl                    the chain's view of every paid request
//
// The load is open loop: request i starts at start + i/rate whatever earlier requests
// are doing, so a slow gate shows up as latency and not as a lower rate (no coordinated
// omission). -max-inflight caps the backlog; a request that would exceed it is dropped
// and counted. Each paid request is signed when it is due, before its clock starts.
//
// Every request is one JSON line on stdout; each step ends with a summary line. With
// -metrics, the filter pods behind that host:port (a headless Service name) are scraped
// before and after each step and the change in the gate's own series is printed.
//
// Testnet only: it spends the keys' USDC (price × requests) and loads the network's
// shared facilitator, so say so to its operators before a large ramp.
package main

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/amoghjay/x402_gateway/internal/buyer"
	"github.com/amoghjay/x402_gateway/internal/chain"
	"github.com/amoghjay/x402_gateway/internal/x402"
)

func main() {
	cmds := map[string]func([]string) error{"run": runCmd, "ramp": rampCmd, "check": checkCmd, "fund": fundCmd}
	if len(os.Args) < 2 || cmds[os.Args[1]] == nil {
		fmt.Fprintln(os.Stderr, "usage: x402-load run|ramp|check|fund [flags]   (-h on any for its flags)")
		os.Exit(2)
	}
	if err := cmds[os.Args[1]](os.Args[2:]); err != nil {
		if !errors.Is(err, flag.ErrHelp) {
			fmt.Fprintln(os.Stderr, "x402-load:", err)
		}
		os.Exit(1)
	}
}

// Classes of request. paid answers the 402 with a fresh payment; unpaid sends none and
// expects the 402; plain sends none and expects whatever the route serves (a route with no
// filter on it is the Envoy-only baseline).
const (
	classPaid   = "paid"
	classUnpaid = "unpaid"
	classPlain  = "plain"
)

// record is one request, printed as it completes. check reads the paid ones back.
type record struct {
	Class       string  `json:"class"`
	Step        float64 `json:"step"` // the target rate of the step it belongs to
	I           int     `json:"i"`
	Status      int     `json:"status"` // 0 = no answer
	Ms          float64 `json:"ms"`
	LagMs       float64 `json:"lag_ms,omitempty"` // how late it started against its schedule
	Reason      string  `json:"reason,omitempty"` // the gate's error code, or the transport error
	Payer       string  `json:"payer,omitempty"`
	Nonce       string  `json:"nonce,omitempty"`
	ValidBefore int64   `json:"valid_before,omitempty"`
	Tx          string  `json:"tx,omitempty"`
}

type loadFlags struct {
	fs          *flag.FlagSet
	class       string
	url         string
	host        string
	network     string
	keysDir     string
	maxInflight int
	timeout     time.Duration
	metrics     string
}

func newLoadFlags(name string) *loadFlags {
	f := &loadFlags{fs: flag.NewFlagSet(name, flag.ContinueOnError)}
	f.fs.StringVar(&f.class, "class", classPaid, "paid, unpaid or plain")
	f.fs.StringVar(&f.url, "url", "", "the route to load (required)")
	f.fs.StringVar(&f.host, "host", "", "Host header, when -url names the gateway by address and the route matches a hostname")
	f.fs.StringVar(&f.network, "network", chain.BaseSepolia.Name, "the keys' network (paid); a mainnet is refused")
	f.fs.StringVar(&f.keysDir, "keys", "", "directory of buyer *.key files, used round-robin (paid)")
	f.fs.IntVar(&f.maxInflight, "max-inflight", 500, "requests in flight at most; above it a due request is dropped and counted")
	f.fs.DurationVar(&f.timeout, "timeout", 15*time.Second, "limit for one request")
	f.fs.StringVar(&f.metrics, "metrics", "", "host:port of the filter metrics; every address it resolves to is scraped before and after each step")
	return f
}

// loader holds what every request of a run shares.
type loader struct {
	f       *loadFlags
	http    *http.Client
	wallets []*buyer.Wallet
	offer   x402.Requirements
	pr      x402.PaymentRequired
	out     *json.Encoder
	outMu   sync.Mutex
}

func (f *loadFlags) loader(ctx context.Context) (*loader, error) {
	if f.url == "" {
		return nil, errors.New("-url is required")
	}
	if f.class != classPaid && f.class != classUnpaid && f.class != classPlain {
		return nil, fmt.Errorf("-class %q: want paid, unpaid or plain", f.class)
	}
	l := &loader{f: f, out: json.NewEncoder(os.Stdout), http: &http.Client{
		Timeout: f.timeout,
		// Redirects are answers too: report them, don't follow them.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport: &http.Transport{
			Proxy:               http.ProxyFromEnvironment,
			DialContext:         (&net.Dialer{Timeout: 2 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
			MaxIdleConns:        f.maxInflight,
			MaxIdleConnsPerHost: f.maxInflight,
			IdleConnTimeout:     90 * time.Second,
			TLSClientConfig:     &tls.Config{MinVersion: tls.VersionTLS12},
		},
	}}
	if f.class != classPaid {
		return l, nil
	}
	p, err := chain.Lookup(f.network)
	if err != nil {
		return nil, err
	}
	if !p.Testnet {
		return nil, fmt.Errorf("-network %s: x402-load spends on testnets only", p.Name)
	}
	if l.wallets, err = loadWallets(f.keysDir, p, l.http); err != nil {
		return nil, err
	}
	// One 402 up front gives the offer every paid request answers.
	resp, err := l.do(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("first request: %w", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusPaymentRequired {
		return nil, fmt.Errorf("first request: HTTP %d, want 402 for -class paid", resp.StatusCode)
	}
	if l.pr, err = x402.DecodePaymentRequired(resp.Header.Get(x402.HeaderPaymentRequired)); err != nil {
		return nil, err
	}
	if l.offer, err = l.wallets[0].Choose(l.pr, nil); err != nil {
		return nil, err
	}
	fmt.Fprintf(os.Stderr, "paying %s atomic %s on %s to %s from %d keys\n", l.offer.Amount, p.Token.Symbol, l.offer.Network, l.offer.PayTo, len(l.wallets))
	return l, nil
}

func (l *loader) do(ctx context.Context, h http.Header) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, l.f.url, nil)
	if err != nil {
		return nil, err
	}
	if l.f.host != "" {
		req.Host = l.f.host
	}
	for k, v := range h {
		req.Header[k] = v
	}
	return l.http.Do(req)
}

// one sends request i of a step and records it.
func (l *loader) one(ctx context.Context, step float64, i int, due time.Time) record {
	r := record{Class: l.f.class, Step: step, I: i}
	var h http.Header
	if l.f.class == classPaid {
		w := l.wallets[i%len(l.wallets)]
		pp, err := w.Sign(l.offer, &l.pr.Resource, time.Now(), 0)
		if err == nil {
			var p x402.EIP3009Payload
			if p, err = pp.EIP3009(); err == nil {
				r.Payer, r.Nonce = p.Authorization.From, p.Authorization.Nonce
				r.ValidBefore, _ = strconv.ParseInt(p.Authorization.ValidBefore, 10, 64)
			}
		}
		var enc string
		if err == nil {
			enc, err = pp.Encode()
		}
		if err != nil {
			r.Reason = "sign: " + err.Error()
			return r
		}
		h = http.Header{x402.HeaderPaymentSignature: {enc}}
	}
	t0 := time.Now()
	r.LagMs = ms(t0.Sub(due))
	resp, err := l.do(ctx, h)
	if err != nil {
		r.Ms, r.Reason = ms(time.Since(t0)), transportReason(err)
		return r
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	_ = resp.Body.Close()
	r.Ms, r.Status = ms(time.Since(t0)), resp.StatusCode
	if sr, err := x402.DecodeSettleResponse(resp.Header.Get(x402.HeaderPaymentResponse)); err == nil {
		r.Tx = sr.Transaction
	}
	if resp.StatusCode != http.StatusOK {
		r.Reason = gateReason(resp, body)
	}
	return r
}

// gateReason is the code the gate gave. A 402's error is a sentence for people; the gate
// starts it with "<code>: payment refused." when it refused a payment, and anything else
// is the plain ask for one. Other answers carry a JSON body with a code.
func gateReason(resp *http.Response, body []byte) string {
	if pr, err := x402.DecodePaymentRequired(resp.Header.Get(x402.HeaderPaymentRequired)); err == nil {
		if code, _, ok := strings.Cut(pr.Error, ": payment refused."); ok {
			return code
		}
		return "payment_required"
	}
	var b struct {
		Code  string `json:"code"`
		Error string `json:"error"`
	}
	if json.Unmarshal(body, &b) == nil {
		if b.Code != "" {
			return b.Code
		}
		return b.Error
	}
	return ""
}

func transportReason(err error) string {
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return "timeout"
	}
	return "transport: " + err.Error()
}

// step runs one rate for one duration and returns its records.
func (l *loader) step(ctx context.Context, rate float64, d time.Duration) (recs []record, dropped int) {
	interval := time.Duration(float64(time.Second) / rate)
	n := int(d.Seconds() * rate)
	var (
		inflight atomic.Int64
		wg       sync.WaitGroup
		mu       sync.Mutex
	)
	start := time.Now()
	for i := range n {
		due := start.Add(time.Duration(i) * interval)
		select {
		case <-ctx.Done():
		case <-time.After(time.Until(due)):
		}
		if ctx.Err() != nil {
			break
		}
		if inflight.Load() >= int64(l.f.maxInflight) {
			dropped++
			continue
		}
		inflight.Add(1)
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer inflight.Add(-1)
			// A request outlives a Ctrl-C so its answer is recorded: check needs it.
			r := l.one(context.WithoutCancel(ctx), rate, i, due)
			l.outMu.Lock()
			_ = l.out.Encode(r)
			l.outMu.Unlock()
			mu.Lock()
			recs = append(recs, r)
			mu.Unlock()
		}()
	}
	wg.Wait()
	return recs, dropped
}

// summary of one step. ok = the answer the class expects (200 paid/plain, 402 unpaid).
type summary struct {
	Summary  bool           `json:"summary"`
	Class    string         `json:"class"`
	Step     float64        `json:"step"`
	Sent     int            `json:"sent"`
	Dropped  int            `json:"dropped"`
	Achieved float64        `json:"achieved_per_s"`
	OK       int            `json:"ok"`
	ErrPct   float64        `json:"error_pct"`
	Statuses map[string]int `json:"statuses"`
	Reasons  map[string]int `json:"reasons,omitempty"`
	P50      float64        `json:"p50_ms"`
	P90      float64        `json:"p90_ms"`
	P99      float64        `json:"p99_ms"`
	Max      float64        `json:"max_ms"`
	MaxLag   float64        `json:"max_lag_ms"`
}

// achieved is requests started per second of the step's schedule, so a slow tail does not
// lower it.
func summarize(class string, rate float64, recs []record, dropped int, elapsed time.Duration) summary {
	s := summary{Summary: true, Class: class, Step: rate, Sent: len(recs), Dropped: dropped,
		Statuses: map[string]int{}, Reasons: map[string]int{}}
	want := http.StatusOK
	if class == classUnpaid {
		want = http.StatusPaymentRequired
	}
	lat := make([]float64, 0, len(recs))
	for _, r := range recs {
		s.Statuses[strconv.Itoa(r.Status)]++
		if r.Reason != "" {
			s.Reasons[r.Reason]++
		}
		if r.Status == want {
			s.OK++
		}
		lat = append(lat, r.Ms)
		s.MaxLag = max(s.MaxLag, r.LagMs)
	}
	if elapsed > 0 {
		s.Achieved = round(float64(len(recs)) / elapsed.Seconds())
	}
	if total := len(recs) + dropped; total > 0 {
		s.ErrPct = round(100 * float64(total-s.OK) / float64(total))
	}
	sort.Float64s(lat)
	s.P50, s.P90, s.P99 = quantile(lat, .5), quantile(lat, .9), quantile(lat, .99)
	if len(lat) > 0 {
		s.Max = lat[len(lat)-1]
	}
	return s
}

// quantile of sorted values, nearest rank.
func quantile(sorted []float64, q float64) float64 {
	if len(sorted) == 0 {
		return 0
	}
	i := int(q*float64(len(sorted))+0.5) - 1
	return sorted[min(max(i, 0), len(sorted)-1)]
}

func ms(d time.Duration) float64 { return round(float64(d.Microseconds()) / 1000) }
func round(v float64) float64    { return float64(int64(v*100+0.5)) / 100 }

// runStep runs one step with its scrapes and prints its summary.
func (l *loader) runStep(ctx context.Context, rate float64, d time.Duration) summary {
	before := scrape(ctx, l.f.metrics)
	recs, dropped := l.step(ctx, rate, d)
	s := summarize(l.f.class, rate, recs, dropped, d)
	l.outMu.Lock()
	_ = l.out.Encode(s)
	if l.f.metrics != "" {
		_ = l.out.Encode(delta(rate, before, scrape(ctx, l.f.metrics)))
	}
	l.outMu.Unlock()
	return s
}

func runCmd(args []string) error {
	f := newLoadFlags("run")
	rate := f.fs.Float64("rate", 1, "requests per second")
	d := f.fs.Duration("duration", time.Minute, "how long to send")
	if err := f.fs.Parse(args); err != nil {
		return err
	}
	if *rate <= 0 || *d <= 0 {
		return errors.New("-rate and -duration must be positive")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	l, err := f.loader(ctx)
	if err != nil {
		return err
	}
	l.runStep(ctx, *rate, *d)
	return nil
}

func rampCmd(args []string) error {
	f := newLoadFlags("ramp")
	steps := f.fs.String("steps", "1,2,5,10,20", "rates in requests per second, in order")
	d := f.fs.Duration("step", time.Minute, "how long each step sends")
	stopErr := f.fs.Float64("stop-error-pct", 1, "stop after a step with more errors than this, in percent")
	stopP99 := f.fs.Duration("stop-p99", 5*time.Second, "stop after a step whose p99 is above this")
	pause := f.fs.Duration("pause", 10*time.Second, "quiet gap between steps, so one step's tail is not the next one's start")
	if err := f.fs.Parse(args); err != nil {
		return err
	}
	var rates []float64
	for _, s := range strings.Split(*steps, ",") {
		r, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
		if err != nil || r <= 0 {
			return fmt.Errorf("-steps: %q is not a positive rate", s)
		}
		rates = append(rates, r)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	l, err := f.loader(ctx)
	if err != nil {
		return err
	}
	for i, r := range rates {
		if i > 0 {
			select {
			case <-ctx.Done():
			case <-time.After(*pause):
			}
		}
		if ctx.Err() != nil {
			return nil
		}
		s := l.runStep(ctx, r, *d)
		if s.ErrPct > *stopErr || s.P99 > ms(*stopP99) {
			fmt.Fprintf(os.Stderr, "stopping after %g/s: %.2f %% errors, p99 %.0f ms\n", r, s.ErrPct, s.P99)
			return nil
		}
	}
	return nil
}
