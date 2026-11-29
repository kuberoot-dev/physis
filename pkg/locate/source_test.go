package locate_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"testing"
	"time"

	v1 "github.com/kuberoot-dev/physis/api/v1alpha1"
	"github.com/kuberoot-dev/physis/pkg/identity"
	"github.com/kuberoot-dev/physis/pkg/kube"
	"github.com/kuberoot-dev/physis/pkg/kube/kubefake"
	"github.com/kuberoot-dev/physis/pkg/locate"
	"github.com/kuberoot-dev/physis/pkg/locate/locatetest"
)

func newKey(t *testing.T) ed25519.PrivateKey {
	_, k, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func directory(c *kube.Client) identity.Directory {
	return identity.DirectoryFunc(func(ctx context.Context) ([]identity.Record, error) {
		subs, err := c.ListSubstrates(ctx)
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

// TestAttestationEndToEnd runs the whole path on this machine: two
// anchors, declared by an operator a few kilometres apart (as anchors on
// the same site would be), challenge real identity endpoints over TLS,
// record signed measurements in Attestation objects of an in-memory API,
// and a holder that requires an attested receiver serves the substrate
// whose declared zone the measurements confirm, and refuses the one that
// declares a zone the measurements rule out. The round trips are those of
// localhost, so every substrate is within a few tens of kilometres of the
// anchors' declared point.
func TestAttestationEndToEnd(t *testing.T) {
	ctx := context.Background()
	c, _ := kubefake.New()
	now := time.Now()
	here := locatetest.Orleans
	w := locatetest.New(map[string]locate.Point{"site-a": here, "site-b": locate.Destination(here, 90, 15)}, now)
	if err := w.Install(ctx, c, "physis-system"); err != nil {
		t.Fatal(err)
	}
	res := &identity.Resolver{Dir: directory(c)}
	register := func(name, zone, jur string, key ed25519.PrivateKey, srv *identity.Server) {
		var eps []v1.Endpoint
		if srv != nil {
			ln, err := srv.Start("127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { ln.Close() })
			eps = []v1.Endpoint{{Transport: v1.TransportHTTPS, Address: ln.Addr()}}
		}
		s := &kube.Substrate{Spec: v1.SubstrateSpec{Physics: "cpu", Zone: zone, Jurisdiction: jur, Slots: 1},
			Status: v1.SubstrateStatus{PublicKey: hex.EncodeToString(key.Public().(ed25519.PublicKey)), Heartbeat: now, Endpoints: eps}}
		s.Meta.Name = name
		if _, err := c.ApplySubstrate(ctx, s); err != nil {
			t.Fatal(err)
		}
	}
	src := &locate.Source{C: c, Namespace: "physis-system", Zones: locate.BuiltinZones(), Policy: locate.Policy{MinAnchors: 2}, CacheFor: -1}
	honest, liar, quiet, holder := newKey(t), newKey(t), newKey(t), newKey(t)
	register("honest", "FR", "EU", honest, &identity.Server{Key: honest, Zone: "FR", Resolver: res, Store: &identity.MemStore{}, AnswerLocate: true})
	register("liar", "GB", "UK", liar, &identity.Server{Key: liar, Zone: "GB", Resolver: res, Store: &identity.MemStore{}, AnswerLocate: true})
	register("quiet", "FR", "EU", quiet, &identity.Server{Key: quiet, Zone: "FR", Resolver: res, Store: &identity.MemStore{}})
	store := &identity.MemStore{}
	store.Put("dataset", &identity.Object{Data: []byte("payload")})
	register("holder", "FR", "EU", holder, &identity.Server{Key: holder, Zone: "FR", Resolver: res, Store: store, Attested: src.Require})

	for name, k := range w.Keys {
		register(name, "FR", "EU", k, nil)
		an := &locate.Anchoring{Source: src, Key: k, Probes: 5, Logf: t.Logf, Client: &identity.Client{Key: k, Resolver: res}}
		if n, err := an.Round(ctx); err != nil || n != 2 {
			t.Fatalf("anchor %s recorded %d: %v", name, n, err)
		}
	}
	atts, err := c.ListAttestations(ctx)
	if err != nil || len(atts) != 2 || atts["quiet"] != nil {
		t.Fatalf("attestations %v: %v", atts, err)
	}
	if a := atts["honest"]; a.Status.Status != locate.Attested || len(a.Spec.Measurements) != 2 {
		t.Fatalf("honest: %+v", a.Status)
	}
	if a := atts["liar"]; a.Status.Status != locate.Refuted {
		t.Fatalf("liar: %+v", a.Status)
	}
	// The holder serves the attested receiver and refuses the others.
	for name, k := range map[string]ed25519.PrivateKey{"honest": honest, "liar": liar, "quiet": quiet} {
		cl := &identity.Client{Key: k, Resolver: res, Backoff: time.Millisecond}
		_, err := cl.Fetch(ctx, identity.Of(holder), "dataset")
		if name == "honest" && err != nil {
			t.Fatalf("attested receiver refused: %v", err)
		}
		if name != "honest" && !errors.Is(err, identity.ErrRefused) {
			t.Fatalf("%s: %v", name, err)
		}
		t.Logf("%s: %v", name, err)
	}
	// A measurement written by hand with a smaller round trip does not
	// verify, and the attestation falls to what is left.
	_, err = c.ModifyAttestation(ctx, "honest", func(a *kube.Attestation) {
		a.Spec.Measurements[0].RTTNanoseconds /= 2
		a.Spec.Measurements = a.Spec.Measurements[:1]
	})
	if err != nil {
		t.Fatal(err)
	}
	rec, _ := res.Resolve(ctx, identity.Of(honest))
	if v, _ := src.Verdict(ctx, rec); v.Status != locate.Insufficient {
		t.Fatalf("tampered: %+v", v)
	}
}

// TestAnchorRoundBoundsEachProbe: on the cluster an anchor outside the pod
// network spent its whole round waiting for TCP to give up on endpoints it
// could not reach, one after another, and never measured the substrates it
// could. A round now leaves out silent substrates, bounds each
// measurement and measures substrates in parallel.
func TestAnchorRoundBoundsEachProbe(t *testing.T) {
	ctx := context.Background()
	c, _ := kubefake.New()
	now := time.Now()
	res := &identity.Resolver{Dir: directory(c)}
	add := func(name string, key ed25519.PrivateKey, addr string, beat time.Time) {
		s := &kube.Substrate{Spec: v1.SubstrateSpec{Physics: "cpu", Zone: "FR", Jurisdiction: "EU", Slots: 1},
			Status: v1.SubstrateStatus{PublicKey: hex.EncodeToString(key.Public().(ed25519.PublicKey)), Heartbeat: beat,
				Endpoints: []v1.Endpoint{{Transport: v1.TransportHTTPS, Address: addr}}}}
		s.Meta.Name = name
		if _, err := c.ApplySubstrate(ctx, s); err != nil {
			t.Fatal(err)
		}
	}
	serve := func(k ed25519.PrivateKey) string {
		ln, err := (&identity.Server{Key: k, Zone: "FR", Resolver: res, Store: &identity.MemStore{}, AnswerLocate: true}).Start("127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { ln.Close() })
		return ln.Addr()
	}
	near, silent, anchor := newKey(t), newKey(t), newKey(t)
	add("near", near, serve(near), now)
	// An address of a network this machine has no route into, as a pod IP
	// of another cluster is to an anchor outside it: the dial hangs.
	for i := 0; i < 5; i++ {
		add(fmt.Sprintf("unreachable-%d", i), newKey(t), fmt.Sprintf("10.255.255.%d:7443", i+1), now)
	}
	add("silent", silent, serve(silent), now.Add(-time.Hour))
	src := &locate.Source{C: c, Namespace: "physis-system", Zones: locate.BuiltinZones(), Policy: locate.Policy{MinAnchors: 1}, CacheFor: -1}
	an := &locate.Anchoring{Source: src, Key: anchor, Probes: 2, Logf: t.Logf, Timeout: 500 * time.Millisecond,
		Client: &identity.Client{Key: anchor, Resolver: res}}
	began := time.Now()
	n, err := an.Round(ctx)
	if err != nil || n != 1 {
		t.Fatalf("recorded %d: %v", n, err)
	}
	if d := time.Since(began); d > 3*time.Second {
		t.Fatalf("the round took %v: unreachable endpoints held it up", d)
	}
	atts, _ := c.ListAttestations(ctx)
	if atts["near"] == nil || atts["silent"] != nil {
		t.Fatalf("attestations: %v", atts)
	}
}
