package hand

import (
	"encoding/binary"
	"fmt"
	"net"
	"slices"
	"testing"
)

// route gives the line of /proc/net/route for a network, reached by way of via.
func route(t *testing.T, network, via string) string {
	_, n, err := net.ParseCIDR(network)
	if err != nil {
		t.Fatal(err)
	}
	hex := func(b []byte) string { return fmt.Sprintf("%08X", binary.NativeEndian.Uint32(b)) }
	return "eth0\t" + hex(n.IP.To4()) + "\t" + hex(net.ParseIP(via).To4()) + "\t0001\t0\t0\t0\t" + hex(n.Mask) + "\t0\t0\t0\n"
}

func TestTheGateIsServedOnEveryNetworkButTheEgresss(t *testing.T) {
	const head = "Iface\tDestination\tGateway\tFlags\tRefCnt\tUse\tMetric\tMask\tMTU\tWindow\tIRTT\n"
	wheel := route(t, "172.20.0.0/16", "0.0.0.0")
	out := route(t, "172.21.0.0/16", "0.0.0.0")
	// Neither is a network this machine is on.
	others := route(t, "0.0.0.0/0", "172.21.0.1") + route(t, "198.51.100.0/24", "172.21.0.1")
	for name, c := range map[string]struct {
		egress string
		routes string
		want   []string // none: nothing is served
	}{
		"the other network":           {"172.21.0.3", others + wheel + out, []string{"172.20.0.0/16"}},
		"whatever its order":          {"172.21.0.3", out + wheel, []string{"172.20.0.0/16"}},
		"the egress behind a router":  {"198.51.100.7", others + wheel + out, nil},
		"an egress on loopback":       {"127.0.0.1", wheel + out, nil},
		"one network, the egress too": {"172.21.0.3", others + out, nil},
	} {
		networks, err := gateNetworks([]net.IP{net.ParseIP(c.egress)}, head+c.routes)
		var got []string
		for _, n := range networks {
			got = append(got, n.String())
		}
		if !slices.Equal(got, c.want) || (err == nil) != (c.want != nil) {
			t.Errorf("%s: %v, %v; want %v", name, got, err, c.want)
		}
	}
}
