package hand

import (
	"context"
	"errors"
	"net"
	"net/http"
	"slices"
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

// findGate looks up the egress and this machine's networks.
func findGate(ctx context.Context) ([]net.IP, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	egress, err := net.DefaultResolver.LookupIP(ctx, "ip", egressHost)
	if err != nil {
		return nil, err
	}
	interfaces, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	var networks [][]net.Addr
	for _, i := range interfaces {
		addrs, err := i.Addrs()
		if err != nil {
			return nil, err
		}
		networks = append(networks, addrs)
	}
	return gateIPs(egress, networks)
}

// gateIPs gives, of the addresses of each interface, those of the interfaces that
// the egress is not on. It fails where the egress is on none, as then any of them
// could be the way out.
func gateIPs(egress []net.IP, interfaces [][]net.Addr) ([]net.IP, error) {
	var gate []net.IP
	found := false
	for _, addrs := range interfaces {
		var own []net.IP
		out := false
		for _, a := range addrs {
			n, ok := a.(*net.IPNet)
			// Loopback and link-local addresses are on no network of containers.
			if !ok || !n.IP.IsGlobalUnicast() {
				continue
			}
			own = append(own, n.IP)
			out = out || slices.ContainsFunc(egress, n.Contains)
		}
		if out {
			found = true
		} else {
			gate = append(gate, own...)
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
