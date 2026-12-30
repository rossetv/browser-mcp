package hand

import (
	"context"
	"fmt"
	"net"
	"slices"
	"time"
)

// gateHost is the name the gate's container has on the networks it shares with this one.
const gateHost = "gate"

// admit says why a caller at addr is not served, or nil for the gate and for this
// machine, where the health check asks. Other containers share the network that
// leads out, and the gate itself may come by it, so a caller is told by its
// address and not by the address it called.
func (h *hand) admit(ctx context.Context, addr string) error {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return err
	}
	ip := net.ParseIP(host)
	if ip.IsLoopback() {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	// Asked each time, as a container's address changes when it starts again.
	gate, err := h.lookup(ctx, "ip", gateHost)
	if err != nil {
		return fmt.Errorf("the gate's address is not known: %w", err)
	}
	if !slices.ContainsFunc(gate, ip.Equal) {
		return fmt.Errorf("%s is not the gate, which is %v", ip, gate)
	}
	return nil
}
