package pricing

import (
	"errors"
	"fmt"
	"net/netip"
	"regexp"
	"strings"
)

// KeyStyle is how the table's keys relate to the route names Envoy sends.
type KeyStyle int

const (
	// KeysHTTPRoute: Envoy Gateway names a route "httproute/<ns>/<name>/rule/<i>/match/<j>",
	// and the table is keyed per HTTPRoute, "httproute/<ns>/<name>". What the controller
	// writes; the cluster mode.
	KeysHTTPRoute KeyStyle = iota
	// KeysName: the key is Envoy's route name itself, as written in envoy.yaml. The
	// standalone mode.
	KeysName
	// KeysHost: the key is the request's host: the hostname lower-cased, with no port and
	// no trailing dot (HostKey). For a host that sends no route name, where the proxy
	// routes by host.
	KeysHost
)

// routeName is a route name a table can key on: short, and made of characters that are
// safe in a log line and a metric label.
var routeName = regexp.MustCompile(`^[A-Za-z0-9._:/-]{1,128}$`)

// ParseKeyStyle reads the -route-keys flag.
func ParseKeyStyle(s string) (KeyStyle, error) {
	switch s {
	case "httproute":
		return KeysHTTPRoute, nil
	case "name":
		return KeysName, nil
	}
	return 0, fmt.Errorf("route keys %q: want httproute or name", s)
}

func (k KeyStyle) String() string {
	switch k {
	case KeysName:
		return "name"
	case KeysHost:
		return "host"
	}
	return "httproute"
}

// Key turns what the host sent for the route (Envoy's xds.route_name, a metadata field, or
// the request's authority) into a table key.
func (k KeyStyle) Key(route string) (string, bool) {
	switch k {
	case KeysName:
		return route, routeName.MatchString(route)
	case KeysHost:
		return HostKey(route)
	}
	return RouteKey(route)
}

// check reports why key cannot be a table key in this style.
func (k KeyStyle) check(key string) error {
	switch k {
	case KeysName:
		if !routeName.MatchString(key) {
			return errors.New(`key must be a route name: 1 to 128 characters from A-Z a-z 0-9 . _ : / -`)
		}
		return nil
	case KeysHost:
		// A key no request's host can turn into would never match: say so at load.
		if !canonicalHost(key) {
			return errors.New(`key must be a host as the filter reads it: lower case, no port, no trailing dot (an IPv6 address without brackets)`)
		}
		return nil
	}
	if rk, ok := RouteKey(key + "/"); !ok || rk != key {
		return errors.New(`key must be "httproute/<namespace>/<name>"`)
	}
	return nil
}

// hostName is a host a table can key on. Underscores are not valid in a hostname, but
// they occur, and they are harmless in a log line and a metric label.
var hostName = regexp.MustCompile(`^[a-z0-9._-]{1,128}$`)

// HostKey turns a request's authority ("API.example.com:8443", "[::1]:8080") into a table
// key: the host lower-cased, with the port and a trailing dot dropped, and an IPv6 address
// in its shortest form without brackets. It refuses anything that is not a host and an
// optional port, so userinfo or a stray character never becomes a key.
func HostKey(authority string) (string, bool) {
	host := authority
	if inner, ok := strings.CutPrefix(host, "["); ok {
		addr, port, ok := strings.Cut(inner, "]")
		if !ok || (port != "" && !strings.HasPrefix(port, ":")) {
			return "", false
		}
		a, err := netip.ParseAddr(addr)
		if err != nil || !a.Is6() || a.Zone() != "" {
			return "", false
		}
		return a.String(), true
	}
	host, _, _ = strings.Cut(host, ":")
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	return host, hostName.MatchString(host)
}

// canonicalHost reports whether key is something HostKey returns.
func canonicalHost(key string) bool {
	if strings.Contains(key, ":") {
		a, err := netip.ParseAddr(key)
		return err == nil && a.Is6() && a.Zone() == "" && a.String() == key
	}
	return hostName.MatchString(key) && !strings.HasSuffix(key, ".")
}
