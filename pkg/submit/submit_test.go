package submit

import (
	"crypto/ed25519"
	"crypto/rand"
	"testing"
	"time"

	v1 "github.com/kuberoot-dev/physis/api/v1alpha1"
	"github.com/kuberoot-dev/physis/pkg/identity"
	"github.com/kuberoot-dev/physis/pkg/kube"
	"github.com/kuberoot-dev/physis/pkg/mandate"
	"github.com/kuberoot-dev/physis/pkg/reason"
)

var now = time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)

func key(t *testing.T) ed25519.PrivateKey {
	t.Helper()
	_, k, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// world is a person, the agent she delegates to, and her mandate.
type world struct {
	person, agent ed25519.PrivateKey
	m             *mandate.Mandate
}

func newWorld(t *testing.T) *world {
	w := &world{person: key(t), agent: key(t)}
	until := now.Add(30 * time.Minute)
	w.m = &mandate.Mandate{Principal: "anna", Namespace: "team-a", NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour),
		Autonomy: mandate.Directed, Delegates: []mandate.Delegate{{Identity: identity.Of(w.agent).String(), Name: "planner-bot", NotAfter: &until}}}
	w.m.Sign(w.person)
	if err := w.m.Verify(map[string]string{"anna": w.m.Key}); err != nil {
		t.Fatal(err)
	}
	return w
}

func spec() *v1.ProblemSpec {
	deadline := now.Add(time.Hour)
	return &v1.ProblemSpec{Class: "maxcut", Instance: v1.InstanceRef{Gset: "G22"}, Quality: 0.97, Policy: "min-carbon",
		Deadline: &deadline, Mandate: "anna-team-a", RequestID: "job-1", DataBytes: 1.5e6,
		Data: &v1.DataRef{Digest: "sha256:" + string(make64('a')), Bytes: 245760, Holder: identity.Of(make32()).String()}}
}

func make64(c byte) []byte {
	b := make([]byte, 64)
	for i := range b {
		b[i] = c
	}
	return b
}

func make32() ed25519.PrivateKey { return ed25519.NewKeyFromSeed(make([]byte, 32)) }

func code(t *testing.T, e *Error) string {
	t.Helper()
	if e == nil {
		return ""
	}
	return e.Code
}

func TestSignedByDelegate(t *testing.T) {
	w := newWorld(t)
	s := spec()
	if err := Sign(w.agent, "team-a", s, w.m); err != nil {
		t.Fatal(err)
	}
	wl, e := Verify("team-a", s, w.m, true, now)
	if e != nil {
		t.Fatal(e)
	}
	if wl.Signer != identity.Of(w.agent).String() || wl.Mandate != w.m.ID() {
		t.Fatalf("workload identity %+v", wl)
	}
	// What a receipt keeps is enough to check who asked, offline.
	if err := VerifySignature(wl.ID, s.Submission.Signer, s.Submission.Signature); err != nil {
		t.Fatal(err)
	}
	// The person may sign her own work without being listed.
	p := spec()
	if err := Sign(w.person, "team-a", p, w.m); err != nil {
		t.Fatal(err)
	}
	if _, e := Verify("team-a", p, w.m, true, now); e != nil {
		t.Fatalf("principal's own signature: %v", e)
	}
}

// TestSurvivesTheAPIServer: the problem and the mandate are written as
// objects and read back by the scheduler and the agent; the signature
// must still verify after that trip.
func TestSurvivesTheAPIServer(t *testing.T) {
	w := newWorld(t)
	s := spec()
	if err := Sign(w.agent, "team-a", s, w.m); err != nil {
		t.Fatal(err)
	}
	p := &kube.Problem{Spec: *s}
	u, err := kube.Encode("Problem", p)
	if err != nil {
		t.Fatal(err)
	}
	back, err := kube.Decode[v1.ProblemSpec, v1.ProblemStatus](u)
	if err != nil {
		t.Fatal(err)
	}
	mu, err := kube.Encode("Mandate", &kube.Object[mandate.Mandate, struct{}]{Spec: *w.m})
	if err != nil {
		t.Fatal(err)
	}
	mback, err := kube.Decode[mandate.Mandate, struct{}](mu)
	if err != nil {
		t.Fatal(err)
	}
	if _, e := Verify("team-a", &back.Spec, &mback.Spec, true, now); e != nil {
		t.Fatalf("after the round trip: %v", e)
	}
}

func TestRefusals(t *testing.T) {
	w := newWorld(t)
	signedSpec := func(priv ed25519.PrivateKey) *v1.ProblemSpec {
		s := spec()
		if err := Sign(priv, "team-a", s, w.m); err != nil {
			t.Fatal(err)
		}
		return s
	}
	cases := []struct {
		name     string
		ns       string
		spec     func() *v1.ProblemSpec
		m        func() *mandate.Mandate
		at       time.Time
		required bool
		want     string
	}{
		{name: "unsigned, required", spec: spec, want: reason.SignatureMissing, required: true},
		{name: "unsigned, not required", spec: spec, want: ""},
		{name: "spec changed after signing", spec: func() *v1.ProblemSpec { s := signedSpec(w.agent); s.Budget.Joules = 1e12; return s }, want: reason.SignatureInvalid},
		{name: "dataset swapped", spec: func() *v1.ProblemSpec {
			s := signedSpec(w.agent)
			s.Data.Digest = "sha256:" + string(make64('b'))
			return s
		}, want: reason.SignatureInvalid},
		{name: "moved to another namespace", ns: "team-b", spec: func() *v1.ProblemSpec { return signedSpec(w.agent) }, want: reason.SignatureInvalid},
		{name: "another version of the mandate", spec: func() *v1.ProblemSpec { return signedSpec(w.agent) }, m: func() *mandate.Mandate {
			c := *w.m
			c.JoulesPerDay = 5
			c.Sign(w.person)
			return &c
		}, want: reason.SignatureInvalid},
		{name: "no mandate", spec: func() *v1.ProblemSpec { return signedSpec(w.agent) }, m: func() *mandate.Mandate { return nil }, want: reason.SignerNotDelegated},
		{name: "signer not delegated", spec: func() *v1.ProblemSpec { return signedSpec(key(t)) }, want: reason.SignerNotDelegated},
		{name: "delegation ended", spec: func() *v1.ProblemSpec { return signedSpec(w.agent) }, at: now.Add(45 * time.Minute), want: reason.SignerNotDelegated},
		{name: "mandate expired", spec: func() *v1.ProblemSpec { return signedSpec(w.person) }, at: now.Add(2 * time.Hour), want: reason.SignerNotDelegated},
		{name: "signature of another key under the delegate's name", spec: func() *v1.ProblemSpec {
			s := signedSpec(key(t))
			s.Submission.Signer = identity.Of(w.agent).String()
			return s
		}, want: reason.SignatureInvalid},
		{name: "malformed signer", spec: func() *v1.ProblemSpec { s := signedSpec(w.agent); s.Submission.Signer = "physis:zz"; return s }, want: reason.SignatureInvalid},
		{name: "no requestID", spec: func() *v1.ProblemSpec {
			s := spec()
			s.RequestID = ""
			Sign(w.agent, "team-a", s, w.m)
			return s
		}, want: reason.SignatureInvalid},
		{name: "bad signature, not required", spec: func() *v1.ProblemSpec { s := signedSpec(w.agent); s.Quality = 0.5; return s }, want: reason.SignatureInvalid},
	}
	for _, c := range cases {
		ns := c.ns
		if ns == "" {
			ns = "team-a"
		}
		m := w.m
		if c.m != nil {
			m = c.m()
		}
		at := now
		if !c.at.IsZero() {
			at = c.at
		}
		wl, e := Verify(ns, c.spec(), m, c.required, at)
		if got := code(t, e); got != c.want {
			t.Errorf("%s: code %q (%v), want %q", c.name, got, e, c.want)
		}
		if c.want == "" && wl != nil {
			t.Errorf("%s: an unsigned problem got a workload identity", c.name)
		}
	}
}

func TestWorkloadIDBindsEverything(t *testing.T) {
	s := spec()
	a, _ := WorkloadID("team-a", s, "mandate:sha256:1")
	b, _ := WorkloadID("team-b", s, "mandate:sha256:1")
	c, _ := WorkloadID("team-a", s, "mandate:sha256:2")
	s.Submission = &v1.Submission{Signer: "x"}
	d, _ := WorkloadID("team-a", s, "mandate:sha256:1")
	if a == b || a == c || a != d {
		t.Fatalf("workload ids: %s %s %s %s", a, b, c, d)
	}
}
