package extproc

import (
	"fmt"

	extprocv3 "github.com/envoyproxy/go-control-plane/envoy/service/ext_proc/v3"
	"google.golang.org/protobuf/types/known/structpb"
)

// RouteSource is where the filter reads a request's route from. Envoy sends the matched
// route's name; other hosts of the ext_proc protocol do not, so the route can also come
// from metadata the host attaches, or from the request's host. The source is chosen by
// the operator and never falls back to another: a fallback would quietly move a
// misconfigured Envoy onto the Host header, which the client controls.
type RouteSource int

const (
	// RouteFromXDS: Envoy's xds.route_name attribute.
	RouteFromXDS RouteSource = iota
	// RouteFromHost: the request's authority. Safe only where the proxy routes by host as
	// well, so a request naming another host never reaches this backend.
	RouteFromHost
	// RouteFromMetadata: the string field "route" in the request's metadata_context, which
	// the proxy sets (per extension on a Google Cloud load balancer; from route metadata on
	// Envoy).
	RouteFromMetadata
)

// routeMetadataField is the metadata field RouteFromMetadata reads.
const routeMetadataField = "route"

// Attributes the filter reads. Envoy sends the peer as source.address ("ip:port"); Google
// Cloud's load balancers send source.ip.
const (
	routeNameAttr     = "xds.route_name"
	sourceAddressAttr = "source.address"
	sourceIPAttr      = "source.ip"
)

// ParseRouteSource reads the -route-from flag.
func ParseRouteSource(s string) (RouteSource, error) {
	switch s {
	case "xds":
		return RouteFromXDS, nil
	case "host":
		return RouteFromHost, nil
	case "metadata":
		return RouteFromMetadata, nil
	}
	return 0, fmt.Errorf("route source %q: want xds, host or metadata", s)
}

func (r RouteSource) String() string {
	switch r {
	case RouteFromHost:
		return "host"
	case RouteFromMetadata:
		return "metadata"
	}
	return "xds"
}

// hint says what to check when the source gave no usable route.
func (r RouteSource) hint() string {
	switch r {
	case RouteFromHost:
		return "the request has no usable :authority (a hostname, or an address, and an optional port)"
	case RouteFromMetadata:
		return `check that the proxy sends a string field "route" in the ext_proc metadata_context, with the same value in every namespace that carries it`
	}
	return `check that the proxy sends the "xds.route_name" attribute (Envoy Gateway: the EnvoyExtensionPolicy's processingMode.request.attributes; plain Envoy: a named route and the ext_proc filter's request_attributes)`
}

// routeOf reads the request's route from the configured source: "" when it is absent or
// ambiguous, which the caller fails closed on.
func (s *Server) routeOf(req *extprocv3.ProcessingRequest, h map[string]string) string {
	switch s.routeFrom {
	case RouteFromHost:
		if a := h[":authority"]; a != "" {
			return a
		}
		return h["host"]
	case RouteFromMetadata:
		return field(req.GetMetadataContext().GetFilterMetadata(), routeMetadataField)
	}
	return attribute(req, routeNameAttr)
}

// remoteAddr is the downstream peer's address, under either host's attribute name.
func remoteAddr(req *extprocv3.ProcessingRequest) string {
	if a := attribute(req, sourceAddressAttr); a != "" {
		return a
	}
	return attribute(req, sourceIPAttr)
}

// attribute reads one request attribute. Envoy puts attributes in a flat Struct under the
// ext_proc filter's name, one field per attribute, keyed by the attribute's full name, and
// leaves out an attribute it cannot evaluate (Envoy 1.39, ext_proc/matching_utils.cc).
// Other hosts use their own namespace, so every namespace is read.
func attribute(req *extprocv3.ProcessingRequest, name string) string {
	return field(req.GetAttributes(), name)
}

// field finds a string field by name across namespaces. Namespaces that carry it must
// agree: map order is not stable, so two different values have no first one to prefer,
// and the answer is "" (absent), never a pick.
func field(spaces map[string]*structpb.Struct, name string) string {
	found := ""
	for _, space := range spaces {
		v := space.GetFields()[name].GetStringValue()
		if v == "" {
			continue
		}
		if found != "" && v != found {
			return ""
		}
		found = v
	}
	return found
}
