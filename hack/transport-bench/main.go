// Command transport-bench compares the identity transports: it serves one
// object on every transport available on the host and fetches it over each
// of them a few times, printing the time, the rate and the transport the
// data actually travelled on.
//
//	transport-bench                       server and client in one process, loopback
//	transport-bench -serve -host 10.0.0.1 server only, on fixed ports
//	transport-bench -peer 10.0.0.1        client only, against that server
//
// Both sides derive their keys from -seed, so they know each other's
// identity without exchanging anything; the server's endpoints are on fixed
// ports: -port for TCP and QUIC (UDP), -port+1 for MPTCP, -port+2 for Homa.
// Run it through hack/transport-bench.sh, which can add latency and loss
// with tc netem on Linux.
package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"flag"
	"fmt"
	"log"
	"net"
	"os"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	v1 "github.com/kuberoot-dev/physis/api/v1alpha1"
	"github.com/kuberoot-dev/physis/pkg/identity"
)

var (
	host   = flag.String("host", "127.0.0.1", "address to serve on")
	peer   = flag.String("peer", "", "fetch from the server at this host (client only)")
	serve  = flag.Bool("serve", false, "serve only, until killed")
	port   = flag.Int("port", 0, "first port of the server (0: any, single-process mode only)")
	seed   = flag.String("seed", "physis-transport-bench", "seed both sides derive their keys from")
	size   = flag.Int("size", 32<<20, "object size in bytes (server)")
	chunk  = flag.Int64("chunk", 1<<20, "chunk size in bytes")
	rounds = flag.Int("rounds", 3, "fetches per transport")
	only   = flag.String("transports", "https,mptcp,quic,homa", "transports to measure")
)

func key(role string) ed25519.PrivateKey {
	s := sha256.Sum256([]byte(*seed + "/" + role))
	return ed25519.NewKeyFromSeed(s[:])
}

func at(h string, offset int) string {
	if *port == 0 {
		return net.JoinHostPort(h, "0")
	}
	return net.JoinHostPort(h, strconv.Itoa(*port+offset))
}

func main() {
	flag.Parse()
	serverKey, clientKey := key("server"), key("client")
	var endpoints []v1.Endpoint
	dir := identity.DirectoryFunc(func(context.Context) ([]identity.Record, error) {
		return []identity.Record{
			{ID: identity.Of(serverKey), Substrate: "server", Zone: "bench", Jurisdiction: "XX", Endpoints: endpoints},
			{ID: identity.Of(clientKey), Substrate: "client", Zone: "bench", Jurisdiction: "XX"},
		}, nil
	})

	if *peer == "" {
		endpoints = startServer(serverKey, dir)
		if *serve {
			for _, e := range endpoints {
				log.Printf("serving %s on %s", e.Transport, e.Address)
			}
			select {}
		}
	} else {
		if *port == 0 {
			log.Fatal("-peer needs -port")
		}
		endpoints = []v1.Endpoint{
			{Transport: v1.TransportHTTPS, Address: at(*peer, 0)},
			{Transport: v1.TransportQUIC, Address: at(*peer, 0)},
			{Transport: v1.TransportMPTCP, Address: at(*peer, 1), Paths: 2},
			{Transport: v1.TransportHoma, Address: at(*peer, 2)},
		}
	}
	measure(clientKey, serverKey, dir)
}

func startServer(serverKey ed25519.PrivateKey, dir identity.Directory) []v1.Endpoint {
	data := make([]byte, *size)
	rand.Read(data)
	store := &identity.MemStore{}
	store.Put("bench", &identity.Object{Data: data})
	srv := &identity.Server{Key: serverKey, Zone: "bench", Store: store, Resolver: &identity.Resolver{Dir: dir}}
	tcp, err := srv.Start(at(*host, 0))
	if err != nil {
		log.Fatal(err)
	}
	eps := []v1.Endpoint{{Transport: v1.TransportHTTPS, Address: tcp.Addr()}}
	if mp, err := srv.StartMPTCP(at(*host, 1)); err == nil {
		eps = append(eps, v1.Endpoint{Transport: v1.TransportMPTCP, Address: mp.Addr(), Paths: 2})
	} else {
		log.Printf("mptcp: %v", err)
	}
	// QUIC on the UDP port of the same number as TCP.
	_, tport, _ := net.SplitHostPort(tcp.Addr())
	if q, err := srv.StartQUIC(net.JoinHostPort(*host, tport)); err == nil {
		eps = append(eps, v1.Endpoint{Transport: v1.TransportQUIC, Address: q.Addr()})
	} else {
		log.Printf("quic: %v", err)
	}
	homaAt := at(*host, 2)
	if *port == 0 {
		homaAt = net.JoinHostPort(*host, "4711") // Homa servers take ports below 32768
	}
	if h, err := srv.StartHoma(homaAt); err == nil {
		eps = append(eps, v1.Endpoint{Transport: v1.TransportHoma, Address: h.Addr()})
	} else {
		log.Print(err)
	}
	return eps
}

func measure(clientKey, serverKey ed25519.PrivateKey, dir identity.Directory) {
	transports := map[string]identity.Transport{}
	for _, t := range identity.DefaultTransports() {
		transports[t.Name()] = t
	}
	w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintf(w, "transport\tvia\tbytes\tround\tseconds\tMB/s\n")
	for _, name := range strings.Split(*only, ",") {
		t, ok := transports[name]
		if !ok {
			log.Fatalf("unknown transport %q", name)
		}
		if err := t.Available(); err != nil && name != v1.TransportMPTCP {
			fmt.Fprintf(w, "%s\t-\t-\t-\t-\tnot available: %v\n", name, err)
			continue
		}
		c := &identity.Client{Key: clientKey, Resolver: &identity.Resolver{Dir: dir}, ChunkSize: *chunk,
			Transports: []identity.Transport{t}, Paths: 2, Attempts: 2}
		if name == v1.TransportMPTCP {
			// Measured where MPTCP is missing too: the result then shows
			// plain TCP under via.
			c.Transports = []identity.Transport{forced{t}}
		}
		for r := 1; r <= *rounds; r++ {
			start := time.Now()
			f, err := c.Fetch(context.Background(), identity.Of(serverKey), "bench")
			sec := time.Since(start).Seconds()
			if err != nil {
				fmt.Fprintf(w, "%s\t-\t-\t%d\t%.3f\terror: %v\n", name, r, sec, err)
				continue
			}
			fmt.Fprintf(w, "%s\t%s\t%d\t%d\t%.3f\t%.1f\n", name, f.Via, len(f.Data), r, sec, float64(len(f.Data))/sec/1e6)
		}
	}
	w.Flush()
}

// forced reports a transport as available so its fallback is measured.
type forced struct{ identity.Transport }

func (forced) Available() error { return nil }
