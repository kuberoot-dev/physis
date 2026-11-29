package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	v1 "github.com/kuberoot-dev/physis/api/v1alpha1"
	"github.com/kuberoot-dev/physis/pkg/cas"
	"github.com/kuberoot-dev/physis/pkg/identity"
	"github.com/kuberoot-dev/physis/pkg/kube"
	"github.com/kuberoot-dev/physis/pkg/plan"
	"github.com/kuberoot-dev/physis/pkg/receipt"
)

// register publishes a substrate the way its heartbeat does, with its box
// key, so that the mailbox can seal to it.
func register(t *testing.T, c *kube.Client, name, zone string, key ed25519.PrivateKey, eps []v1.Endpoint) {
	t.Helper()
	bk, sig := identity.PublishBoxKey(key)
	k := &kube.Substrate{Spec: v1.SubstrateSpec{Physics: "cpu", Zone: zone, Jurisdiction: "EU", Slots: 1},
		Status: v1.SubstrateStatus{PublicKey: identity.Of(key).Hex(), Heartbeat: time.Now().UTC(), Endpoints: eps, BoxKey: bk, BoxKeySignature: sig}}
	k.Meta.Name = name
	if _, err := c.ApplySubstrate(context.Background(), k); err != nil {
		t.Fatal(err)
	}
}

// mailboxLoop runs a holder's side of the mailbox, as -relay does, until
// the test ends.
func mailboxLoop(t *testing.T, srv *identity.Server, a *agent, recv *cas.Store, got chan<- identity.StreamDelivery) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		mb := a.mailbox()
		for ctx.Err() == nil {
			srv.ServeRelay(ctx, mb)
			srv.PumpStreams(ctx, mb)
			if recv != nil {
				srv.ReceiveStreams(ctx, mb, recv, func(d identity.StreamDelivery) error { got <- d; return nil })
			}
			time.Sleep(2 * time.Millisecond)
		}
	}()
	t.Cleanup(func() { cancel(); <-done })
}

// The plan's holder serves corrupted bytes; the destination detects it,
// falls back to the next holder of the plan, computes, records the
// fallback in the receipt, and from then on announces the data as held.
func TestMoveFallsBackToAnotherHolder(t *testing.T) {
	s := newStand(t, []string{"EU"})
	os.WriteFile(filepath.Join(s.hdir, "ring.txt"), ring, 0o600)
	// A second holder in PL keeps other bytes under the ring's digest.
	bad := newKey(t)
	bdir := t.TempDir()
	os.WriteFile(filepath.Join(bdir, identity.Digest(ring)), []byte("4 4\n1 2 1\n2 3 1\n3 4 1\n4 2 1\n"), 0o600)
	bsrv := s.dest.identityServer(bad, "PL", identity.DirStore{Dir: bdir})
	bln, err := bsrv.Start("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { bln.Close() })
	register(t, s.c, "bad", "PL", bad, []v1.Endpoint{{Transport: v1.TransportHTTPS, Address: bln.Addr()}})

	p := s.problem(ring)
	mv := p.Status.Plan.Move
	mv.Fallbacks = []plan.Source{{From: mv.From, FromSubstrate: "holder", Link: "de-fr"}}
	mv.From, mv.FromSubstrate, mv.Link = identity.Of(bad).String(), "bad", "pl-fr"
	p, _ = s.c.UpdateProblemStatus(context.Background(), p)
	s.dest.execute(context.Background(), p)

	got := s.get(p)
	if got.Status.Phase != v1.PhaseSucceeded || got.Status.Result.Value != 4 {
		t.Fatalf("not computed on the ring: %+v", got.Status)
	}
	rs, _ := s.c.ListReceipts(context.Background(), "work")
	if len(rs) != 1 || rs[0].Move == nil || rs[0].Move.From != identity.Of(s.hkey).String() || rs[0].Move.Fallbacks != 1 || rs[0].Move.Link != "de-fr" {
		t.Fatalf("receipt move %+v", rs[0].Move)
	}
	if err := receipt.Verify(rs[0], ""); err != nil {
		t.Fatal(err)
	}
	// A destination that serves its identity announces what it now holds.
	s.dest.endpoints = []v1.Endpoint{{Transport: v1.TransportRelay}}
	if h := s.dest.holds(); !slices.Contains(h, identity.Digest(ring)) {
		t.Fatalf("holds %v", h)
	}
	s.dest.endpoints = nil
	if h := s.dest.holds(); h != nil {
		t.Fatal("an agent that serves nothing announces holdings")
	}
}

// A holder reachable only through the mailbox moves a dataset of several
// times the size of one message, as a stream of Message objects in the
// API server; the destination computes on exactly those bytes.
func TestRelayOnlyHolderLargeMoveThenCompute(t *testing.T) {
	s := newStand(t, []string{"EU"})
	s.ln.Close()
	// The ring, followed by blank lines that the Gset reader skips: 1.5 MB
	// of content whose graph is the 4-cycle.
	data := append(append([]byte{}, ring...), bytes.Repeat([]byte("\n"), 1500000)...)
	os.WriteFile(filepath.Join(s.hdir, "ring-padded"), data, 0o600)
	register(t, s.c, "holder", "DE", s.hkey, []v1.Endpoint{{Transport: v1.TransportRelay}})
	register(t, s.c, "dest", "FR", s.dest.priv, nil)
	hsrv := s.dest.identityServer(s.hkey, "DE", identity.LocalStore{Files: identity.DirStore{Dir: s.hdir, Jurisdictions: []string{"EU"}}})
	hsrv.Stream = identity.StreamLimits{Window: 2}
	mailboxLoop(t, hsrv, s.dest, nil, nil)

	p := s.problem(data)
	s.dest.relayWait = 5 * time.Second
	s.dest.execute(context.Background(), p)
	got := s.get(p)
	if got.Status.Phase != v1.PhaseSucceeded || got.Status.Result.Value != 4 || got.Status.Result.MoveBytes != int64(len(data)) {
		t.Fatalf("not computed: %+v", got.Status)
	}
	rs, _ := s.c.ListReceipts(context.Background(), "work")
	if len(rs) != 1 || rs[0].Move.Via != v1.TransportRelay || rs[0].DataDigest != identity.Digest(data) {
		t.Fatalf("receipt %+v", rs[0].Move)
	}
	if !chunkStore().Has(identity.Digest(data)) {
		t.Fatal("not kept")
	}
}

// The problem asks for its result back at the holder: the destination
// computes, pushes the result's bytes through the mailbox, the holder
// commits them under the result digest, and the receipt and the result
// record the return.
func TestResultMovedBack(t *testing.T) {
	s := newStand(t, []string{"EU"})
	os.WriteFile(filepath.Join(s.hdir, "ring.txt"), ring, 0o600)
	register(t, s.c, "holder", "DE", s.hkey, []v1.Endpoint{{Transport: v1.TransportHTTPS, Address: s.ln.Addr()}, {Transport: v1.TransportRelay}})
	register(t, s.c, "dest", "FR", s.dest.priv, nil)
	hsrv := s.dest.identityServer(s.hkey, "DE", identity.DirStore{Dir: s.hdir})
	recv := &cas.Store{Dir: t.TempDir()}
	got := make(chan identity.StreamDelivery, 1)
	mailboxLoop(t, hsrv, s.dest, recv, got)

	p := s.problem(ring)
	p.Status.Plan.Return = &plan.Move{From: identity.Of(s.dest.priv).String(), FromSubstrate: "dest", To: identity.Of(s.hkey).String(), ToSubstrate: "holder", Link: "de-fr", Bytes: 4}
	p, _ = s.c.UpdateProblemStatus(context.Background(), p)
	s.dest.execute(context.Background(), p)

	st := s.get(p).Status
	if st.Phase != v1.PhaseSucceeded || st.Result.ReturnedTo != identity.Of(s.hkey).String() || !st.Result.ReturnDelivered {
		t.Fatalf("result not returned: %+v", st.Result)
	}
	select {
	case d := <-got:
		if d.Digest != st.Result.ResultDigest || d.Size != 4 || !recv.Has(st.Result.ResultDigest) {
			t.Fatalf("delivered %+v, result %s", d, st.Result.ResultDigest)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the holder did not receive the result")
	}
	rs, _ := s.c.ListReceipts(context.Background(), "work")
	if len(rs) != 1 || rs[0].Return == nil || rs[0].Return.Digest != st.Result.ResultDigest || rs[0].Return.Pending || rs[0].Return.Via != v1.TransportRelay {
		t.Fatalf("receipt return %+v", rs[0].Return)
	}
	if err := receipt.Verify(rs[0], ""); err != nil {
		t.Fatal(err)
	}
}
