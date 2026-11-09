package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"slices"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"

	v1 "github.com/kuberoot-dev/physis/api/v1alpha1"
	"github.com/kuberoot-dev/physis/pkg/identity"
	"github.com/kuberoot-dev/physis/pkg/kube"
	"github.com/kuberoot-dev/physis/pkg/kube/kubefake"
	"github.com/kuberoot-dev/physis/pkg/mandate"
	"github.com/kuberoot-dev/physis/pkg/reason"
	"github.com/kuberoot-dev/physis/pkg/submit"
)

// TestSchedulerChecksSubmissions: with -require-signed the scheduler
// refuses unsigned problems, problems changed after signing and problems
// signed by a key the mandate does not delegate to, each with its code,
// and records the workload identity of one that verifies.
func TestSchedulerChecksSubmissions(t *testing.T) {
	_, person, _ := ed25519.GenerateKey(rand.Reader)
	_, bot, _ := ed25519.GenerateKey(rand.Reader)
	_, stranger, _ := ed25519.GenerateKey(rand.Reader)
	m := mandate.Mandate{Principal: "anna", Namespace: "agents", NotBefore: t0.Add(-time.Hour), NotAfter: t0.Add(time.Hour),
		Autonomy: mandate.Directed, Delegates: []mandate.Delegate{{Identity: identity.Of(bot).String()}}}
	m.Sign(person)
	mo := &kube.Object[mandate.Mandate, struct{}]{Spec: m}
	mo.Meta.Name, mo.Meta.Namespace = "anna", "agents"
	mu, err := kube.Encode("Mandate", mo)
	if err != nil {
		t.Fatal(err)
	}
	cm := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": "ConfigMap",
		"metadata": map[string]any{"name": "principals", "namespace": "physis-system"}, "data": map[string]any{"anna": m.Key}}}

	mk := func(name string, signer ed25519.PrivateKey, tamper bool) *kube.Problem {
		p := problem("agents", name, "req-"+name, t0)
		p.Spec.Mandate = "anna"
		if signer != nil {
			if err := submit.Sign(signer, "agents", &p.Spec, &m); err != nil {
				t.Fatal(err)
			}
		}
		if tamper {
			p.Spec.Quality = 0.1
		}
		return p
	}
	probs := []*kube.Problem{mk("signed", bot, false), mk("unsigned", nil, false), mk("tampered", bot, true), mk("stranger", stranger, false)}
	objs := []runtime.Object{mu, cm}
	for _, p := range probs {
		u, _ := kube.Encode("Problem", p)
		objs = append(objs, u)
	}
	c, _ := kubefake.New(objs...)
	s := &scheduler{c: c, seen: map[string]bool{}, limit: newRateLimiter(0, time.Minute)}
	*requireSigned = true
	defer func() { *requireSigned = false }()
	ctx := context.Background()
	want := map[string]string{"signed": "", "unsigned": reason.SignatureMissing, "tampered": reason.SignatureInvalid, "stranger": reason.SignerNotDelegated}
	for _, p := range probs {
		got, err := c.GetProblem(ctx, "agents", p.Meta.Name)
		if err != nil {
			t.Fatal(err)
		}
		md, err := s.mandateFor(ctx, got)
		if err != nil {
			t.Fatal(err)
		}
		ok := s.checkSubmission(ctx, got, md, t0)
		back, _ := c.GetProblem(ctx, "agents", p.Meta.Name)
		if code := want[p.Meta.Name]; code == "" {
			if !ok || got.Status.Workload == nil || got.Status.Workload.Signer != identity.Of(bot).String() || got.Status.Workload.Mandate != m.ID() {
				t.Errorf("%s: refused or no workload identity: %+v", p.Meta.Name, got.Status)
			}
		} else if ok || back.Status.Phase != v1.PhaseRejected || !slices.Equal(back.Status.ReasonCodes, []string{code}) {
			t.Errorf("%s: phase %s codes %v, want rejected with %s", p.Meta.Name, back.Status.Phase, back.Status.ReasonCodes, code)
		}
	}
}
