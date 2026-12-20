package remote

import (
	"slices"
	"time"
)

// RouteKind is one way to reach a machine (RMT-04).
type RouteKind string

const (
	RouteLAN       RouteKind = "lan"
	RouteTailscale RouteKind = "tailscale"
	RouteVPN       RouteKind = "vpn"
	RoutePublicURL RouteKind = "public_url"
	RouteSSH       RouteKind = "ssh"
)

// routeOrder breaks ties between routes, most preferred first.
var routeOrder = []RouteKind{RouteLAN, RouteTailscale, RouteVPN, RoutePublicURL, RouteSSH}

// Route is the latest probe of one address. RTT zero or below means not yet measured.
type Route struct {
	Kind        RouteKind
	Address     string
	Healthy     bool
	RTT         time.Duration
	LastChecked time.Time
}

// SelectBestRoute picks among healthy routes. A measured route beats an
// unmeasured one and a shorter round trip beats a longer one. Otherwise the
// kind decides: LAN, Tailscale, VPN, public URL, SSH, then unknown kinds.
// Remaining ties keep the earlier route.
func SelectBestRoute(routes []Route) (Route, bool) {
	var best Route
	found := false
	for _, r := range routes {
		if r.Healthy && (!found || better(r, best)) {
			best, found = r, true
		}
	}
	return best, found
}

func better(a, b Route) bool {
	if measured := a.RTT > 0; measured != (b.RTT > 0) {
		return measured
	}
	if a.RTT > 0 && a.RTT != b.RTT {
		return a.RTT < b.RTT
	}
	return rank(a.Kind) < rank(b.Kind)
}

func rank(k RouteKind) int {
	if i := slices.Index(routeOrder, k); i >= 0 {
		return i
	}
	return len(routeOrder)
}
