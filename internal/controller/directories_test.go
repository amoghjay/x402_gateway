package controller

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/amoghjay/x402_gateway/internal/webbotauth"
)

// The RFC 9421 B.1.4 test key's public half and thumbprint.
const (
	dirKeyX     = "JrQLj5P_89iXES9-vFgrIy29clF9CC_oPPsw3c5D0bs"
	dirKeyThumb = "poqkLGiymh_W0uP6PZFw-dvez3QJT5SolqXBCW38r0U"
)

// fakeDirectory serves a key directory over TLS and counts its requests.
type fakeDirectory struct {
	*httptest.Server
	mu     sync.Mutex
	status int    // non-zero: answer this instead
	body   string // the directory
	cache  string // Cache-Control
	hits   int
}

func newFakeDirectory(t *testing.T) *fakeDirectory {
	t.Helper()
	f := &fakeDirectory{body: `{"keys":[{"kty":"OKP","crv":"Ed25519","x":"` + dirKeyX + `"}]}`, cache: "max-age=600"}
	f.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.hits++
		if r.URL.Path != webbotauth.DirectoryPath {
			http.NotFound(w, r)
			return
		}
		switch f.status {
		case 0:
		case http.StatusFound:
			http.Redirect(w, r, "https://elsewhere.example/keys", http.StatusFound)
			return
		default:
			w.WriteHeader(f.status)
			return
		}
		w.Header().Set("Content-Type", "application/http-message-signatures-directory+json")
		w.Header().Set("Cache-Control", f.cache)
		_, _ = w.Write([]byte(f.body))
	}))
	t.Cleanup(f.Close)
	return f
}

func (f *fakeDirectory) set(status int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.status = status
}

func (f *fakeDirectory) requests() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.hits
}

// client is the test server's client with NewDirectoryClient's redirect rule. The address
// rule is tested on its own: the test server is on loopback.
func (f *fakeDirectory) client() *http.Client {
	c := f.Client()
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return c
}

// dirTest drives a Directories by hand: a clock the test moves, and the loop run one pass
// at a time.
type dirTest struct {
	p     *Directories
	clock time.Time
}

func newDirTest(t *testing.T, c *http.Client) *dirTest {
	t.Helper()
	dt := &dirTest{clock: time.Unix(1_760_000_000, 0)}
	dt.p = NewDirectories()
	dt.p.Client, dt.p.UserAgent = c, "x402-controller/test"
	dt.p.Log = slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError + 4}))
	dt.p.now = func() time.Time { return dt.clock }
	return dt
}

// step advances the clock and runs one pass of the loop; it returns the policies enqueued
// for reconciling.
func (dt *dirTest) step(d time.Duration) []string {
	dt.clock = dt.clock.Add(d)
	dt.p.refresh(context.Background())
	var out []string
	for {
		select {
		case e := <-dt.p.events:
			out = append(out, e.Object.GetNamespace()+"/"+e.Object.GetName())
		default:
			return out
		}
	}
}

func named(origin string, policies ...string) map[string][]client.ObjectKey {
	var keys []client.ObjectKey
	for _, p := range policies {
		ns, name, _ := strings.Cut(p, "/")
		keys = append(keys, client.ObjectKey{Namespace: ns, Name: name})
	}
	return map[string][]client.ObjectKey{origin: keys}
}

func TestDirectoriesFetchesNamedOrigins(t *testing.T) {
	fd := newFakeDirectory(t)
	other := newFakeDirectory(t) // a directory no policy names
	origin := fd.URL             // https://127.0.0.1:port
	dt := newDirTest(t, fd.client())

	// Nothing named: nothing fetched, nothing enqueued.
	if got := dt.step(0); len(got) != 0 || fd.requests() != 0 {
		t.Fatalf("with nothing named: enqueued %v, %d fetches", got, fd.requests())
	}

	dt.p.Name(named(origin, "shop/metered"))
	select {
	case <-dt.p.kick:
	default:
		t.Fatal("a newly named origin did not wake the loop")
	}
	if got := dt.step(0); len(got) != 1 || got[0] != "shop/metered" {
		t.Fatalf("enqueued %v after the first fetch", got)
	}
	st, ok := dt.p.Directory(origin)
	if !ok || st.Err != "" || st.Directory == nil || len(st.Directory.Keys) != 1 || st.Directory.Keys[0].Thumbprint != dirKeyThumb {
		t.Fatalf("directory %+v %v", st, ok)
	}
	if o := dt.p.Origins(); len(o) != 1 || o[0] != origin {
		t.Fatalf("origins %v", o)
	}
	if other.requests() != 0 {
		t.Fatal("fetched a directory no policy names")
	}

	// Kept for its max-age (10 minutes): no refetch before, and nothing to reconcile.
	if got := dt.step(5 * time.Minute); len(got) != 0 || fd.requests() != 1 {
		t.Fatalf("inside the max-age: enqueued %v, %d fetches", got, fd.requests())
	}
	// Naming it again (every reconcile does) neither refetches nor wakes the loop.
	dt.p.Name(named(origin, "shop/metered"))
	select {
	case <-dt.p.kick:
		t.Fatal("an origin already held woke the loop")
	default:
	}

	// A failed refresh keeps the keys in force, reports the failure, and retries in a minute.
	fd.set(http.StatusInternalServerError)
	if got := dt.step(6 * time.Minute); len(got) == 0 {
		t.Fatal("a failure enqueued nothing: the status would not say so")
	}
	st, _ = dt.p.Directory(origin)
	if st.Directory == nil || len(st.Directory.Keys) != 1 || !strings.Contains(st.Err, "500") {
		t.Fatalf("after a failure %+v", st)
	}
	dt.step(30 * time.Second)
	if n := fd.requests(); n != 2 {
		t.Fatalf("%d fetches; the retry is a minute after a failure", n)
	}

	// A redirect is a failure, not followed.
	fd.set(http.StatusFound)
	dt.step(2 * time.Minute)
	if st, _ = dt.p.Directory(origin); !strings.Contains(st.Err, "302") || st.Directory == nil {
		t.Fatalf("after a redirect %+v", st)
	}

	// Back: fresh keys, no error.
	fd.set(0)
	dt.step(5 * time.Minute)
	if st, _ = dt.p.Directory(origin); st.Err != "" || st.Directory == nil {
		t.Fatalf("recovered %+v", st)
	}

	// No policy names the origin any more: its directory is dropped.
	dt.p.Name(map[string][]client.ObjectKey{})
	dt.step(time.Hour)
	if _, ok := dt.p.Directory(origin); ok {
		t.Fatal("an origin no policy names is still held")
	}
	if n := fd.requests(); n != 4 {
		t.Fatalf("%d fetches in all, want 4: none for an origin that is no longer named", n)
	}
}

// A directory larger than the cap, or one that is not a directory, is a failed fetch.
func TestDirectoriesRefusesBadDirectories(t *testing.T) {
	fd := newFakeDirectory(t)
	dt := newDirTest(t, fd.client())
	dt.p.Name(named(fd.URL, "shop/metered"))
	for what, body := range map[string]string{
		"too large": `{"keys":[],"pad":"` + strings.Repeat("x", directoryMaxBytes) + `"}`,
		"not JSON":  `<html>`,
	} {
		fd.mu.Lock()
		fd.body = body
		fd.mu.Unlock()
		dt.step(time.Hour)
		if st, _ := dt.p.Directory(fd.URL); st.Err == "" || st.Directory != nil {
			t.Errorf("%s: %+v", what, st)
		}
	}
}

func TestDirectoriesSeed(t *testing.T) {
	dt := newDirTest(t, nil)
	dir := &webbotauth.Directory{Keys: []webbotauth.Key{{Thumbprint: dirKeyThumb, X: dirKeyX}}}

	dt.p.Seed("https://agent.example", dir)
	if _, ok := dt.p.Directory("https://agent.example"); ok {
		t.Fatal("seeded an origin no policy names")
	}
	dt.p.Name(named("https://agent.example", "shop/metered"))
	dt.p.Seed("https://agent.example", dir)
	if st, ok := dt.p.Directory("https://agent.example"); !ok || st.Directory != dir {
		t.Fatalf("seed not taken: %+v %v", st, ok)
	}
	dt.p.Seed("https://agent.example", &webbotauth.Directory{Keys: []webbotauth.Key{{X: "other"}}})
	if st, _ := dt.p.Directory("https://agent.example"); st.Directory != dir {
		t.Fatal("a seed replaced keys already held")
	}
}

func TestDirectoryTTL(t *testing.T) {
	for cc, want := range map[string]time.Duration{
		"":                          time.Hour,
		"no-store, no-transform":    time.Hour,
		"public, max-age=3600":      time.Hour,
		"max-age=86400":             time.Hour,
		"max-age=600":               10 * time.Minute,
		"max-age=10":                5 * time.Minute,
		`Max-Age="900", public`:     15 * time.Minute,
		"max-age=nonsense":          time.Hour,
		"s-maxage=60, max-age=1200": 20 * time.Minute,
	} {
		if got := directoryTTL(cc); got != want {
			t.Errorf("directoryTTL(%q) = %v, want %v", cc, got, want)
		}
	}
}

func TestRefusePrivate(t *testing.T) {
	for addr, refused := range map[string]bool{
		"127.0.0.1:443":         true,
		"10.1.2.3:443":          true,
		"172.16.0.1:443":        true,
		"192.168.1.1:443":       true,
		"169.254.169.254:80":    true, // cloud metadata
		"100.64.0.10:443":       true,
		"0.0.0.0:443":           true,
		"0.1.2.3:443":           true,
		"240.0.0.10:443":        true, // class E, a GKE Pod range option
		"198.18.0.1:443":        true,
		"192.0.0.8:443":         true,
		"[64:ff9b::a00:1]:443":  true, // NAT64 for 10.0.0.1
		"[::1]:443":             true,
		"[fd00::1]:443":         true,
		"[fe80::1]:443":         true,
		"[::ffff:10.0.0.1]:443": true,
		"8.8.8.8:443":           false,
		"[2001:4860::8888]:443": false,
	} {
		if err := refusePrivate("tcp", addr, nil); (err != nil) != refused {
			t.Errorf("refusePrivate(%s) = %v, want refused %v", addr, err, refused)
		}
	}
}
