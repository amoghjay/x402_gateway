package extproc

import (
	"strings"
	"testing"

	corev3 "github.com/envoyproxy/go-control-plane/envoy/config/core/v3"
	extprocv3 "github.com/envoyproxy/go-control-plane/envoy/service/ext_proc/v3"
	"google.golang.org/protobuf/types/known/structpb"

	"github.com/amoghjay/x402_gateway/internal/chain"
	"github.com/amoghjay/x402_gateway/internal/metrics"
	"github.com/amoghjay/x402_gateway/internal/pricing"
)

// Hosts of the ext_proc protocol other than Envoy send no route name: the route then comes
// from the request's host, or from metadata the proxy attaches.

func keyedTable(t *testing.T, key string, keys pricing.KeyStyle) *pricing.Store {
	t.Helper()
	b := strings.Replace(exampleTable(t), "httproute/demo/httpbin", key, 1)
	p, err := pricing.ParseKeys([]byte(b), keys, chain.BaseSepolia)
	if err != nil {
		t.Fatal(err)
	}
	s := pricing.NewStore()
	s.Set(p)
	return s
}

// outcome is the immediate response's decision, or "continue".
func outcome(resp *extprocv3.ProcessingResponse) string {
	ir := resp.GetImmediateResponse()
	if ir == nil {
		return "continue"
	}
	return strings.TrimPrefix(ir.GetDetails(), "x402_")
}

func TestRouteFromHost(t *testing.T) {
	s := NewServer(discard(), 0, keyedTable(t, "api.example.com", pricing.KeysHost)).
		WithRouteKeys(pricing.KeysHost).WithRouteSource(RouteFromHost).RefuseUnpriced(true)
	conn := serve(t, s)

	for _, c := range []struct {
		name, authority, want string
	}{
		{"the priced host", "api.example.com", "payment_required"},
		{"any case, a port, a trailing dot", "API.Example.com.:8443", "payment_required"},
		{"a host the table does not list", "made-up.example.com", string(UnpricedRefused)},
		{"userinfo is not a host", "api.example.com@evil.example", string(NoRouteAttribute)},
		{"no authority", "", string(NoRouteAttribute)},
	} {
		// The xds route name is sent too, and names a priced key: it must not be read.
		req := requestHeaders("api.example.com", ":authority", c.authority)
		if got := outcome(roundTrip(t, open(t, conn), req)); got != c.want {
			t.Errorf("%s (%q): %s, want %s", c.name, c.authority, got, c.want)
		}
	}

	// HTTP/1 through a host that sends no :authority.
	req := requestHeaders("", ":authority", "", "host", "api.example.com")
	if got := outcome(roundTrip(t, open(t, conn), req)); got != "payment_required" {
		t.Errorf("host header: %s, want the 402", got)
	}

	// The client picks the host, so a refused one must not become a metric label.
	mfs, err := metrics.Registry.Gather()
	if err != nil {
		t.Fatal(err)
	}
	counted := false
	for _, mf := range mfs {
		if strings.Contains(mf.String(), "made-up.example.com") {
			t.Errorf("a refused host is a metric label in %s", mf.GetName())
		}
		counted = counted || strings.Contains(mf.String(), `value:"api.example.com"`)
	}
	if !counted {
		t.Error("the priced host is not a metric label: the check above saw no decisions")
	}
}

func TestRouteFromMetadata(t *testing.T) {
	s := NewServer(discard(), 0, keyedTable(t, "paid", pricing.KeysName)).
		WithRouteKeys(pricing.KeysName).WithRouteSource(RouteFromMetadata).RefuseUnpriced(true)
	conn := serve(t, s)
	route := func(v string) *structpb.Struct {
		return &structpb.Struct{Fields: map[string]*structpb.Value{"route": structpb.NewStringValue(v)}}
	}

	for _, c := range []struct {
		name string
		md   map[string]*structpb.Struct
		want string
	}{
		{"one namespace", map[string]*structpb.Struct{"com.google.lb_traffic_extension.x402": route("paid")}, "payment_required"},
		{"two namespaces that agree", map[string]*structpb.Struct{"a": route("paid"), "b": route("paid")}, "payment_required"},
		{"two that disagree", map[string]*structpb.Struct{"a": route("paid"), "b": route("free")}, string(NoRouteAttribute)},
		{"an unlisted route", map[string]*structpb.Struct{"a": route("other")}, string(UnpricedRefused)},
		{"no route field", map[string]*structpb.Struct{"a": {Fields: map[string]*structpb.Value{"x": structpb.NewStringValue("paid")}}}, string(NoRouteAttribute)},
		{"not a string", map[string]*structpb.Struct{"a": {Fields: map[string]*structpb.Value{"route": structpb.NewNumberValue(1)}}}, string(NoRouteAttribute)},
		{"no metadata", nil, string(NoRouteAttribute)},
	} {
		// As above, the xds route name must not be read.
		req := requestHeaders("paid")
		if c.md != nil {
			req.MetadataContext = &corev3.Metadata{FilterMetadata: c.md}
		}
		if got := outcome(roundTrip(t, open(t, conn), req)); got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
}

// The default source is Envoy's route name, wherever the host puts its attributes.
func TestRouteFromXDSAnyNamespace(t *testing.T) {
	s := NewServer(discard(), 0, keyedTable(t, "paid", pricing.KeysName)).WithRouteKeys(pricing.KeysName).RefuseUnpriced(true)
	req := requestHeaders("")
	req.Attributes = map[string]*structpb.Struct{"some.other.host": {Fields: map[string]*structpb.Value{
		routeNameAttr: structpb.NewStringValue("paid"),
	}}}
	// Metadata and the host are not read in this mode.
	req.MetadataContext = &corev3.Metadata{FilterMetadata: map[string]*structpb.Struct{"a": {Fields: map[string]*structpb.Value{"route": structpb.NewStringValue("other")}}}}
	if got := outcome(roundTrip(t, open(t, serve(t, s)), req)); got != "payment_required" {
		t.Errorf("attribute under another namespace: %s, want the 402", got)
	}
}

func TestRemoteAddr(t *testing.T) {
	attrs := func(ns, name, v string) map[string]*structpb.Struct {
		return map[string]*structpb.Struct{ns: {Fields: map[string]*structpb.Value{name: structpb.NewStringValue(v)}}}
	}
	both := attrs(attributesKey, sourceAddressAttr, "203.0.113.5:4711")
	both[attributesKey].Fields[sourceIPAttr] = structpb.NewStringValue("198.51.100.7")
	for _, c := range []struct {
		name  string
		attrs map[string]*structpb.Struct
		want  string
	}{
		{"Envoy's source.address", attrs(attributesKey, sourceAddressAttr, "203.0.113.5:4711"), "203.0.113.5:4711"},
		{"Google's source.ip", attrs("com.google.lb", sourceIPAttr, "203.0.113.5"), "203.0.113.5"},
		{"both: the address wins", both, "203.0.113.5:4711"},
		{"neither", nil, ""},
	} {
		if got := remoteAddr(&extprocv3.ProcessingRequest{Attributes: c.attrs}); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

func TestParseRouteSource(t *testing.T) {
	for _, s := range []string{"xds", "host", "metadata"} {
		if r, err := ParseRouteSource(s); err != nil || r.String() != s {
			t.Errorf("ParseRouteSource(%q) = %v, %v", s, r, err)
		}
	}
	if _, err := ParseRouteSource("auto"); err == nil {
		t.Error("ParseRouteSource took an unknown source")
	}
}
