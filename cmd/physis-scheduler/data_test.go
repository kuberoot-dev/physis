package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"testing"
	"time"

	v1 "github.com/kuberoot-dev/physis/api/v1alpha1"
	"github.com/kuberoot-dev/physis/pkg/identity"
	"github.com/kuberoot-dev/physis/pkg/kube"
	"github.com/kuberoot-dev/physis/pkg/learn"
	"github.com/kuberoot-dev/physis/pkg/plan"
	"github.com/kuberoot-dev/physis/pkg/reason"
)

func substrate(t *testing.T, name, zone string, heartbeat time.Time) (*kube.Substrate, identity.ID) {
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	s := &kube.Substrate{Spec: v1.SubstrateSpec{Zone: zone, Jurisdiction: "EU"}, Status: v1.SubstrateStatus{PublicKey: hex.EncodeToString(pub), Heartbeat: heartbeat}}
	s.Meta.Name = name
	id, _ := identity.FromPublicKey(pub)
	return s, id
}

// spec.data resolves to the holder's substrate and zone; a malformed
// digest, an unknown or silent holder, and a dataZone that disagrees are
// refused with codes.
func TestDataForResolvesTheHolder(t *testing.T) {
	now := time.Now().UTC()
	h, hid := substrate(t, "holder", "DE", now)
	gone, gid := substrate(t, "gone", "DE", now.Add(-time.Hour))
	subs := []*kube.Substrate{h, gone}
	digest := identity.Digest([]byte("x"))
	spec := &v1.ProblemSpec{Data: &v1.DataRef{Digest: digest, Bytes: 1, Holder: hid.String(), Jurisdictions: []string{"EU"}}}
	d, r := dataFor(context.Background(), spec, subs, now)
	if r != nil || d.HolderSubstrate != "holder" || d.Zone != "DE" || d.Holder != hid.String() || d.Bytes != 1 || d.Jurisdictions[0] != "EU" {
		t.Fatalf("%+v %v", d, r)
	}
	_, other := substrate(t, "other", "FR", now)
	for _, c := range []struct {
		mut  func(*v1.ProblemSpec)
		code string
	}{
		{func(s *v1.ProblemSpec) { s.Data.Digest = "sha256:12" }, reason.InvalidRequest},
		{func(s *v1.ProblemSpec) { s.Data.Holder = "physis:nope" }, reason.InvalidRequest},
		{func(s *v1.ProblemSpec) { s.Data.Holder = other.String() }, reason.DataUnavailable},
		{func(s *v1.ProblemSpec) { s.Data.Holder = gid.String() }, reason.DataUnavailable},
		{func(s *v1.ProblemSpec) { s.DataZone = "FR" }, reason.InvalidRequest},
		{func(s *v1.ProblemSpec) { s.DataBytes = 2 }, reason.InvalidRequest},
	} {
		sp := *spec
		dr := *spec.Data
		sp.Data = &dr
		c.mut(&sp)
		if _, r := dataFor(context.Background(), &sp, subs, now); r == nil || r.code != c.code {
			t.Errorf("%+v: got %v, want %s", sp, r, c.code)
		}
	}
}

// A refused receiver is not planned again; corrupted data and too many
// failures end the problem.
func TestAfterFailedMoves(t *testing.T) {
	live := []*plan.Substrate{{Name: "a"}, {Name: "b"}}
	st := &v1.ProblemStatus{MoveFailures: []v1.MoveFailure{{Substrate: "a", Code: reason.MoveRefused}}}
	out, r := afterFailedMoves(st, live, nil)
	if r != nil || len(out) != 1 || out[0].Name != "b" {
		t.Fatalf("%v %v", out, r)
	}
	st.MoveFailures = append(st.MoveFailures, v1.MoveFailure{Substrate: "b", Code: reason.MoveFailed}, v1.MoveFailure{Substrate: "b", Code: reason.MoveFailed})
	if _, r = afterFailedMoves(st, live, nil); r == nil || r.code != reason.MoveFailed {
		t.Fatalf("three failures: %v", r)
	}
	st.MoveFailures = []v1.MoveFailure{{Substrate: "b", Code: reason.DataCorrupt}}
	if _, r = afterFailedMoves(st, live, nil); r == nil || r.code != reason.DataCorrupt {
		t.Fatalf("corrupt data: %v", r)
	}
}

// A measured move teaches the link its time, scaled to the bytes that
// really moved.
func TestLearnMove(t *testing.T) {
	s := &scheduler{store: learn.NewStore()}
	st := &v1.ProblemStatus{Plan: &plan.Candidate{Move: &plan.Move{Link: "de-fr", Bytes: 1000, ModelSeconds: 10}},
		Result: &v1.Result{MoveBytes: 500, MoveSeconds: 10}}
	s.learnMove(st)
	if c := s.store.Correct(plan.LinkKey("de-fr"), "seconds"); c != 2 {
		t.Fatalf("correction %v, want 2 (half the bytes took the predicted full time)", c)
	}
	// A move through the mailbox, a hundred times slower, leaves the
	// link's speed as it was.
	relayed := &v1.ProblemStatus{Plan: &plan.Candidate{Move: &plan.Move{Link: "de-fr", Bytes: 1000, ModelSeconds: 10}},
		Result: &v1.Result{MoveBytes: 1000, MoveSeconds: 1000, MoveVia: v1.TransportRelay}}
	s.learnMove(relayed)
	if c := s.store.Correct(plan.LinkKey("de-fr"), "seconds"); c != 2 {
		t.Fatalf("correction %v after a relayed move, want 2", c)
	}
	// Nor does a move that came from a fallback holder over another link.
	fallback := &v1.ProblemStatus{Plan: &plan.Candidate{Move: &plan.Move{Link: "de-fr", Bytes: 1000, ModelSeconds: 10}},
		Result: &v1.Result{MoveBytes: 1000, MoveSeconds: 1000, MoveVia: "quic", MoveLink: "pl-fr"}}
	s.learnMove(fallback)
	if c := s.store.Correct(plan.LinkKey("de-fr"), "seconds"); c != 2 {
		t.Fatalf("correction %v after a move over another link, want 2", c)
	}
}
