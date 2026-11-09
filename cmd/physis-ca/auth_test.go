package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"testing"
	"time"

	"github.com/spiffe/go-spiffe/v2/bundle/spiffebundle"
	"github.com/spiffe/go-spiffe/v2/spiffeid"
	"github.com/spiffe/go-spiffe/v2/svid/x509svid"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"

	v1 "github.com/kuberoot-dev/physis/api/v1alpha1"
	"github.com/kuberoot-dev/physis/pkg/identity"
	"github.com/kuberoot-dev/physis/pkg/kube"
	"github.com/kuberoot-dev/physis/pkg/kube/kubefake"
	"github.com/kuberoot-dev/physis/pkg/mandate"
	"github.com/kuberoot-dev/physis/pkg/svid"
)

func key(t *testing.T) ed25519.PrivateKey {
	_, k, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func encode(t *testing.T, kind string, o any) runtime.Object {
	t.Helper()
	var u *unstructured.Unstructured
	var err error
	switch x := o.(type) {
	case *kube.Substrate:
		u, err = kube.Encode(kind, x)
	case *kube.Problem:
		u, err = kube.Encode(kind, x)
	case *kube.Object[mandate.Mandate, struct{}]:
		u, err = kube.Encode(kind, x)
	}
	if err != nil {
		t.Fatal(err)
	}
	return u
}

// TestIssuerDecidesFromTheAPI: the CA runs over the identity channel with
// the authorizer that reads the API; agents get the SVIDs their identity
// is entitled to and nothing else, and go-spiffe verifies what they get.
func TestIssuerDecidesFromTheAPI(t *testing.T) {
	now := time.Now().UTC()
	live, stale, bot, person := key(t), key(t), key(t), key(t)
	sub := func(name string, k ed25519.PrivateKey, hb time.Time) *kube.Substrate {
		s := &kube.Substrate{Spec: v1.SubstrateSpec{Physics: "cpu", Zone: "DE", Jurisdiction: "EU"},
			Status: v1.SubstrateStatus{PublicKey: hex.EncodeToString(k.Public().(ed25519.PublicKey)), Heartbeat: hb}}
		s.Meta.Name = name
		return s
	}
	p := &kube.Problem{Meta: metav1.ObjectMeta{Namespace: "team", Name: "job"}, Status: v1.ProblemStatus{Phase: v1.PhaseRunning, ClaimedBy: "live"}}
	m := mandate.Mandate{Principal: "anna", Namespace: "team", NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour),
		Autonomy: mandate.Directed, Delegates: []mandate.Delegate{{Identity: identity.Of(bot).String()}}}
	m.Sign(person)
	mo := &kube.Object[mandate.Mandate, struct{}]{Spec: m}
	mo.Meta.Name, mo.Meta.Namespace = "anna", "team"
	cm := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": "ConfigMap",
		"metadata": map[string]any{"name": "principals", "namespace": "physis-system"}, "data": map[string]any{"anna": m.Key}}}
	c, _ := kubefake.New(encode(t, "Substrate", sub("live", live, now)), encode(t, "Substrate", sub("stale", stale, now.Add(-time.Hour))),
		encode(t, "Problem", p), encode(t, "Mandate", mo), cm)

	td := spiffeid.RequireTrustDomainFromString("physis.test")
	ca, err := svid.NewCA(td, time.Hour, now)
	if err != nil {
		t.Fatal(err)
	}
	caKey := key(t)
	is := &svid.Issuer{CA: ca, Key: caKey, Logf: t.Logf, Auth: &authorizer{c: c, ns: "physis-system", staleAfter: time.Minute}}
	ln, err := is.Start("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	ctx := context.Background()
	fetch := func(k ed25519.PrivateKey, kind, ns, name string) error {
		v, b, err := svid.Fetch(ctx, k, ln.Addr(), identity.Of(caKey), td, kind, ns, name)
		if err != nil {
			return err
		}
		_, _, err = x509svid.Verify(v.Certificates, b)
		return err
	}
	for _, c := range []struct {
		what     string
		k        ed25519.PrivateKey
		kind     string
		ns, name string
		ok       bool
	}{
		{"live substrate", live, svid.KindSubstrate, "", "", true},
		{"silent substrate", stale, svid.KindSubstrate, "", "", false},
		{"unregistered key", key(t), svid.KindSubstrate, "", "", false},
		{"workload on its claimant", live, svid.KindWorkload, "team", "job", true},
		{"workload elsewhere", stale, svid.KindWorkload, "team", "job", false},
		{"delegate's agent SVID", bot, svid.KindAgent, "", "", true},
		{"stranger's agent SVID", key(t), svid.KindAgent, "", "", false},
		{"mandate to its delegate", bot, svid.KindMandate, "team", "anna", true},
		{"mandate to its principal", person, svid.KindMandate, "team", "anna", true},
		{"mandate to a substrate", live, svid.KindMandate, "team", "anna", false},
	} {
		err := fetch(c.k, c.kind, c.ns, c.name)
		if c.ok && err != nil {
			t.Errorf("%s: %v", c.what, err)
		}
		if !c.ok && !errors.Is(err, svid.ErrNotEntitled) {
			t.Errorf("%s: got %v, want a refusal", c.what, err)
		}
	}

	if err := publish(ctx, c, "physis-system", "physis-trust-bundle", ca, identity.Of(caKey), ln.Addr()); err != nil {
		t.Fatal(err)
	}
	if err := publish(ctx, c, "physis-system", "physis-trust-bundle", ca, identity.Of(caKey), ln.Addr()); err != nil {
		t.Fatalf("second publish: %v", err)
	}
	u, err := c.D.Resource(configMaps).Namespace("physis-system").Get(ctx, "physis-trust-bundle", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	data := u.Object["data"].(map[string]any)
	b, err := spiffebundle.Parse(td, []byte(data["bundle.spiffe"].(string)))
	if err != nil || !b.HasX509Authority(ca.Cert) || data["issuer-identity"] != identity.Of(caKey).String() {
		t.Fatalf("published bundle: %v %v", err, data["issuer-identity"])
	}
}
