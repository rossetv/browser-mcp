package hand

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	port     = "7000"
	loopback = "127.0.0.1:" + port // where the health check asks
	// egressHost is the name Chrome's policy gives the proxy: the network it is on is the one out.
	egressHost = "egress"
)

// serveGate serves the gate on every network of this machine but the one to the egress.
// Until those can be told apart it serves none of them.
func (h *hand) serveGate(ctx context.Context, server *http.Server, served chan<- error) {
	serve := func(l net.Listener) {
		select {
		case served <- server.Serve(l):
		default: // one end is enough to end Run
		}
	}
	var said string
	for {
		ips, err := findGate(ctx)
		if err == nil {
			for _, ip := range ips {
				l, err := net.Listen("tcp", net.JoinHostPort(ip.String(), port))
				if err != nil {
					served <- err
					return
				}
				h.Log.Info("serving the gate", "address", l.Addr())
				go serve(l)
			}
			return
		}
		if err.Error() != said {
			said = err.Error()
			h.Log.Warn("not serving the gate yet", "reason", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(h.retry):
		}
	}
}

// findGate looks up the egress and gives this machine's address on each other network.
func findGate(ctx context.Context) ([]net.IP, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	egress, err := net.DefaultResolver.LookupIP(ctx, "ip4", egressHost)
	if err != nil {
		return nil, err
	}
	// The routes say which networks this machine is on: the socket that lists its
	// interfaces is one the container may not open.
	routes, err := os.ReadFile("/proc/net/route")
	if err != nil {
		return nil, err
	}
	networks, err := gateNetworks(egress, string(routes))
	if err != nil {
		return nil, err
	}
	var ips []net.IP
	for _, n := range networks {
		ip, err := addressOn(n)
		if err != nil {
			return nil, err
		}
		ips = append(ips, ip)
	}
	return ips, nil
}

// gateNetworks gives, of the networks the routes of /proc/net/route lead to with
// no router between, those the egress is not on. It fails where the egress is on
// none, as then any of them could be the way out.
func gateNetworks(egress []net.IP, routes string) ([]*net.IPNet, error) {
	// An address stands there as this processor reads its four bytes, in hex.
	address := func(field string) (net.IP, error) {
		v, err := strconv.ParseUint(field, 16, 32)
		return binary.NativeEndian.AppendUint32(nil, uint32(v)), err
	}
	var gate []*net.IPNet
	found := false
	for line := range strings.Lines(routes) {
		// Iface Destination Gateway Flags RefCnt Use Metric Mask
		f := strings.Fields(line)
		if len(f) < 8 || f[0] == "Iface" || f[2] != "00000000" || f[7] == "00000000" {
			continue
		}
		ip, err := address(f[1])
		if err != nil {
			return nil, err
		}
		mask, err := address(f[7])
		if err != nil {
			return nil, err
		}
		n := &net.IPNet{IP: ip, Mask: net.IPMask(mask)}
		if slices.ContainsFunc(egress, n.Contains) {
			found = true
		} else {
			gate = append(gate, n)
		}
	}
	switch {
	case !found:
		return nil, errors.New("the egress is on none of this machine's networks")
	case len(gate) == 0:
		return nil, errors.New("this machine has no network but the egress's")
	}
	return gate, nil
}

// addressOn gives this machine's address on a network it is on. Connecting a UDP
// socket sends nothing, and picks the address it would send from.
func addressOn(n *net.IPNet) (net.IP, error) {
	other := slices.Clone(n.IP)
	other[len(other)-1]++
	c, err := net.Dial("udp4", net.JoinHostPort(other.String(), port))
	if err != nil {
		return nil, err
	}
	defer func() { _ = c.Close() }()
	ip := c.LocalAddr().(*net.UDPAddr).IP
	if !n.Contains(ip) {
		return nil, fmt.Errorf("no address of this machine's on %v", n)
	}
	return ip, nil
}
