package main

import (
	"context"
	"slices"
	"testing"
	"time"

	v1 "github.com/kuberoot-dev/physis/api/v1alpha1"
	"github.com/kuberoot-dev/physis/pkg/identity"
	"github.com/kuberoot-dev/physis/pkg/kube"
	"github.com/kuberoot-dev/physis/pkg/plan"
	"github.com/kuberoot-dev/physis/pkg/reason"
)

// Holders are the listed ones and those announcing the digest; silent and
// unknown holders are left out, and the problem is refused only when none
// is left.
func TestDataForReplicasAndAnnouncements(t *testing.T) {
	now := time.Now().UTC()
	digest := identity.Digest([]byte("x"))
	a, aid := substrate(t, "a", "DE", now)
	b, bid := substrate(t, "b", "PL", now)
	c, cid := substrate(t, "c", "FR", now)
	gone, gid := substrate(t, "gone", "DE", now.Add(-time.Hour))
	c.Status.Holds = []string{identity.Digest([]byte("other")), digest}
	gone.Status.Holds = []string{digest}
	subs := []*kube.Substrate{a, b, c, gone}
	spec := &v1.ProblemSpec{Data: &v1.DataRef{Digest: digest, Bytes: 1, Holder: aid.String(), Holders: []string{bid.String(), gid.String()}}}
	d, r := dataFor(context.Background(), spec, subs, now)
	if r != nil {
		t.Fatal(r)
	}
	var got []string
	for _, h := range d.Holders {
		got = append(got, h.Substrate)
	}
	if !slices.Equal(got, []string{"a", "b", "c"}) || d.Holder != aid.String() || d.Zone != "DE" {
		t.Fatalf("holders %v, primary %s", got, d.HolderSubstrate)
	}
	if d.Holders[2].Identity != cid.String() || d.Holders[2].Zone != "FR" {
		t.Fatalf("announced holder %+v", d.Holders[2])
	}
	// No holder named at all: the announcements are enough.
	spec.Data.Holder, spec.Data.Holders = "", nil
	if d, r = dataFor(context.Background(), spec, subs, now); r != nil || len(d.Holders) != 1 || d.HolderSubstrate != "c" {
		t.Fatalf("by announcement: %+v %v", d, r)
	}
	// Nobody holds it.
	c.Status.Holds = nil
	if _, r = dataFor(context.Background(), spec, subs, now); r == nil || r.code != reason.DataUnavailable {
		t.Fatalf("no holder: %v", r)
	}
	spec.Data.Holders = []string{"physis:bad"}
	if _, r = dataFor(context.Background(), spec, subs, now); r == nil || r.code != reason.InvalidRequest {
		t.Fatalf("malformed replica: %v", r)
	}
}

// With replicas, a holder that served corrupted bytes is not asked again
// and a refusal is remembered for its pair; the problem ends only when no
// holder is left.
func TestAfterFailedMovesWithReplicas(t *testing.T) {
	d := &plan.Data{Holders: []plan.Holder{{Identity: "physis:a", Substrate: "a"}, {Identity: "physis:b", Substrate: "b"}}}
	st := &v1.ProblemStatus{MoveFailures: []v1.MoveFailure{
		{Substrate: "r", Holder: "physis:a", Code: reason.DataCorrupt},
		{Substrate: "r", Holder: "physis:b", Code: reason.MoveRefused},
	}}
	live := []*plan.Substrate{{Name: "r"}, {Name: "s"}}
	out, r := afterFailedMoves(st, live, d)
	if r != nil || len(out) != 2 || len(d.Holders) != 1 || d.Holder != "physis:b" || !slices.Equal(d.Holders[0].Refused, []string{"r"}) {
		t.Fatalf("%v %+v", r, d)
	}
	d.Holders = []plan.Holder{{Identity: "physis:a"}, {Identity: "physis:b"}}
	st.MoveFailures = append(st.MoveFailures, v1.MoveFailure{Holder: "physis:b", Code: reason.DataCorrupt})
	if _, r = afterFailedMoves(st, live, d); r == nil || r.code != reason.DataCorrupt {
		t.Fatalf("all corrupt: %v", r)
	}
	d.Holders = []plan.Holder{{Identity: "physis:a"}, {Identity: "physis:b"}}
	st.MoveFailures = nil
	for range 2 * v1.MaxMoveFailures {
		st.MoveFailures = append(st.MoveFailures, v1.MoveFailure{Holder: "physis:a", Code: reason.MoveFailed})
	}
	if _, r = afterFailedMoves(st, live, d); r == nil || r.code != reason.MoveFailed {
		t.Fatalf("too many failures: %v", r)
	}
}

func TestReturnFor(t *testing.T) {
	now := time.Now().UTC()
	a, aid := substrate(t, "a", "DE", now)
	shape := plan.Shape{Class: plan.MaxCut, N: 800}
	spec := &v1.ProblemSpec{ReturnTo: aid.String()}
	rt, r := returnFor(context.Background(), spec, []*kube.Substrate{a}, shape)
	if r != nil || rt.To != aid.String() || rt.ToSubstrate != "a" || rt.Zone != "DE" || rt.Bytes != 800 {
		t.Fatalf("%+v %v", rt, r)
	}
	spec.ReturnTo = v1.ReturnToHolder
	if _, r = returnFor(context.Background(), spec, nil, shape); r == nil || r.code != reason.InvalidRequest {
		t.Fatal("return to the holder of no data")
	}
	spec.Data = &v1.DataRef{}
	if rt, r = returnFor(context.Background(), spec, nil, shape); r != nil || !rt.Holder {
		t.Fatalf("%+v %v", rt, r)
	}
	_, other := substrate(t, "x", "FR", now)
	spec.ReturnTo = other.String()
	if _, r = returnFor(context.Background(), spec, []*kube.Substrate{a}, shape); r == nil {
		t.Fatal("returned to an unregistered identity")
	}
}
