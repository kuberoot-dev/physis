package main

import (
	"flag"
	"fmt"
	"log"
	"net"
	"slices"
	"strconv"

	v1 "github.com/kuberoot-dev/physis/api/v1alpha1"
	"github.com/kuberoot-dev/physis/pkg/identity"
)

// Transports by context (docs/network.md, "Transport by context"). Off by
// default: without -transports the identity endpoint is https only, as
// before.
var (
	extraTransports = flag.String("transports", "", "extra transports of the identity endpoint, comma-separated: quic (UDP, same port as -listen), mptcp (Multipath TCP on the -listen socket), homa (Homa kernel transport, same port; skipped when the module is not loaded)")
	pathsFlag       = flag.Int("paths", 0, "network paths of this substrate, published with the mptcp endpoint and used to prefer MPTCP (0: count interfaces with a routable address)")
)

// localPaths counts the up, non-loopback interfaces with a global unicast
// address: a rough count of independent paths out of this host.
func localPaths() int {
	if *pathsFlag > 0 {
		return *pathsFlag
	}
	ifs, err := net.Interfaces()
	if err != nil {
		return 1
	}
	n := 0
	for _, i := range ifs {
		if i.Flags&net.FlagUp == 0 || i.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, _ := i.Addrs()
		for _, a := range addrs {
			if ip, ok := a.(*net.IPNet); ok && ip.IP.IsGlobalUnicast() {
				n++
				break
			}
		}
	}
	return max(n, 1)
}

// startIdentity starts the https listener, with Multipath TCP when asked.
func startIdentity(srv *identity.Server, extra []string) (*identity.Listener, error) {
	for _, t := range extra {
		if !slices.Contains([]string{v1.TransportQUIC, v1.TransportMPTCP, v1.TransportHoma}, t) {
			return nil, fmt.Errorf("-transports: unknown transport %q", t)
		}
	}
	if slices.Contains(extra, v1.TransportMPTCP) {
		return srv.StartMPTCP(*listen)
	}
	return srv.Start(*listen)
}

// extraEndpoints starts the transports of -transports on the port of the
// https listener and returns their endpoints, published under the same
// advertised address. A transport that cannot start here is logged and not
// published, so peers never select it.
func extraEndpoints(srv *identity.Server, ln *identity.Listener, extra []string, addr string) []v1.Endpoint {
	_, port, _ := net.SplitHostPort(ln.Addr())
	host, _, _ := net.SplitHostPort(*listen)
	bind := net.JoinHostPort(host, port)
	var out []v1.Endpoint
	for _, t := range extra {
		switch t {
		case v1.TransportMPTCP:
			if err := identity.MPTCP().Available(); err != nil {
				log.Printf("identity: %v; the listener takes plain TCP, mptcp is not published", err)
				continue
			}
			out = append(out, v1.Endpoint{Transport: v1.TransportMPTCP, Address: addr, Paths: localPaths()})
		case v1.TransportQUIC:
			ql, err := srv.StartQUIC(bind)
			if err != nil {
				log.Printf("identity: quic on %s: %v; not published", bind, err)
				continue
			}
			log.Printf("identity: quic on udp %s", ql.Addr())
			out = append(out, v1.Endpoint{Transport: v1.TransportQUIC, Address: addr})
		case v1.TransportHoma:
			if n, _ := strconv.Atoi(port); n >= 32768 {
				log.Printf("identity: homa needs a server port below 32768, %s is not; not published", port)
				continue
			}
			hl, err := srv.StartHoma(bind)
			if err != nil {
				log.Printf("identity: homa on %s: %v; not published", bind, err)
				continue
			}
			log.Printf("identity: homa on %s", hl.Addr())
			out = append(out, v1.Endpoint{Transport: v1.TransportHoma, Address: addr})
		}
	}
	return out
}
