package controller

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/source"

	"github.com/amoghjay/x402_gateway/api/v1alpha1"
	"github.com/amoghjay/x402_gateway/internal/webbotauth"
)

// Web Bot Auth key directories. Directories fetches the directory of each origin a rules
// policy names in match.signatureAgents, and only those; the Reconciler puts them in the
// price-table ConfigMap, where the filter reads them to verify signatures. The request path
// never fetches.
const (
	directoryTimeout  = 3 * time.Second
	directoryMaxBytes = 64 << 10
	directoryMinTTL   = 5 * time.Minute // the shortest a fetched directory is kept before refreshing
	directoryMaxTTL   = time.Hour       // and the longest; also what no-store or no max-age gets
	directoryRetry    = time.Minute     // after a failure, doubling up to directoryMinTTL
	directoryTick     = time.Second     // how often the loop looks for an origin that is due
)

// Directories keeps the key directory of every origin the rules policies name. It fetches;
// the Reconciler writes: the Reconciler says which origins are named (Name), and when an
// origin's keys or fetch state change, Directories enqueues the policies naming it, whose
// reconcile puts the keys in the ConfigMap and the state in the Compiled condition. So
// status and the ConfigMap keep a single writer.
//
// A failed fetch keeps the keys in force. The Reconciler seeds Directories from the
// ConfigMap, so a controller restart does not stop signatures verifying while the first
// fetch runs.
//
// It runs only on the leader, like the Reconciler.
type Directories struct {
	Client    *http.Client // NewDirectoryClient when nil
	UserAgent string
	Log       *slog.Logger

	now    func() time.Time // tests
	events chan event.GenericEvent
	kick   chan struct{}

	mu    sync.Mutex
	named map[string][]client.ObjectKey // origin → the policies naming it
	dirs  map[string]*directory         // by origin, for named origins
}

// NewDirectories makes a Directories; set its fields before the manager starts.
func NewDirectories() *Directories {
	return &Directories{
		now:    time.Now,
		events: make(chan event.GenericEvent, 64),
		kick:   make(chan struct{}, 1),
		named:  map[string][]client.ObjectKey{},
		dirs:   map[string]*directory{},
	}
}

// Source is the event source the Reconciler watches for key changes.
func (p *Directories) Source() source.Source {
	return source.Channel(p.events, &handler.EnqueueRequestForObject{})
}

// NeedLeaderElection: only the leader fetches.
func (p *Directories) NeedLeaderElection() bool { return true }

// Start fetches until ctx is done.
func (p *Directories) Start(ctx context.Context) error {
	p.Log.Info("fetching the key directories of the signature agents that policy rules name")
	tick := time.NewTicker(directoryTick)
	defer tick.Stop()
	for {
		p.refresh(ctx)
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
		case <-p.kick:
		}
	}
}

// Name replaces the set of named origins, each with the policies naming it. An origin named
// for the first time is fetched at once.
func (p *Directories) Name(named map[string][]client.ObjectKey) {
	p.mu.Lock()
	fresh := false
	for o := range named {
		if _, ok := p.named[o]; !ok {
			fresh = true
		}
	}
	p.named = named
	p.mu.Unlock()
	if fresh {
		select {
		case p.kick <- struct{}{}:
		default:
		}
	}
}

// refresh is one pass of the loop: fetch what is due, and have the policies naming an origin
// reconciled if anything changed.
func (p *Directories) refresh(ctx context.Context) {
	if !p.pollDirectories(ctx) {
		return
	}
	// Keys changed: each naming policy's reconcile rewrites the ConfigMap and its status.
	// Every one is enqueued, not only the changed origin's: there are few.
	p.mu.Lock()
	seen := map[client.ObjectKey]bool{}
	for _, keys := range p.named {
		for _, k := range keys {
			seen[k] = true
		}
	}
	p.mu.Unlock()
	for k := range seen {
		pp := &v1alpha1.PaymentPolicy{}
		pp.Namespace, pp.Name = k.Namespace, k.Name
		select {
		case p.events <- event.GenericEvent{Object: pp}:
		default: // never block the loop: the Reconciler also runs on every policy event
			p.Log.Warn("reconcile queue full; the policy catches up on its next event", "policy", k.String())
		}
	}
}

// directory is one origin's state.
type directory struct {
	dir     *webbotauth.Directory // the last good keys; nil until a fetch works
	fetched time.Time
	err     string // the last fetch's failure; "" when it worked
	next    time.Time
	retry   time.Duration
}

// DirectoryState is what the Reconciler reads about an origin.
type DirectoryState struct {
	Directory *webbotauth.Directory
	Err       string
}

// NewDirectoryClient is the HTTP client for directories: no redirects (a 3xx is a failure),
// a 3 s budget, and no connection to a loopback, private, link-local or otherwise
// non-public address, since a policy chooses the origins.
func NewDirectoryClient() *http.Client {
	dialer := &net.Dialer{Timeout: directoryTimeout, Control: refusePrivate}
	tr := &http.Transport{
		DialContext:           dialer.DialContext,
		TLSHandshakeTimeout:   directoryTimeout,
		ResponseHeaderTimeout: directoryTimeout,
		MaxIdleConns:          4,
		IdleConnTimeout:       90 * time.Second,
	}
	return &http.Client{
		Transport:     tr,
		Timeout:       directoryTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// refusePrivate runs on the resolved address, so a public name that resolves inside the
// cluster is refused too.
func refusePrivate(_, address string, _ syscall.RawConn) error {
	ap, err := netip.ParseAddrPort(address)
	if err != nil {
		return err
	}
	ip := ap.Addr().Unmap()
	if !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() {
		return fmt.Errorf("refusing to fetch a key directory from non-public address %s", ip)
	}
	for _, n := range nonPublic {
		if n.Contains(ip) {
			return fmt.Errorf("refusing to fetch a key directory from non-public address %s", ip)
		}
	}
	return nil
}

// nonPublic is the ranges Go still calls global unicast that are not on the public internet.
// GKE lets a cluster put Pods and Services in 100.64.0.0/10 and 240.0.0.0/4.
var nonPublic = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),     // this network
	netip.MustParsePrefix("100.64.0.0/10"), // carrier-grade NAT
	netip.MustParsePrefix("192.0.0.0/24"),  // IETF protocol assignments
	netip.MustParsePrefix("198.18.0.0/15"), // benchmarking
	netip.MustParsePrefix("240.0.0.0/4"),   // reserved (class E)
	netip.MustParsePrefix("64:ff9b::/96"),  // NAT64: an IPv4 address in IPv6 form
	netip.MustParsePrefix("64:ff9b:1::/48"),
}

// fetchDirectory GETs an origin's directory. It returns the keys and how long to keep them.
func (p *Directories) fetchDirectory(ctx context.Context, origin string) (*webbotauth.Directory, time.Duration, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, origin+webbotauth.DirectoryPath, nil)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Accept", "application/http-message-signatures-directory+json, application/json")
	if p.UserAgent != "" {
		req.Header.Set("User-Agent", p.UserAgent)
	}
	if p.Client == nil { // only the loop fetches, so no lock is needed
		p.Client = NewDirectoryClient()
	}
	resp, err := p.Client.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, 0, fmt.Errorf("%s answered %d", req.URL, resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, directoryMaxBytes+1))
	if err != nil {
		return nil, 0, err
	}
	if len(body) > directoryMaxBytes {
		return nil, 0, fmt.Errorf("%s: directory larger than %d bytes", req.URL, directoryMaxBytes)
	}
	dir, err := webbotauth.ParseDirectory(body)
	if err != nil {
		return nil, 0, fmt.Errorf("%s: %w", req.URL, err)
	}
	return dir, directoryTTL(resp.Header.Get("Cache-Control")), nil
}

// directoryTTL keeps a directory for its max-age, between 5 minutes and an hour. no-store,
// no-cache or no max-age get the hour: keys must be held to verify at all.
func directoryTTL(cc string) time.Duration {
	for _, d := range strings.Split(cc, ",") {
		name, val, _ := strings.Cut(strings.TrimSpace(strings.ToLower(d)), "=")
		if name != "max-age" {
			continue
		}
		s, err := strconv.Atoi(strings.Trim(val, `"`))
		if err != nil || s < 0 {
			break
		}
		return min(max(time.Duration(s)*time.Second, directoryMinTTL), directoryMaxTTL)
	}
	return directoryMaxTTL
}

// pollDirectories fetches each named origin that is due, drops origins no policy names any
// more, and reports whether any origin's state changed.
func (p *Directories) pollDirectories(ctx context.Context) bool {
	p.mu.Lock()
	named := slices.Collect(maps.Keys(p.named))
	changed := false
	for o := range p.dirs {
		if _, ok := p.named[o]; !ok {
			delete(p.dirs, o)
			changed = true
		}
	}
	now := p.now()
	var due []string
	for _, o := range named {
		d := p.dirs[o]
		if d == nil {
			d = &directory{}
			p.dirs[o] = d
		}
		if !now.Before(d.next) {
			due = append(due, o)
		}
	}
	p.mu.Unlock()

	slices.Sort(due)
	for _, o := range due {
		if ctx.Err() != nil {
			return changed
		}
		dir, ttl, err := p.fetchDirectory(ctx, o)
		p.mu.Lock()
		d, ok := p.dirs[o]
		if ok {
			before := directoryFingerprint(d)
			now := p.now()
			if err != nil {
				// A failed fetch keeps the keys in force (WG draft §6.10) and retries sooner.
				d.err = err.Error()
				d.retry = min(max(2*d.retry, directoryRetry), directoryMinTTL)
				d.next = now.Add(d.retry)
				p.Log.Error("key directory fetch failed; keeping the keys in force", "origin", o, "err", err, "keys", keyCount(d.dir))
			} else {
				d.dir, d.fetched, d.err, d.retry, d.next = dir, now, "", 0, now.Add(ttl)
				p.Log.Debug("key directory fetched", "origin", o, "keys", len(dir.Keys), "ttl", ttl)
			}
			changed = changed || directoryFingerprint(d) != before
		}
		p.mu.Unlock()
	}
	return changed
}

func keyCount(d *webbotauth.Directory) int {
	if d == nil {
		return 0
	}
	return len(d.Keys)
}

// directoryFingerprint changes when what the Reconciler writes or reports changes.
func directoryFingerprint(d *directory) string {
	var b strings.Builder
	b.WriteString(d.err)
	if d.dir != nil {
		for _, k := range d.dir.Keys {
			fmt.Fprintf(&b, "|%s %s %s %d %d", k.Kid, k.Thumbprint, k.X, k.NotBefore, k.Expires)
		}
	}
	return b.String()
}

// Directory returns an origin's state; ok is false for an origin nothing is held for.
func (p *Directories) Directory(origin string) (DirectoryState, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	d, ok := p.dirs[origin]
	if !ok {
		return DirectoryState{}, false
	}
	return DirectoryState{Directory: d.dir, Err: d.err}, true
}

// Seed offers keys read back from the ConfigMap after a restart, so signatures keep
// verifying while the first fetch runs. Taken only for a named origin, when no keys are held
// for it yet.
func (p *Directories) Seed(origin string, dir *webbotauth.Directory) {
	if dir == nil || len(dir.Keys) == 0 {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	d := p.dirs[origin]
	if d == nil {
		if _, ok := p.named[origin]; !ok {
			return
		}
		d = &directory{}
		p.dirs[origin] = d
	}
	if d.dir == nil {
		d.dir = dir
	}
}

// Origins lists every named origin, sorted.
func (p *Directories) Origins() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Sorted(maps.Keys(p.named))
}

// FetchOnce fetches each origin's key directory a single time, with the same client and
// limits the controller's loop uses: for `x402-controller compile`, which has no loop. The
// directories that could be fetched are returned with the first error.
func FetchOnce(ctx context.Context, origins []string, userAgent string) (map[string]*webbotauth.Directory, error) {
	p := NewDirectories()
	p.UserAgent = userAgent
	out := map[string]*webbotauth.Directory{}
	var first error
	for _, o := range origins {
		dir, _, err := p.fetchDirectory(ctx, o)
		if err != nil {
			if first == nil {
				first = fmt.Errorf("key directory of %s: %w", o, err)
			}
			continue
		}
		out[o] = dir
	}
	return out, first
}
