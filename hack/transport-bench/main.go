// Command transport-bench compares the identity transports on one host:
// it starts a serving identity on every transport available here, fetches
// one object over each of them a few times, and prints the time and the
// rate. Run it through hack/transport-bench.sh, which can add latency and
// loss on the loopback interface with tc netem on Linux.
package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"flag"
	"fmt"
	"log"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	v1 "github.com/kuberoot-dev/physis/api/v1alpha1"
	"github.com/kuberoot-dev/physis/pkg/identity"
)

var (
	host   = flag.String("host", "127.0.0.1", "address to serve on (the interface netem shapes)")
	size   = flag.Int("size", 32<<20, "object size in bytes")
	chunk  = flag.Int64("chunk", 1<<20, "chunk size in bytes")
	rounds = flag.Int("rounds", 3, "fetches per transport")
	only   = flag.String("transports", "https,mptcp,quic,homa", "transports to measure")
)

func main() {
	flag.Parse()
	_, serverKey, _ := ed25519.GenerateKey(rand.Reader)
	_, clientKey, _ := ed25519.GenerateKey(rand.Reader)
	data := make([]byte, *size)
	rand.Read(data)
	store := &identity.MemStore{}
	store.Put("bench", &identity.Object{Data: data})

	var endpoints []v1.Endpoint
	dir := identity.DirectoryFunc(func(context.Context) ([]identity.Record, error) {
		return []identity.Record{
			{ID: identity.Of(serverKey), Substrate: "server", Zone: "bench", Jurisdiction: "XX", Endpoints: endpoints},
			{ID: identity.Of(clientKey), Substrate: "client", Zone: "bench", Jurisdiction: "XX"},
		}, nil
	})
	srv := &identity.Server{Key: serverKey, Zone: "bench", Store: store, Resolver: &identity.Resolver{Dir: dir}}
	addr := *host + ":0"

	tcp, err := srv.Start(addr)
	must(err)
	endpoints = append(endpoints, v1.Endpoint{Transport: v1.TransportHTTPS, Address: tcp.Addr()})
	if mp, err := srv.StartMPTCP(addr); err == nil {
		endpoints = append(endpoints, v1.Endpoint{Transport: v1.TransportMPTCP, Address: mp.Addr(), Paths: 2})
	}
	if q, err := srv.StartQUIC(addr); err == nil {
		endpoints = append(endpoints, v1.Endpoint{Transport: v1.TransportQUIC, Address: q.Addr()})
	} else {
		log.Printf("quic: %v", err)
	}
	if h, err := srv.StartHoma(addr); err == nil {
		endpoints = append(endpoints, v1.Endpoint{Transport: v1.TransportHoma, Address: h.Addr()})
	} else {
		log.Print(err)
	}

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

func must(err error) {
	if err != nil {
		log.Fatal(err)
	}
}
