package remote

import (
	"testing"
	"time"
)

func TestSelectBestRoute(t *testing.T) {
	ms := time.Millisecond
	cases := []struct {
		name   string
		routes []Route
		want   string
		found  bool
	}{
		{"none", nil, "", false},
		{"all unhealthy", []Route{{Kind: RouteLAN, Address: "a", RTT: ms}}, "", false},
		{"lowest RTT wins over kind", []Route{
			{Kind: RouteLAN, Address: "lan", Healthy: true, RTT: 9 * ms},
			{Kind: RouteSSH, Address: "ssh", Healthy: true, RTT: 3 * ms},
		}, "ssh", true},
		{"unhealthy fast route is skipped", []Route{
			{Kind: RouteLAN, Address: "lan", RTT: ms},
			{Kind: RouteVPN, Address: "vpn", Healthy: true, RTT: 5 * ms},
		}, "vpn", true},
		{"measured beats unmeasured", []Route{
			{Kind: RouteLAN, Address: "lan", Healthy: true},
			{Kind: RouteSSH, Address: "ssh", Healthy: true, RTT: 50 * ms},
		}, "ssh", true},
		{"measured beats negative", []Route{
			{Kind: RouteSSH, Address: "ssh", Healthy: true, RTT: 50 * ms},
			{Kind: RouteLAN, Address: "lan", Healthy: true, RTT: -1},
		}, "ssh", true},
		{"equal RTT falls back to kind", []Route{
			{Kind: RoutePublicURL, Address: "pub", Healthy: true, RTT: 4 * ms},
			{Kind: RouteTailscale, Address: "ts", Healthy: true, RTT: 4 * ms},
		}, "ts", true},
		{"unmeasured routes ordered by kind", []Route{
			{Kind: RouteSSH, Address: "ssh", Healthy: true},
			{Kind: RoutePublicURL, Address: "pub", Healthy: true},
			{Kind: RouteVPN, Address: "vpn", Healthy: true},
			{Kind: RouteTailscale, Address: "ts", Healthy: true},
		}, "ts", true},
		{"unknown kind ranks last", []Route{
			{Kind: "relay", Address: "relay", Healthy: true},
			{Kind: RouteSSH, Address: "ssh", Healthy: true},
		}, "ssh", true},
		{"only unknown kind", []Route{{Kind: "relay", Address: "relay", Healthy: true}}, "relay", true},
		{"full tie keeps the first", []Route{
			{Kind: RouteLAN, Address: "first", Healthy: true, RTT: 2 * ms},
			{Kind: RouteLAN, Address: "second", Healthy: true, RTT: 2 * ms},
		}, "first", true},
	}
	for _, c := range cases {
		got, found := SelectBestRoute(c.routes)
		if found != c.found || got.Address != c.want {
			t.Errorf("%s: got %q %v, want %q %v", c.name, got.Address, found, c.want, c.found)
		}
	}
}

// Every input order yields the same route, so the ordering is a strict weak order.
func TestSelectBestRouteIgnoresInputOrder(t *testing.T) {
	ms := time.Millisecond
	routes := []Route{
		{Kind: RouteLAN, Address: "lan", Healthy: true, RTT: 10 * ms},
		{Kind: RouteTailscale, Address: "ts", Healthy: true},
		{Kind: RouteVPN, Address: "vpn", Healthy: true, RTT: 5 * ms},
		{Kind: RouteSSH, Address: "ssh", Healthy: true, RTT: 5 * ms},
		{Kind: RoutePublicURL, Address: "pub", Healthy: false, RTT: ms},
	}
	var permute func(int)
	permute = func(k int) {
		if k == len(routes) {
			if got, _ := SelectBestRoute(routes); got.Address != "vpn" {
				t.Fatalf("%v chose %s", routes, got.Address)
			}
			return
		}
		for i := k; i < len(routes); i++ {
			routes[k], routes[i] = routes[i], routes[k]
			permute(k + 1)
			routes[k], routes[i] = routes[i], routes[k]
		}
	}
	permute(0)
}
