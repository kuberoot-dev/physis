package main

import (
	"context"
	"crypto/ed25519"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	v1 "github.com/kuberoot-dev/physis/api/v1alpha1"
	"github.com/kuberoot-dev/physis/pkg/identity"
	"github.com/kuberoot-dev/physis/pkg/relay"
)

// Addressing by identity (docs/network.md). Off by default: without -listen
// the agent publishes no endpoints and opens no port.
var (
	listen     = flag.String("listen", "", "address of the identity endpoint, e.g. :7443 (empty: off). It serves the files of -objects over TLS keyed by the agent's signing key, to other substrates' identities, and is published in status.endpoints")
	advertise  = flag.String("advertise", os.Getenv("PHYSIS_ADVERTISE"), "host:port published as the endpoint (default: the address of -listen, or $POD_IP or the host name when it listens on all addresses)")
	objectsDir = flag.String("objects", "", "directory whose files the identity endpoint serves (default: <state>/objects)")
	objectJur  = flag.String("object-jurisdictions", "", "comma-separated jurisdictions the served files may be sent to (empty: any registered substrate)")
	fetchAddr  = flag.String("fetch", "", "fetch physis:<identity>/<object> with the agent's key, write it to -fetch-out and exit")
	fetchOut   = flag.String("fetch-out", "", "file for -fetch (default: standard output)")
	relayOn    = flag.Bool("relay", false, "publish an api-relay endpoint and poll the mailbox (Message objects in -namespace): answer requests for -objects by the same policy as -listen, and take bundles sent to this identity into -inbox")
	inboxDir   = flag.String("inbox", "", "directory where bundles received through the relay are written (default: <state>/inbox)")
	sendAddr   = flag.String("send", "", "send the file -objects/<object> to physis:<identity>/<object> as a bundle through the mailbox, wait for the acknowledgement until -send-ttl passes, and exit")
	sendTTL    = flag.Duration("send-ttl", time.Hour, "how long a bundle sent with -send waits in the mailbox for its recipient")
)

// mailbox is the relay's mailbox on Message objects of the agent's
// namespace.
func (a *agent) mailbox() *relay.Mailbox {
	ns := *namespace
	if ns == "" {
		ns = "physis-system"
	}
	return &relay.Mailbox{C: a.c, Namespace: ns}
}

// directory reads identity records from the Substrate objects.
func (a *agent) directory() identity.Directory {
	return identity.DirectoryFunc(func(ctx context.Context) ([]identity.Record, error) {
		subs, err := a.c.ListSubstrates(ctx)
		if err != nil {
			return nil, err
		}
		var out []identity.Record
		for _, s := range subs {
			if r, ok := identity.RecordOf(s.Meta.Name, s.Spec, s.Status); ok {
				out = append(out, r)
			}
		}
		return out, nil
	})
}

// ownServer serves the files of -objects under the agent's identity, by
// name and by content digest.
func (a *agent) ownServer(priv ed25519.PrivateKey) (*identity.Server, string) {
	dir := objectsPath()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		log.Fatal(err)
	}
	store := localStore()
	if *migrateObjects {
		n, err := store.Migrate()
		if err != nil {
			log.Fatalf("migrating %s into the chunk store: %v", dir, err)
		}
		log.Printf("migrated %d files of %s into the chunk store %s", n, dir, store.CAS.Dir)
	}
	return a.identityServer(priv, *zone, store), dir
}

// serveIdentity starts the endpoints asked for by -listen and -relay and
// returns what the heartbeat publishes.
func (a *agent) serveIdentity(priv ed25519.PrivateKey) []v1.Endpoint {
	if *listen == "" && !*relayOn {
		return nil
	}
	srv, dir := a.ownServer(priv)
	var eps []v1.Endpoint
	if *listen != "" {
		eps = append(eps, a.listenDirect(srv, dir)...)
	}
	if *relayOn {
		go a.serveMailbox(srv)
		eps = append(eps, v1.Endpoint{Transport: v1.TransportRelay})
		log.Printf("identity %s serves %s through the mailbox in %s", identity.Of(priv), dir, a.mailbox().Namespace)
	}
	return eps
}

// serveMailbox polls the mailbox: it answers requests, takes bundles into
// the inbox, and sweeps expired messages.
func (a *agent) serveMailbox(srv *identity.Server) {
	inbox := *inboxDir
	if inbox == "" {
		inbox = filepath.Join(*stateDir, "inbox")
	}
	if err := os.MkdirAll(inbox, 0o700); err != nil {
		log.Fatal(err)
	}
	keep := func(d identity.Delivery) error {
		if !identity.ValidName(d.Name) {
			return fmt.Errorf("bundle name %q is not a file name", d.Name)
		}
		tmp := filepath.Join(inbox, "."+d.Name+".tmp")
		if err := os.WriteFile(tmp, d.Data, 0o600); err != nil {
			return err
		}
		log.Printf("relay: received %s (%d bytes, %s) from %s (substrate %s)", d.Name, len(d.Data), d.Digest, d.From.ID.Short(), d.From.Substrate)
		return os.Rename(tmp, filepath.Join(inbox, d.Name))
	}
	// A stream (a large bundle, a returned result) is committed into the
	// chunk store, kept under its name there, and written to the inbox
	// like a bundle.
	chunks := chunkStore()
	keepStream := func(d identity.StreamDelivery) error {
		if !identity.ValidName(d.Name) {
			return fmt.Errorf("stream name %q is not a file name", d.Name)
		}
		if err := chunks.Name(d.Name, d.Digest); err != nil {
			return err
		}
		r, err := chunks.Open(d.Digest)
		if err != nil {
			return err
		}
		tmp := filepath.Join(inbox, "."+d.Name+".tmp")
		f, err := os.Create(tmp)
		if err != nil {
			return err
		}
		if _, err := io.Copy(f, io.NewSectionReader(r, 0, r.Size())); err != nil {
			f.Close()
			return err
		}
		if err := f.Close(); err != nil {
			return err
		}
		log.Printf("relay: received the stream %s (%d bytes, %s) from %s (substrate %s)", d.Name, d.Size, d.Digest, d.From.ID.Short(), d.From.Substrate)
		return os.Rename(tmp, filepath.Join(inbox, d.Name))
	}
	mb := a.mailbox()
	ctx := context.Background()
	for i := 0; ; i++ {
		if !a.partitioned() {
			if _, err := srv.ServeRelay(ctx, mb); err != nil {
				log.Printf("relay: %v", err)
			}
			if _, err := srv.PumpStreams(ctx, mb); err != nil {
				log.Printf("relay: streams: %v", err)
			}
			if _, err := srv.ReceiveStreams(ctx, mb, chunks, keepStream); err != nil {
				log.Printf("relay: received streams: %v", err)
			}
			if _, err := srv.ReceiveBundles(ctx, mb, keep); err != nil {
				log.Printf("relay: bundles: %v", err)
			}
			if i%60 == 0 {
				if n, err := mb.Sweep(ctx); err != nil {
					log.Printf("relay: sweep: %v", err)
				} else if n > 0 {
					log.Printf("relay: swept %d expired messages", n)
				}
			}
		}
		time.Sleep(time.Second)
	}
}

// sendOnce sends -objects/<object> to physis:<identity>/<object> as a
// bundle and waits for the acknowledgement.
func (a *agent) sendOnce(ctx context.Context, priv ed25519.PrivateKey) error {
	to, name, err := splitObjectAddr(*sendAddr, "-send")
	if err != nil {
		return err
	}
	srv, _ := a.ownServer(priv)
	mb := a.mailbox()
	b, err := releaseAtWindow(ctx, srv, mb, to, name, *sendTTL)
	if err != nil {
		return err
	}
	log.Printf("sent %s (%s) to %s as %d parts; waiting for the acknowledgement until %s", name, b.Digest, to.Short(), b.Parts, b.Expires.Format(time.RFC3339))
	for time.Now().Before(b.Expires) {
		ok, err := srv.Delivered(ctx, mb, b)
		if err != nil {
			log.Printf("send: %v (will retry)", err)
		} else if ok {
			log.Printf("delivered: %s acknowledged %s", to.Short(), name)
			return nil
		}
		time.Sleep(2 * time.Second)
	}
	return fmt.Errorf("%s was not acknowledged before it expired", name)
}

// splitObjectAddr reads physis:<identity>/<object>.
func splitObjectAddr(s, flagName string) (identity.ID, string, error) {
	i := strings.LastIndexByte(s, '/')
	if i < 0 {
		return identity.ID{}, "", fmt.Errorf("%s wants physis:<identity>/<object>, got %q", flagName, s)
	}
	id, err := identity.Parse(s[:i])
	return id, s[i+1:], err
}

// listenDirect starts the TLS endpoint of -listen.
func (a *agent) listenDirect(srv *identity.Server, dir string) []v1.Endpoint {
	priv := srv.Key
	extra := splitList(*extraTransports)
	ln, err := startIdentity(srv, extra)
	if err != nil {
		log.Fatalf("identity endpoint: %v", err)
	}
	addr := *advertise
	if addr == "" {
		// A listener bound to one address is reachable there; one bound
		// to all addresses is published under the pod IP or host name.
		host, port, _ := net.SplitHostPort(ln.Addr())
		if ip := net.ParseIP(host); ip == nil || ip.IsUnspecified() {
			if host = os.Getenv("POD_IP"); host == "" {
				host = hostname()
			}
		}
		addr = net.JoinHostPort(host, port)
	}
	log.Printf("identity %s serves %s on %s, published as %s", identity.Of(priv), dir, ln.Addr(), addr)
	return append([]v1.Endpoint{{Transport: v1.TransportHTTPS, Address: addr}}, extraEndpoints(srv, ln, extra, addr)...)
}

// fetchOnce fetches physis:<identity>/<object> and writes it out, through
// the mailbox when the identity publishes api-relay and no direct endpoint
// answers.
func (a *agent) fetchOnce(ctx context.Context, priv ed25519.PrivateKey) error {
	from, name, err := splitObjectAddr(*fetchAddr, "-fetch")
	if err != nil {
		return err
	}
	c := &identity.Client{Key: priv, Resolver: &identity.Resolver{Dir: a.directory()}, Relay: a.mailbox(), Prekeys: a.prekeys, Peers: a.peers, Zone: *zone, Paths: localPaths(), Links: a.c.ListLinks}
	f, err := c.Fetch(ctx, from, name)
	if err != nil {
		return err
	}
	for _, e := range f.Failures {
		log.Printf("fetch: retried after: %v", e)
	}
	log.Printf("fetched %d bytes, %s, via %s (asked %s; %s; fallbacks %v)", len(f.Data), f.Digest, f.Via, f.Asked, f.Reason, f.Fallbacks)
	if *fetchOut != "" {
		return os.WriteFile(*fetchOut, f.Data, 0o600)
	}
	_, err = os.Stdout.Write(f.Data)
	return err
}

func splitList(s string) []string {
	var out []string
	for _, x := range strings.Split(s, ",") {
		if x = strings.TrimSpace(x); x != "" {
			out = append(out, x)
		}
	}
	return out
}

// identityServer is the identity endpoint of a substrate in a zone,
// serving store under the path policy of the declared links. Objects are
// served by name and by content digest alike.
func (a *agent) identityServer(priv ed25519.PrivateKey, zone string, store identity.Store) *identity.Server {
	srv := &identity.Server{Key: priv, Zone: zone, Resolver: &identity.Resolver{Dir: a.directory()},
		Store: store, Links: a.c.ListLinks, Logf: log.Printf, Prekeys: a.prekeys, Peers: a.peers}
	a.locateOptions(srv)
	return srv
}
