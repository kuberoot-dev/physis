package main

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	v1 "github.com/kuberoot-dev/physis/api/v1alpha1"
	"github.com/kuberoot-dev/physis/pkg/identity"
	"github.com/kuberoot-dev/physis/pkg/kube"
	"github.com/kuberoot-dev/physis/pkg/mandate"
	"github.com/kuberoot-dev/physis/pkg/reason"
	"github.com/kuberoot-dev/physis/pkg/submit"
)

// mandateFor writes a person's mandate for namespace work, delegating to
// bot, and the principals ConfigMap that trusts her key.
func (s *stand) mandateFor(bot []byte) *mandate.Mandate {
	s.t.Helper()
	person := newKey(s.t)
	m := mandate.Mandate{Principal: "anna", Namespace: "work", NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		Autonomy: mandate.Directed, Delegates: []mandate.Delegate{{Identity: identity.Of(bot).String(), Name: "bot"}}}
	m.Sign(person)
	o := &kube.Object[mandate.Mandate, struct{}]{Spec: m}
	o.Meta.Name, o.Meta.Namespace = "anna", "work"
	u, err := kube.Encode("Mandate", o)
	if err != nil {
		s.t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := s.c.D.Resource(kube.Mandates).Namespace("work").Create(ctx, u, metav1.CreateOptions{}); err != nil {
		s.t.Fatal(err)
	}
	cm := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": "ConfigMap",
		"metadata": map[string]any{"name": "principals", "namespace": "physis-system"}, "data": map[string]any{"anna": m.Key}}}
	if _, err := s.c.D.Resource(configMaps).Namespace("physis-system").Create(ctx, cm, metav1.CreateOptions{}); err != nil {
		s.t.Fatal(err)
	}
	return &m
}

// signedProblem is s.problem signed by priv under m; tamper changes the
// spec after signing.
func (s *stand) signedProblem(data []byte, priv []byte, m *mandate.Mandate, tamper bool) *kube.Problem {
	s.t.Helper()
	p := s.problem(data)
	p.Spec.Mandate = "anna"
	p.Spec.RequestID = "req-" + p.Meta.Name
	if priv != nil {
		if err := submit.Sign(priv, "work", &p.Spec, m); err != nil {
			s.t.Fatal(err)
		}
	}
	if tamper {
		p.Spec.Quality = 0.5
	}
	u, err := s.c.D.Resource(kube.Problems).Namespace("work").Get(context.Background(), p.Meta.Name, metav1.GetOptions{})
	if err != nil {
		s.t.Fatal(err)
	}
	cur, _ := kube.Decode[v1.ProblemSpec, v1.ProblemStatus](u)
	cur.Spec = p.Spec
	nu, _ := kube.Encode("Problem", cur)
	if _, err := s.c.D.Resource(kube.Problems).Namespace("work").Update(context.Background(), nu, metav1.UpdateOptions{}); err != nil {
		s.t.Fatal(err)
	}
	return s.get(p)
}

// TestAgentChecksTheSubmission: the agent verifies who asked before it
// moves or computes anything; the receipt of signed work names the
// workload, the signer and the mandate, and verifies offline.
func TestAgentChecksTheSubmission(t *testing.T) {
	s := newStand(t, []string{"EU"})
	*namespace = "physis-system"
	*agentRequireSigned = true
	defer func() { *agentRequireSigned = false }()
	if err := os.WriteFile(filepath.Join(s.hdir, "ring.txt"), ring, 0o600); err != nil {
		t.Fatal(err)
	}
	bot := newKey(t)
	m := s.mandateFor(bot)
	ctx := context.Background()

	for _, c := range []struct {
		name   string
		signer []byte
		tamper bool
		code   string
	}{
		{"unsigned", nil, false, reason.SignatureMissing},
		{"tampered", bot, true, reason.SignatureInvalid},
		{"stranger", newKey(t), false, reason.SignerNotDelegated},
	} {
		p := s.signedProblem(ring, c.signer, m, c.tamper)
		s.dest.execute(ctx, p)
		got := s.get(p).Status
		if got.Phase != v1.PhaseRejected || !slices.Equal(got.ReasonCodes, []string{c.code}) || got.Result != nil {
			t.Errorf("%s: %s %v, want rejected with %s", c.name, got.Phase, got.ReasonCodes, c.code)
		}
	}
	if _, err := os.Stat(filepath.Join(objectsPath(), identity.Digest(ring))); err == nil {
		t.Fatal("data was moved for work that was refused")
	}
	if rs, _ := s.c.ListReceipts(ctx, "work"); len(rs) != 0 {
		t.Fatalf("receipts for refused work: %d", len(rs))
	}

	p := s.signedProblem(ring, bot, m, false)
	s.dest.execute(ctx, p)
	if got := s.get(p).Status; got.Phase != v1.PhaseSucceeded {
		t.Fatalf("signed work did not run: %+v", got)
	}
	rs, err := s.c.ListReceipts(ctx, "work")
	if err != nil || len(rs) != 1 {
		t.Fatalf("receipts: %d %v", len(rs), err)
	}
	r := rs[0]
	want, _ := submit.WorkloadID("work", &p.Spec, m.ID())
	if r.Workload != want || r.Submitter != identity.Of(bot).String() || r.MandateID != m.ID() || r.DataDigest != identity.Digest(ring) {
		t.Fatalf("receipt does not bind the workload: %+v", r)
	}
	// The receipt alone shows who asked.
	if err := submit.VerifySignature(r.Workload, r.Submitter, r.SubmissionSignature); err != nil {
		t.Fatal(err)
	}
}
