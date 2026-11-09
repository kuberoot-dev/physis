package identity

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	v1 "github.com/kuberoot-dev/physis/api/v1alpha1"
)

// memNet carries messages between in-process callers and servers the way
// Homa carries them between hosts: one request, one response. tamper, when
// set, may change messages on the way, as anyone on the path could.
type memNet struct {
	mu     sync.Mutex
	srv    map[string]func([]byte) []byte
	tamper func(req bool, msg []byte) []byte
	log    [][]byte // requests seen
}

func newMemNet() *memNet { return &memNet{srv: map[string]func([]byte) []byte{}} }

func (n *memNet) listen(addr string, r *rpcServer) {
	n.mu.Lock()
	n.srv[addr] = r.handle
	n.mu.Unlock()
}

type memCaller struct {
	n    *memNet
	addr string
}

func (c memCaller) Call(ctx context.Context, req []byte) ([]byte, error) {
	c.n.mu.Lock()
	h, tamper := c.n.srv[c.addr], c.n.tamper
	c.n.log = append(c.n.log, bytes.Clone(req))
	c.n.mu.Unlock()
	if h == nil {
		return nil, fmt.Errorf("memnet: nothing at %s", c.addr)
	}
	if tamper != nil {
		req = tamper(true, bytes.Clone(req))
	}
	resp := h(req)
	if tamper != nil {
		resp = tamper(false, bytes.Clone(resp))
	}
	return resp, nil
}

func (memCaller) Close() error { return nil }

// memHoma is the Homa transport with the in-memory carrier in place of
// the kernel socket: everything above the socket is the code that runs on
// Homa.
type memHoma struct{ n *memNet }

func (memHoma) Name() string     { return v1.TransportHoma }
func (memHoma) Available() error { return nil }
func (m memHoma) open(ctx context.Context, c *Client, addr string, want ID) (session, error) {
	return newRPCSession(ctx, c, memCaller{m.n, addr}, v1.TransportHoma, want)
}

// serveMemHoma starts a's rpc server on the memory network and publishes
// it as a homa endpoint.
func serveMemHoma(t *testing.T, d *dir, n *memNet, a *agent) *rpcServer {
	r := newRPCServer(a.srv)
	addr := a.rec.Substrate + ":homa"
	n.listen(addr, r)
	a.rec.Endpoints = append(a.rec.Endpoints, v1.Endpoint{Transport: v1.TransportHoma, Address: addr})
	d.set(a.rec)
	return r
}

func homaClient(a *agent, d *dir, n *memNet) *Client {
	c := a.client(d)
	c.Transports = []Transport{memHoma{n}, TCP()}
	return c
}

// TestRPCSessionEndToEnd: inside one zone with Homa on both ends, the
// transfer goes over the message session, in chunks, with the same policy.
func TestRPCSessionEndToEnd(t *testing.T) {
	d, n := newDir(), newMemNet()
	a := startAgent(t, d, newKey(t), "a", "DE", "EU", "")
	b := startAgent(t, d, newKey(t), "b", "DE", "EU", "127.0.0.1:0")
	serveMemHoma(t, d, n, b)
	data := randomBytes(t, 300<<10)
	b.store.Put("dataset", &Object{Data: data, Jurisdictions: []string{"EU"}})
	b.store.Put("empty", &Object{})

	f, err := homaClient(a, d, n).Fetch(context.Background(), b.rec.ID, "dataset")
	if err != nil || !bytes.Equal(f.Data, data) || f.Via != v1.TransportHoma {
		t.Fatalf("%v %+v", err, f)
	}
	if !strings.HasPrefix(f.Reason, "same zone DE: homa, then https") {
		t.Fatal(f.Reason)
	}
	if f, err := homaClient(a, d, n).Fetch(context.Background(), b.rec.ID, "empty"); err != nil || len(f.Data) != 0 || f.Via != v1.TransportHoma {
		t.Fatalf("empty: %v", err)
	}
	if _, err := homaClient(a, d, n).Fetch(context.Background(), b.rec.ID, "missing"); !errors.Is(err, ErrNoObject) {
		t.Fatalf("missing: %v", err)
	}
	gb := startAgent(t, d, newKey(t), "gb", "DE", "UK", "")
	if _, err := homaClient(gb, d, n).Fetch(context.Background(), b.rec.ID, "dataset"); !errors.Is(err, ErrRefused) {
		t.Fatalf("UK receiver: %v", err)
	}
	stranger := &Client{Key: newKey(t), Resolver: &Resolver{Dir: d}, Zone: "DE", Backoff: time.Millisecond,
		Transports: []Transport{memHoma{n}}}
	if _, err := stranger.Fetch(context.Background(), b.rec.ID, "dataset"); !errors.Is(err, ErrRefused) {
		t.Fatalf("unregistered caller: %v", err)
	}
	// The object changes between chunks.
	c := homaClient(a, d, n)
	c.OnChunk = func(done, total int64) {
		if done < total {
			b.store.Put("dataset", &Object{Data: randomBytes(t, len(data))})
		}
	}
	if _, err := c.Fetch(context.Background(), b.rec.ID, "dataset"); err == nil || !strings.Contains(err.Error(), "changed") {
		t.Fatalf("change not detected: %v", err)
	}
}

// TestRPCSessionRefusesWrongPeer: the homa endpoint is answered by
// another identity; the hello fails, nothing is read, and with https also
// pointing elsewhere the fetch fails with ErrWrongPeer.
func TestRPCSessionRefusesWrongPeer(t *testing.T) {
	d, n := newDir(), newMemNet()
	a := startAgent(t, d, newKey(t), "a", "DE", "EU", "")
	c := startAgent(t, d, newKey(t), "c", "DE", "EU", "")
	serveMemHoma(t, d, n, c)
	c.store.Put("x", &Object{Data: []byte("not B's")})
	bKey := newKey(t)
	d.set(Record{ID: Of(bKey), Substrate: "b", Zone: "DE", Jurisdiction: "EU",
		Endpoints: []v1.Endpoint{{Transport: v1.TransportHoma, Address: "c:homa"}}})
	cl := homaClient(a, d, n)
	cl.Attempts = 2
	if _, err := cl.Fetch(context.Background(), Of(bKey), "x"); !errors.Is(err, ErrWrongPeer) {
		t.Fatalf("expected ErrWrongPeer, got %v", err)
	}

	// An impostor that answers the hello in B's name with its own key.
	n.srv["c:homa"] = func(req []byte) []byte {
		rd := &reader{b: req[2:]}
		_, caller, eph := rd.id(), rd.id(), rd.take(32)
		nonce := rd.take(32)
		b := Of(bKey)
		ephS, s := randomBytes(t, 32), randomBytes(t, 16)
		resp := append([]byte{rpcHelloReply}, b[:]...)
		resp = append(append(resp, ephS...), s...)
		return append(resp, sign(c.key, "rpc-hello-reply", caller[:], b[:], eph, ephS, nonce, s)...)
	}
	if _, err := cl.Fetch(context.Background(), Of(bKey), "x"); !errors.Is(err, ErrWrongPeer) {
		t.Fatalf("impostor: expected ErrWrongPeer, got %v", err)
	}
}

// TestRPCSessionTamperingAndReplay: a changed byte in either direction is
// detected, a recorded call cannot be replayed, a hello cannot be forged
// or replayed late.
func TestRPCSessionTamperingAndReplay(t *testing.T) {
	d, n := newDir(), newMemNet()
	a := startAgent(t, d, newKey(t), "a", "DE", "EU", "")
	b := startAgent(t, d, newKey(t), "b", "DE", "EU", "")
	r := serveMemHoma(t, d, n, b)
	b.store.Put("x", &Object{Data: []byte("b's data")})
	ctx := context.Background()
	open := func() *rpcSession {
		t.Helper()
		c := homaClient(a, d, n)
		c.defaults()
		s, err := newRPCSession(ctx, c, memCaller{n, "b:homa"}, v1.TransportHoma, b.rec.ID)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}

	// Tampered answer.
	s := open()
	n.tamper = func(req bool, m []byte) []byte {
		if !req && m[0] == rpcCallReply {
			m[len(m)-1] ^= 1
		}
		return m
	}
	if _, _, _, err := s.chunk(ctx, "x", 0, ""); !errors.Is(err, ErrRPC) {
		t.Fatalf("tampered answer: %v", err)
	}
	// Tampered request.
	n.tamper = func(req bool, m []byte) []byte {
		if req && m[0] == rpcCall {
			m[len(m)-1] ^= 1
		}
		return m
	}
	if _, _, _, err := s.chunk(ctx, "x", 0, ""); !errors.Is(err, ErrRPC) || !strings.Contains(err.Error(), "does not authenticate") {
		t.Fatalf("tampered request: %v", err)
	}
	n.tamper = nil
	// The session still works, and a recorded call replays to nothing.
	if data, _, _, err := s.chunk(ctx, "x", 0, ""); err != nil || string(data) != "b's data" {
		t.Fatalf("after tampering: %v", err)
	}
	recorded := n.log[len(n.log)-1]
	if resp := r.handle(recorded); resp[0] != rpcError || resp[1] != rpcErrReplay {
		t.Fatalf("replayed call answered: %q", resp)
	}
	// A call under another session's number is unknown.
	bad := bytes.Clone(recorded)
	bad[1] ^= 0xff
	if resp := r.handle(bad); resp[0] != rpcError || resp[1] != rpcErrUnknownSession {
		t.Fatalf("unknown session: %q", resp)
	}

	// A hello signed by another key in A's name.
	n.log = nil
	open()
	hello := bytes.Clone(n.log[0])
	forger := newKey(t)
	body := hello[:len(hello)-64]
	rd := &reader{b: body[2:]}
	want, caller, eph, nonce, ts := rd.id(), rd.id(), rd.take(32), rd.take(32), rd.take(8)
	forged := append(bytes.Clone(body), sign(forger, "rpc-hello", want[:], caller[:], eph, nonce, ts)...)
	if resp := r.handle(forged); resp[0] != rpcError || resp[1] != rpcErrNotProven {
		t.Fatalf("forged hello: %q", resp)
	}
	// The genuine hello, replayed later than the allowed skew.
	r.now = func() time.Time { return time.Now().Add(rpcHelloSkew + time.Minute) }
	if resp := r.handle(hello); resp[0] != rpcError || resp[1] != rpcErrStale {
		t.Fatalf("late hello: %q", resp)
	}
	// Sessions expire.
	r.now = func() time.Time { return time.Now().Add(rpcSessionTTL + time.Minute) }
	if _, _, _, err := s.chunk(ctx, "x", 0, ""); !errors.Is(err, ErrRPC) || !strings.Contains(err.Error(), "unknown or expired") {
		t.Fatalf("expired session: %v", err)
	}
	r.now = time.Now
	if resp := r.handle([]byte{'Z'}); resp[0] != rpcError {
		t.Fatal("unknown kind answered")
	}
	if resp := r.handle(hello[:10]); resp[0] != rpcError || resp[1] != rpcErrMalformed {
		t.Fatal("short hello answered")
	}
}

// TestRPCSessionRecoversFromLostSession: the server forgets the session
// (restart); the fetch opens a new one and continues.
func TestRPCSessionRecoversFromLostSession(t *testing.T) {
	d, n := newDir(), newMemNet()
	a := startAgent(t, d, newKey(t), "a", "DE", "EU", "")
	b := startAgent(t, d, newKey(t), "b", "DE", "EU", "")
	r := serveMemHoma(t, d, n, b)
	data := randomBytes(t, 200<<10)
	b.store.Put("x", &Object{Data: data})
	c := homaClient(a, d, n)
	forgot := false
	c.OnChunk = func(int64, int64) {
		if !forgot {
			forgot = true
			r.mu.Lock()
			clear(r.sessions)
			r.mu.Unlock()
		}
	}
	f, err := c.Fetch(context.Background(), b.rec.ID, "x")
	if err != nil || !bytes.Equal(f.Data, data) || f.Via != v1.TransportHoma || f.Retries != 1 {
		t.Fatalf("%v %+v", err, f)
	}
}

func TestRPCSessionLimit(t *testing.T) {
	r := newRPCServer(&Server{Key: newKey(t)})
	now := time.Now()
	for i := 0; i < maxRPCSessions+10; i++ {
		var s sid
		s[0], s[1], s[2] = byte(i), byte(i>>8), byte(i>>16)
		r.mu.Lock()
		r.sweep(now)
		r.sessions[s] = &rpcPeer{expires: now.Add(time.Duration(i) * time.Second)}
		r.mu.Unlock()
	}
	if len(r.sessions) > maxRPCSessions {
		t.Fatalf("%d sessions kept", len(r.sessions))
	}
}
