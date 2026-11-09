package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	v1 "github.com/kuberoot-dev/physis/api/v1alpha1"
	"github.com/kuberoot-dev/physis/pkg/device"
	"github.com/kuberoot-dev/physis/pkg/identity"
	"github.com/kuberoot-dev/physis/pkg/instances"
	"github.com/kuberoot-dev/physis/pkg/kube"
	"github.com/kuberoot-dev/physis/pkg/kube/kubefake"
	"github.com/kuberoot-dev/physis/pkg/plan"
	"github.com/kuberoot-dev/physis/pkg/reason"
	"github.com/kuberoot-dev/physis/pkg/receipt"
)

// A 4-cycle in the Gset format: the maximum cut is 4.
var ring = []byte("4 4\n1 2 1\n2 3 1\n3 4 1\n4 1 1\n")

type stand struct {
	t     *testing.T
	c     *kube.Client
	dest  *agent
	hkey  ed25519.PrivateKey
	hdir  string
	ln    *identity.Listener
	count int
}

func newKey(t *testing.T) ed25519.PrivateKey {
	_, k, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// newStand starts two in-process agents: a holder in DE serving the files
// of its object directory under the given jurisdictions, and this
// process's agent as the destination in FR. Both are registered as
// Substrates in an in-memory API server, the way their heartbeats register
// them, and the destination resolves the holder from there.
func newStand(t *testing.T, holderJurisdictions []string) *stand {
	t.Helper()
	tmp := t.TempDir()
	*name, *zone, *physics, *jurisdiction = "dest", "FR", "cpu", "EU"
	*stateDir, *objectsDir, *chunksDir = filepath.Join(tmp, "dest"), filepath.Join(tmp, "dest", "objects"), ""
	c, _ := kubefake.New()
	s := &stand{t: t, c: c, hkey: newKey(t), hdir: filepath.Join(tmp, "holder")}
	if err := os.MkdirAll(s.hdir, 0o700); err != nil {
		t.Fatal(err)
	}
	dkey := newKey(t)
	s.dest = &agent{c: c, model: device.Builtin(device.CPU), loader: &instances.Loader{Dir: tmp}, sem: make(chan struct{}, 1),
		priv: dkey, signer: receipt.NewSigner(dkey, 0, ""), best: map[string]float64{"ring": 4}, fetchBackoff: time.Millisecond}
	// The holder is another agent: the same identity endpoint, its own key,
	// zone and store.
	srv := s.dest.identityServer(s.hkey, "DE", identity.DirStore{Dir: s.hdir, Jurisdictions: holderJurisdictions})
	ln, err := srv.Start("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	s.ln = ln
	ctx := context.Background()
	for _, sub := range []struct {
		name, zone string
		key        ed25519.PrivateKey
		ep         []v1.Endpoint
	}{{"holder", "DE", s.hkey, []v1.Endpoint{{Transport: v1.TransportHTTPS, Address: ln.Addr()}}}, {"dest", "FR", dkey, nil}} {
		k := &kube.Substrate{Spec: v1.SubstrateSpec{Physics: "cpu", Zone: sub.zone, Jurisdiction: "EU", Slots: 1},
			Status: v1.SubstrateStatus{PublicKey: hex.EncodeToString(sub.key.Public().(ed25519.PublicKey)), Heartbeat: time.Now().UTC(), Endpoints: sub.ep}}
		k.Meta.Name = sub.name
		if _, err := c.ApplySubstrate(ctx, k); err != nil {
			t.Fatal(err)
		}
	}
	return s
}

// problem creates a claimed problem on the destination whose plan moves
// data from the holder.
func (s *stand) problem(data []byte) *kube.Problem {
	s.t.Helper()
	s.count++
	digest := identity.Digest(data)
	now := time.Now().UTC()
	p := &kube.Problem{
		Meta: metav1.ObjectMeta{Namespace: "work", Name: "ring-" + string(rune('a'+s.count)), UID: types.UID("u" + string(rune('a'+s.count)))},
		Spec: v1.ProblemSpec{Class: "maxcut", Instance: v1.InstanceRef{Gset: "ring"}, Quality: 0.9, Policy: "min-carbon",
			Data: &v1.DataRef{Digest: digest, Bytes: int64(len(data)), Holder: identity.Of(s.hkey).String()}},
		Status: v1.ProblemStatus{Phase: v1.PhaseRunning, ClaimedBy: "dest", ClaimedAt: &now,
			Plan: &plan.Candidate{Substrate: "dest", Zone: "FR", Physics: device.CPU, Algorithm: "exact", Effort: "full", Start: now,
				Move: &plan.Move{From: identity.Of(s.hkey).String(), FromSubstrate: "holder", To: identity.Of(s.dest.priv).String(), ToSubstrate: "dest",
					Digest: digest, Link: "de-fr", Bytes: float64(len(data)), Start: now}}},
	}
	created, err := s.c.CreateProblem(context.Background(), p)
	if err != nil {
		s.t.Fatal(err)
	}
	// CreateProblem writes the spec; the status is the scheduler's and the
	// claim's, written as they write it.
	created.Status = p.Status
	if created, err = s.c.UpdateProblemStatus(context.Background(), created); err != nil {
		s.t.Fatal(err)
	}
	return created
}

func (s *stand) get(p *kube.Problem) *kube.Problem {
	s.t.Helper()
	got, err := s.c.GetProblem(context.Background(), p.Meta.Namespace, p.Meta.Name)
	if err != nil {
		s.t.Fatal(err)
	}
	return got
}

// The destination moves the dataset from the holder by identity, checks
// the digest, keeps the data, computes on exactly those bytes, and the
// signed receipt records the move.
func TestMoveByIdentityThenCompute(t *testing.T) {
	s := newStand(t, []string{"EU"})
	// The holder keeps the dataset under a name of its own; it is asked
	// for it by content.
	if err := os.WriteFile(filepath.Join(s.hdir, "ring.txt"), ring, 0o600); err != nil {
		t.Fatal(err)
	}
	p := s.problem(ring)
	ctx := context.Background()
	s.dest.execute(ctx, p)

	got := s.get(p)
	if got.Status.Phase != v1.PhaseSucceeded || got.Status.Result == nil {
		t.Fatalf("not computed: %+v", got.Status)
	}
	res := got.Status.Result
	if res.Value != 4 || res.Quality != 1 {
		t.Fatalf("computed on other data than the ring: value %v quality %v", res.Value, res.Quality)
	}
	if res.MoveBytes != int64(len(ring)) || res.MoveSeconds <= 0 {
		t.Fatalf("result does not carry the measured move: %+v", res)
	}
	rs, err := s.c.ListReceipts(ctx, "work")
	if err != nil || len(rs) != 1 {
		t.Fatalf("receipts: %v %d", err, len(rs))
	}
	r := rs[0]
	if err := receipt.Verify(r, ""); err != nil {
		t.Fatal(err)
	}
	m := r.Move
	if r.DataDigest != identity.Digest(ring) || m == nil || m.Digest != r.DataDigest || m.Bytes != int64(len(ring)) ||
		m.From != identity.Of(s.hkey).String() || m.To != identity.Of(s.dest.priv).String() || m.Link != "de-fr" || m.Via != v1.TransportHTTPS || m.Seconds <= 0 {
		t.Fatalf("receipt move: %+v (data %s)", m, r.DataDigest)
	}
	// The destination now holds the data by content, in its chunk store.
	if o, err := localStore().Get(identity.Digest(ring)); err != nil {
		t.Fatalf("moved data not kept: %v", err)
	} else if b, _ := o.Bytes(); string(b) != string(ring) {
		t.Fatal("kept other bytes")
	}
}

// A corrupted holder serves other bytes under the digest. The destination
// refuses them before computing: the problem goes back to the pool with
// DataCorrupt and a record of the failure, and no receipt is written.
func TestCorruptedHolderFailsTheMoveNotTheComputation(t *testing.T) {
	s := newStand(t, []string{"EU"})
	bad := []byte("4 4\n1 2 1\n2 3 1\n3 4 1\n4 2 1\n")
	if err := os.WriteFile(filepath.Join(s.hdir, identity.Digest(ring)), bad, 0o600); err != nil {
		t.Fatal(err)
	}
	p := s.problem(ring)
	s.dest.execute(context.Background(), p)
	got := s.get(p).Status
	if got.Phase != v1.PhasePending || got.Plan != nil || got.ClaimedBy != "" || got.Result != nil || got.Replans != 1 {
		t.Fatalf("not returned to the pool: %+v", got)
	}
	if !slices.Equal(got.ReasonCodes, []string{reason.DataCorrupt}) || len(got.MoveFailures) != 1 ||
		got.MoveFailures[0].Code != reason.DataCorrupt || got.MoveFailures[0].Substrate != "dest" || got.MoveFailures[0].Holder != identity.Of(s.hkey).String() {
		t.Fatalf("failure not recorded: %+v", got)
	}
	if rs, _ := s.c.ListReceipts(context.Background(), "work"); len(rs) != 0 {
		t.Fatalf("a receipt for data that was never used: %+v", rs[0])
	}
	if chunkStore().Has(identity.Digest(ring)) {
		t.Fatal("corrupted bytes were kept")
	}
}

// A holder whose policy does not allow the receiver refuses by its
// authenticated identity; the move fails with MoveRefused.
func TestHolderPolicyRefusesTheMove(t *testing.T) {
	s := newStand(t, []string{"CH"})
	if err := os.WriteFile(filepath.Join(s.hdir, "ring.txt"), ring, 0o600); err != nil {
		t.Fatal(err)
	}
	p := s.problem(ring)
	s.dest.execute(context.Background(), p)
	got := s.get(p).Status
	if got.Phase != v1.PhasePending || !slices.Equal(got.ReasonCodes, []string{reason.MoveRefused}) {
		t.Fatalf("refusal: %+v", got)
	}
}

// The claim comes at the start of the move step, before the work's start,
// so the data can arrive in time.
func TestClaimAtMoveStart(t *testing.T) {
	*name = "dest"
	now := time.Now().UTC()
	st := &v1.ProblemStatus{Plan: &plan.Candidate{Start: now.Add(time.Minute), Move: &plan.Move{ToSubstrate: "dest", Start: now}}}
	if !claimAt(st).Equal(now) {
		t.Fatalf("claim at %v", claimAt(st))
	}
	st.Plan.Move = nil
	if !claimAt(st).Equal(now.Add(time.Minute)) {
		t.Fatal("without a move the claim waits for the start")
	}
}
