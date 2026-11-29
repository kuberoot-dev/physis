//go:build linux

package identity

import (
	"bytes"
	"context"
	"testing"

	v1 "github.com/kuberoot-dev/physis/api/v1alpha1"
)

// TestMPTCPNegotiated: on a Linux kernel with MPTCP enabled, both ends on
// loopback get a Multipath TCP connection, the selection picks it between
// zones when both sides have two paths, and the result says mptcp.
func TestMPTCPNegotiated(t *testing.T) {
	if err := MPTCP().Available(); err != nil {
		t.Skip(err)
	}
	d := newDir()
	a := startAgent(t, d, newKey(t), "a", "FR", "EU", "")
	b := startAgent(t, d, newKey(t), "b", "DE", "EU", "")
	startMPTCP(t, d, b)
	data := randomBytes(t, 300<<10)
	b.store.Put("x", &Object{Data: data})
	c := a.client(d)
	c.Paths = 2
	f, err := c.Fetch(context.Background(), b.rec.ID, "x")
	if err != nil || !bytes.Equal(f.Data, data) {
		t.Fatal(err)
	}
	if f.Asked != v1.TransportMPTCP || f.Via != v1.TransportMPTCP {
		t.Fatalf("asked %s, via %s (%s)", f.Asked, f.Via, f.Reason)
	}
	if _, mp := b.ln.Conns(); mp == 0 {
		t.Fatal("the listener saw no MPTCP connection")
	}
}

// TestHomaLoopback runs a transfer over the real Homa socket binding when
// the kernel has Homa loaded (run on Linux 6.17 with HomaModule 5cb0ec2,
// results/transport-lnx.txt); elsewhere it is skipped.
func TestHomaLoopback(t *testing.T) {
	if err := HomaAvailable(); err != nil {
		t.Skip(err)
	}
	d := newDir()
	a := startAgent(t, d, newKey(t), "a", "DE", "EU", "")
	b := startAgent(t, d, newKey(t), "b", "DE", "EU", "127.0.0.1:0")
	hl, err := b.srv.StartHoma("[::1]:4711") // servers take ports below 32768
	if err != nil {
		t.Fatal(err)
	}
	defer hl.Close()
	b.rec.Endpoints = append(b.rec.Endpoints, v1.Endpoint{Transport: v1.TransportHoma, Address: hl.Addr()})
	d.set(b.rec)
	data := randomBytes(t, 3<<20)
	b.store.Put("x", &Object{Data: data})
	f, err := a.client(d).Fetch(context.Background(), b.rec.ID, "x")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(f.Data, data) || f.Via != v1.TransportHoma {
		t.Fatalf("err %v; via %s; reason %s; fallbacks %v; failures %v", err, f.Via, f.Reason, f.Fallbacks, f.Failures)
	}
}
