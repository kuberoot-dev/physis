package identity

import (
	"bytes"
	"context"
	"errors"
	"net"
	"strings"
	"testing"
	"time"

	v1 "github.com/kuberoot-dev/physis/api/v1alpha1"
	"github.com/kuberoot-dev/physis/pkg/cas"
)

// forced makes a transport usable whatever the host says, to exercise its
// fallback path where the host lacks it.
type forced struct{ Transport }

func (forced) Available() error { return nil }

// serveQUIC starts B's QUIC endpoint and publishes it next to https.
func (a *agent) serveQUIC(t *testing.T, d *dir) *QUICListener {
	t.Helper()
	ql, err := a.srv.StartQUIC("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ql.Close() })
	a.rec.Endpoints = append(a.rec.Endpoints, v1.Endpoint{Transport: v1.TransportQUIC, Address: ql.Addr()})
	d.set(a.rec)
	return ql
}

// TestQUICEndToEnd: between zones the client picks QUIC, authenticates B's
// key over it and fetches a multi-chunk object, one stream per chunk.
func TestQUICEndToEnd(t *testing.T) {
	d := newDir()
	a := startAgent(t, d, newKey(t), "a", "FR", "EU", "")
	b := startAgent(t, d, newKey(t), "b", "DE", "EU", "127.0.0.1:0")
	b.serveQUIC(t, d)
	data := randomBytes(t, 300<<10)
	b.store.Put("dataset", &Object{Data: data, Jurisdictions: []string{"EU"}})

	c := a.client(d)
	chunks := 0
	c.OnChunk = func(int64, int64) { chunks++ }
	f, err := c.Fetch(context.Background(), b.rec.ID, "dataset")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(f.Data, data) || f.Via != v1.TransportQUIC || len(f.Fallbacks) != 0 {
		t.Fatalf("via %s, fallbacks %v", f.Via, f.Fallbacks)
	}
	if chunks != 5 || !strings.Contains(f.Reason, "between zones FR and DE: quic, then https") {
		t.Fatalf("%d chunks, reason %q", chunks, f.Reason)
	}
	t.Log(f.Reason)
}

// TestQUICRefusesWrongPeer: a QUIC endpoint held by another key never
// yields data, and the error says so.
func TestQUICRefusesWrongPeer(t *testing.T) {
	d := newDir()
	a := startAgent(t, d, newKey(t), "a", "FR", "EU", "")
	c := startAgent(t, d, newKey(t), "c", "DE", "EU", "")
	ql := c.serveQUIC(t, d)
	c.store.Put("dataset", &Object{Data: []byte("not B's")})
	bKey := newKey(t)
	d.set(Record{ID: Of(bKey), Substrate: "b", Zone: "DE", Jurisdiction: "EU",
		Endpoints: []v1.Endpoint{{Transport: v1.TransportQUIC, Address: ql.Addr()}}})
	cl := a.client(d)
	cl.Attempts = 2
	_, err := cl.Fetch(context.Background(), Of(bKey), "dataset")
	if !errors.Is(err, ErrWrongPeer) {
		t.Fatalf("expected ErrWrongPeer, got %v", err)
	}
}

// TestQUICServerAuthenticatesCaller: over QUIC, as over TCP, B decides by
// the caller's proven identity.
func TestQUICServerAuthenticatesCaller(t *testing.T) {
	d := newDir()
	b := startAgent(t, d, newKey(t), "b", "FR", "EU", "")
	b.serveQUIC(t, d)
	b.store.Put("eu-only", &Object{Data: []byte("eu data"), Jurisdictions: []string{"EU"}})
	b.store.Put("open", &Object{Data: []byte("open data")})
	stranger := &Client{Key: newKey(t), Resolver: &Resolver{Dir: d}, Backoff: time.Millisecond, Zone: "XX"}
	if _, err := stranger.Fetch(context.Background(), b.rec.ID, "open"); !errors.Is(err, ErrRefused) {
		t.Fatalf("unregistered caller: %v", err)
	}
	gb := startAgent(t, d, newKey(t), "gb", "GB", "UK", "")
	if _, err := gb.client(d).Fetch(context.Background(), b.rec.ID, "eu-only"); !errors.Is(err, ErrRefused) {
		t.Fatalf("UK receiver of EU-only data: %v", err)
	}
	f, err := gb.client(d).Fetch(context.Background(), b.rec.ID, "open")
	if err != nil || string(f.Data) != "open data" || f.Via != v1.TransportQUIC {
		t.Fatalf("open data to UK: %v", err)
	}
	if _, err := gb.client(d).Fetch(context.Background(), b.rec.ID, "missing"); !errors.Is(err, ErrNoObject) {
		t.Fatalf("missing object: %v", err)
	}
}

// TestTCPPreferredInZone: inside one zone, without Homa, TCP leads and
// QUIC is the fallback.
func TestTCPPreferredInZone(t *testing.T) {
	d := newDir()
	a := startAgent(t, d, newKey(t), "a", "DE", "EU", "")
	b := startAgent(t, d, newKey(t), "b", "DE", "EU", "127.0.0.1:0")
	b.serveQUIC(t, d)
	b.store.Put("x", &Object{Data: randomBytes(t, 100<<10)})
	f, err := a.client(d).Fetch(context.Background(), b.rec.ID, "x")
	if err != nil || f.Via != v1.TransportHTTPS || !strings.HasPrefix(f.Reason, "same zone DE: https, then quic") {
		t.Fatalf("%v %+v", err, f)
	}
}

// deadUDP is an address where nothing answers QUIC.
func deadUDP(t *testing.T) string {
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := pc.LocalAddr().String()
	pc.Close()
	return addr
}

// TestFallbackWhenTransportFails: the preferred transport is dead from the
// start, or dies in the middle of a transfer; the fetch continues on the
// next one from the byte it had, and says what happened.
func TestFallbackWhenTransportFails(t *testing.T) {
	d := newDir()
	a := startAgent(t, d, newKey(t), "a", "FR", "EU", "")
	b := startAgent(t, d, newKey(t), "b", "DE", "EU", "127.0.0.1:0")
	data := randomBytes(t, 300<<10)
	b.store.Put("dataset", &Object{Data: data})

	t.Run("dead from the start", func(t *testing.T) {
		rec := b.rec
		rec.Endpoints = append(append([]v1.Endpoint(nil), rec.Endpoints...), v1.Endpoint{Transport: v1.TransportQUIC, Address: deadUDP(t)})
		d.set(rec)
		c := a.client(d)
		c.DialTimeout = 300 * time.Millisecond
		f, err := c.Fetch(context.Background(), b.rec.ID, "dataset")
		if err != nil || !bytes.Equal(f.Data, data) {
			t.Fatal(err)
		}
		if f.Via != v1.TransportHTTPS || len(f.Fallbacks) != 1 || f.Fallbacks[0] != v1.TransportQUIC || f.Retries != 1 {
			t.Fatalf("via %s, fallbacks %v, retries %d", f.Via, f.Fallbacks, f.Retries)
		}
		t.Logf("retried after: %v", f.Failures[0])
	})
	t.Run("dies mid-transfer", func(t *testing.T) {
		d.set(Record{ID: b.rec.ID, Substrate: "b", Zone: "DE", Jurisdiction: "EU",
			Endpoints: []v1.Endpoint{{Transport: v1.TransportHTTPS, Address: b.ln.Addr()}}})
		b.rec.Endpoints = []v1.Endpoint{{Transport: v1.TransportHTTPS, Address: b.ln.Addr()}}
		ql := b.serveQUIC(t, d)
		c := a.client(d)
		c.DialTimeout = 300 * time.Millisecond
		closed := false
		c.OnChunk = func(done, total int64) {
			if !closed {
				closed = true
				ql.Close()
			}
		}
		f, err := c.Fetch(context.Background(), b.rec.ID, "dataset")
		if err != nil || !bytes.Equal(f.Data, data) {
			t.Fatal(err)
		}
		if f.Via != v1.TransportHTTPS || len(f.Fallbacks) != 1 || f.Fallbacks[0] != v1.TransportQUIC {
			t.Fatalf("via %s, fallbacks %v", f.Via, f.Fallbacks)
		}
	})
	t.Run("all fail", func(t *testing.T) {
		d.set(Record{ID: b.rec.ID, Substrate: "b", Zone: "DE", Jurisdiction: "EU", Endpoints: []v1.Endpoint{
			{Transport: v1.TransportQUIC, Address: deadUDP(t)}, {Transport: v1.TransportHTTPS, Address: "127.0.0.1:1"}}})
		c := a.client(d)
		c.DialTimeout, c.Attempts = 200*time.Millisecond, 3
		if _, err := c.Fetch(context.Background(), b.rec.ID, "dataset"); err == nil {
			t.Fatal("fetched from nowhere")
		}
	})
}

// startMPTCP starts B's listener with Multipath TCP and publishes it as
// both https and mptcp, with two paths.
func startMPTCP(t *testing.T, d *dir, a *agent) {
	t.Helper()
	ln, err := a.srv.StartMPTCP("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	a.ln = ln
	a.rec.Endpoints = []v1.Endpoint{{Transport: v1.TransportHTTPS, Address: ln.Addr()},
		{Transport: v1.TransportMPTCP, Address: ln.Addr(), Paths: 2}}
	d.set(a.rec)
}

// TestMPTCPFallsBackToTCP: on a host where Multipath TCP is not available
// the selection skips it and says why; forced to dial it anyway, the
// connection comes up as plain TCP and the result reports https, not
// mptcp. On Linux with MPTCP enabled the second half is checked by
// TestMPTCPNegotiated instead.
func TestMPTCPFallsBackToTCP(t *testing.T) {
	d := newDir()
	a := startAgent(t, d, newKey(t), "a", "FR", "EU", "")
	b := startAgent(t, d, newKey(t), "b", "DE", "EU", "")
	startMPTCP(t, d, b)
	data := randomBytes(t, 100<<10)
	b.store.Put("x", &Object{Data: data})

	if err := MPTCP().Available(); err == nil {
		t.Skip("multipath TCP is available here; see TestMPTCPNegotiated")
	} else {
		c := a.client(d)
		c.Paths = 2
		f, err := c.Fetch(context.Background(), b.rec.ID, "x")
		if err != nil || f.Via != v1.TransportHTTPS || !strings.Contains(f.Reason, "mptcp: not usable here") {
			t.Fatalf("%v %+v", err, f)
		}
		t.Log(f.Reason)
	}

	c := a.client(d)
	c.Paths = 2
	c.Transports = []Transport{forced{MPTCP()}, TCP()}
	f, err := c.Fetch(context.Background(), b.rec.ID, "x")
	if err != nil || !bytes.Equal(f.Data, data) {
		t.Fatal(err)
	}
	if f.Asked != v1.TransportMPTCP || f.Via != v1.TransportHTTPS {
		t.Fatalf("asked %s, via %s", f.Asked, f.Via)
	}
	if tcp, mp := b.ln.Conns(); mp != 0 || tcp == 0 {
		t.Fatalf("listener accepted %d tcp, %d mptcp", tcp, mp)
	}
}

// TestHomaUnavailableFallsBack: where Homa cannot be opened, it is
// reported as such, the server does not start it, the selection skips it
// with the reason, and a client forced to try it falls back to TCP.
func TestHomaUnavailableFallsBack(t *testing.T) {
	err := HomaAvailable()
	if err == nil {
		t.Skip("Homa is loaded on this host")
	}
	if !errors.Is(err, ErrHomaUnavailable) {
		t.Fatalf("availability error does not wrap ErrHomaUnavailable: %v", err)
	}
	t.Log(err)
	d := newDir()
	a := startAgent(t, d, newKey(t), "a", "DE", "EU", "")
	b := startAgent(t, d, newKey(t), "b", "DE", "EU", "127.0.0.1:0")
	if _, err := b.srv.StartHoma("127.0.0.1:0"); !errors.Is(err, ErrHomaUnavailable) {
		t.Fatalf("StartHoma: %v", err)
	}
	// B claims Homa anyway (a stale record, or another kernel).
	b.rec.Endpoints = append(b.rec.Endpoints, v1.Endpoint{Transport: v1.TransportHoma, Address: b.ln.Addr()})
	d.set(b.rec)
	data := randomBytes(t, 70<<10)
	b.store.Put("x", &Object{Data: data})

	f, err := a.client(d).Fetch(context.Background(), b.rec.ID, "x")
	if err != nil || f.Via != v1.TransportHTTPS || !strings.Contains(f.Reason, "homa: not usable here") ||
		!strings.Contains(f.Reason, "homa: not available") {
		t.Fatalf("%v %+v", err, f)
	}
	t.Log(f.Reason)

	c := a.client(d)
	c.Transports = []Transport{forced{Homa()}, TCP()}
	f, err = c.Fetch(context.Background(), b.rec.ID, "x")
	if err != nil || !bytes.Equal(f.Data, data) || f.Via != v1.TransportHTTPS ||
		len(f.Fallbacks) != 1 || f.Fallbacks[0] != v1.TransportHoma || !errors.Is(f.Failures[0], ErrHomaUnavailable) {
		t.Fatalf("%v %+v", err, f)
	}
}

// TestFetchIntoOverQUIC: the chunked move of a plan step uses the same
// selection: between zones it goes over QUIC, falls back to TCP when QUIC
// dies mid-move, and resumes from the chunks it has.
func TestFetchIntoOverQUIC(t *testing.T) {
	d := newDir()
	data := randomBytes(t, 10*cas.DefaultChunkSize+123)
	b := newHolder(t, d, "b", "DE", "EU", true, false, nil)
	m, _ := b.store.CAS.Put(bytes.NewReader(data), nil)
	ql, err := b.srv.StartQUIC("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ql.Close() })
	b.rec.Endpoints = append(b.rec.Endpoints, v1.Endpoint{Transport: v1.TransportQUIC, Address: ql.Addr()})
	d.set(b.rec)

	a := newHolder(t, d, "a", "FR", "EU", false, false, nil)
	mv, err := a.client(d, nil).FetchInto(context.Background(), b.rec.ID, m.Digest, a.store.CAS, nil)
	if err != nil || mv.Via != v1.TransportQUIC || !strings.Contains(mv.Reason, "between zones FR and DE: quic, then https") {
		t.Fatalf("%v %+v", err, mv)
	}

	a2 := newHolder(t, d, "a2", "FR", "EU", false, false, nil)
	c := a2.client(d, nil)
	c.DialTimeout = 300 * time.Millisecond
	n := 0
	c.OnChunk = func(int64, int64) {
		if n++; n == 3 {
			ql.Close()
		}
	}
	mv, err = c.FetchInto(context.Background(), b.rec.ID, m.Digest, a2.store.CAS, nil)
	if err != nil || mv.Via != v1.TransportHTTPS || mv.Fetched != mv.Chunks || mv.Retries == 0 {
		t.Fatalf("%v %+v", err, mv)
	}
	t.Logf("after QUIC died: %d chunks, %d retries, first failure: %v", mv.Chunks, mv.Retries, mv.Failures[0])
}
