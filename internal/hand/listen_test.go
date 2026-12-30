package hand

import (
	"net"
	"slices"
	"testing"
)

func TestTheGateIsServedOnEveryNetworkButTheEgresss(t *testing.T) {
	lo := []string{"127.0.0.1/8", "::1/128"}
	wheel := []string{"172.20.0.2/16", "fe80::1/64"}
	out := []string{"172.21.0.2/16", "fd00:21::2/64"}
	for name, c := range map[string]struct {
		egress     []string
		interfaces [][]string
		want       []string // none: nothing is served
	}{
		"the other network":           {[]string{"172.21.0.3"}, [][]string{lo, wheel, out}, []string{"172.20.0.2"}},
		"whatever its order":          {[]string{"fd00:21::3"}, [][]string{out, lo, wheel}, []string{"172.20.0.2"}},
		"no egress on any network":    {[]string{"198.51.100.7"}, [][]string{lo, wheel, out}, nil},
		"an egress on loopback":       {[]string{"127.0.0.1"}, [][]string{lo, wheel, out}, nil},
		"one network, the egress too": {[]string{"172.21.0.3"}, [][]string{lo, out}, nil},
	} {
		var egress []net.IP
		for _, e := range c.egress {
			egress = append(egress, net.ParseIP(e))
		}
		var interfaces [][]net.Addr
		for _, i := range c.interfaces {
			var addrs []net.Addr
			for _, a := range i {
				ip, n, err := net.ParseCIDR(a)
				if err != nil {
					t.Fatal(err)
				}
				addrs = append(addrs, &net.IPNet{IP: ip, Mask: n.Mask})
			}
			interfaces = append(interfaces, addrs)
		}
		ips, err := gateIPs(egress, interfaces)
		var got []string
		for _, ip := range ips {
			got = append(got, ip.String())
		}
		if !slices.Equal(got, c.want) || (err == nil) != (c.want != nil) {
			t.Errorf("%s: %v, %v; want %v", name, got, err, c.want)
		}
	}
}
