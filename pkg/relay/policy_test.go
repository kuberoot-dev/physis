package relay

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"os"
	"strings"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	"sigs.k8s.io/yaml"

	v1 "github.com/kuberoot-dev/physis/api/v1alpha1"
	"github.com/kuberoot-dev/physis/pkg/identity"
	"github.com/kuberoot-dev/physis/pkg/kube"
	"github.com/kuberoot-dev/physis/pkg/kube/kubefake"
)

// TestIdentityMap: identities map to their agents' ServiceAccount users;
// a key two substrates claim maps to nobody, a substrate without a key is
// left out.
func TestIdentityMap(t *testing.T) {
	sub := func(name string, pub ed25519.PublicKey) *kube.Substrate {
		s := &kube.Substrate{}
		s.Meta.Name = name
		if pub != nil {
			s.Status.PublicKey = identity.ID(pub).Hex()
		}
		return s
	}
	a, _, _ := ed25519.GenerateKey(rand.Reader)
	b, _, _ := ed25519.GenerateKey(rand.Reader)
	m := IdentityMap([]*kube.Substrate{sub("a", a), sub("b", b), sub("copy", b), sub("none", nil)}, ns, DefaultAgentPrefix)
	ida, _ := identity.FromPublicKey(a)
	if len(m) != 1 || m[toLabel(ida)] != "system:serviceaccount:physis-system:physis-agent-a" {
		t.Fatalf("map %v", m)
	}
	c, _ := kubefake.New()
	k := sub("a", a)
	k.Spec.Physics, k.Spec.Zone = "cpu", "DE"
	if _, err := c.ApplySubstrate(context.Background(), k); err != nil {
		t.Fatal(err)
	}
	if changed, err := SyncIdentityMap(context.Background(), c, ns, IdentityMapName, DefaultAgentPrefix); !changed || err != nil {
		t.Fatalf("first sync: %v %v", changed, err)
	}
	if changed, err := SyncIdentityMap(context.Background(), c, ns, IdentityMapName, DefaultAgentPrefix); changed || err != nil {
		t.Fatalf("second sync changed: %v %v", changed, err)
	}
}

var gvrs = map[string]schema.GroupVersionResource{
	"ValidatingAdmissionPolicy":        {Group: "admissionregistration.k8s.io", Version: "v1", Resource: "validatingadmissionpolicies"},
	"ValidatingAdmissionPolicyBinding": {Group: "admissionregistration.k8s.io", Version: "v1", Resource: "validatingadmissionpolicybindings"},
	"Role":                             {Group: "rbac.authorization.k8s.io", Version: "v1", Resource: "roles"},
	"RoleBinding":                      {Group: "rbac.authorization.k8s.io", Version: "v1", Resource: "rolebindings"},
}

// apply creates every object of a manifest file.
func apply(t *testing.T, d dynamic.Interface, path string) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, doc := range bytes.Split(b, []byte("\n---\n")) {
		u := &unstructured.Unstructured{}
		if err := yaml.Unmarshal(doc, &u.Object); err != nil || len(u.Object) == 0 {
			continue
		}
		r, ok := gvrs[u.GetKind()]
		if !ok {
			t.Fatalf("%s: unexpected kind %s", path, u.GetKind())
		}
		var ri dynamic.ResourceInterface = d.Resource(r)
		if u.GetNamespace() != "" {
			ri = d.Resource(r).Namespace(u.GetNamespace())
		}
		if _, err := ri.Create(context.Background(), u, metav1.CreateOptions{}); err != nil {
			t.Fatalf("%s %s: %v", u.GetKind(), u.GetName(), err)
		}
	}
}

// as is a client acting as the ServiceAccount sa of the namespace. It is
// also in system:masters, so RBAC lets it do anything: what it is refused
// is refused by the admission policies alone.
func as(t *testing.T, cfg *rest.Config, sa string) *kube.Client {
	t.Helper()
	c := rest.CopyConfig(cfg)
	c.Impersonate = rest.ImpersonationConfig{UserName: ServiceAccountUser(ns, sa), Groups: []string{"system:masters", "system:authenticated"}}
	d, err := dynamic.NewForConfig(c)
	if err != nil {
		t.Fatal(err)
	}
	return &kube.Client{D: d}
}

func forbidden(err error) bool { return apierrors.IsForbidden(err) || apierrors.IsInvalid(err) }

// TestMailboxPolicyInTheAPIServer runs deploy/mailbox-policy.yaml in a
// real kube-apiserver (envtest): agents under ServiceAccounts of their own
// may send only as themselves, delete only messages to them, change no
// message, and write only their own Substrate; the sweeper deletes the
// rest. It needs the envtest binaries in KUBEBUILDER_ASSETS.
func TestMailboxPolicyInTheAPIServer(t *testing.T) {
	if os.Getenv("KUBEBUILDER_ASSETS") == "" {
		t.Skip("KUBEBUILDER_ASSETS is not set: no kube-apiserver to run the policy in")
	}
	env := &envtest.Environment{CRDDirectoryPaths: []string{"../../deploy/crds.yaml"}, ErrorIfCRDPathMissing: true}
	cfg, err := env.Start()
	if err != nil {
		t.Fatal(err)
	}
	defer env.Stop()
	ctx := context.Background()
	admin, err := dynamic.NewForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	nsObj := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": "Namespace", "metadata": map[string]any{"name": ns}}}
	if _, err := admin.Resource(schema.GroupVersionResource{Version: "v1", Resource: "namespaces"}).Create(ctx, nsObj, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	apply(t, admin, "../../deploy/mailbox-policy.yaml")
	adminC := &kube.Client{D: admin}

	// Agents a and b, each under its own ServiceAccount, register their
	// substrates the way the heartbeat does.
	type ag struct {
		key ed25519.PrivateKey
		c   *kube.Client
		srv *identity.Server
		st  *identity.MemStore
	}
	dir := identity.DirectoryFunc(func(ctx context.Context) ([]identity.Record, error) {
		subs, err := adminC.ListSubstrates(ctx)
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
	agents := map[string]*ag{}
	for _, n := range []string{"a", "b"} {
		_, k, _ := ed25519.GenerateKey(rand.Reader)
		x := &ag{key: k, c: as(t, cfg, DefaultAgentPrefix+n), st: &identity.MemStore{}}
		x.srv = &identity.Server{Key: k, Zone: "DE", Store: x.st, Resolver: &identity.Resolver{Dir: dir}, Logf: t.Logf}
		agents[n] = x
	}
	sub := func(name string, k ed25519.PrivateKey) *kube.Substrate {
		bk, bs := identity.PublishBoxKey(k)
		s := &kube.Substrate{Spec: v1.SubstrateSpec{Physics: "cpu", Zone: "DE", Jurisdiction: "EU", Slots: 1},
			Status: v1.SubstrateStatus{PublicKey: identity.Of(k).Hex(), BoxKey: bk, BoxKeySignature: bs, Heartbeat: time.Now().UTC()}}
		s.Meta.Name = name
		return s
	}
	a, b := agents["a"], agents["b"]
	// The substrate policy may take a moment to be enforced; until then
	// this write may pass, so wait for a refusal before relying on it.
	deadline := time.Now().Add(60 * time.Second)
	for {
		_, err := a.c.ApplySubstrate(ctx, sub("b", a.key))
		if forbidden(err) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("agent a may still write substrate b: %v", err)
		}
		adminC.D.Resource(kube.Substrates).Delete(ctx, "b", metav1.DeleteOptions{})
		time.Sleep(200 * time.Millisecond)
	}
	for n, x := range agents {
		if _, err := x.c.ApplySubstrate(ctx, sub(n, x.key)); err != nil {
			t.Fatalf("agent %s cannot register its own substrate: %v", n, err)
		}
	}
	if _, err := a.c.ApplySubstrate(ctx, sub("c", a.key)); !forbidden(err) {
		t.Fatalf("agent a created a substrate of another name: %v", err)
	}
	if cur, err := b.c.GetSubstrate(ctx, "b"); err == nil {
		cur.Status.PublicKey = identity.Of(a.key).Hex()
		if _, err := a.c.UpdateSubstrateStatus(ctx, cur); !forbidden(err) {
			t.Fatalf("agent a rewrote substrate b's key: %v", err)
		}
	}
	// The scheduler writes the identity map from the substrates.
	if _, err := SyncIdentityMap(ctx, adminC, ns, IdentityMapName, DefaultAgentPrefix); err != nil {
		t.Fatal(err)
	}

	mbA := &Mailbox{C: a.c, Namespace: ns}
	mbB := &Mailbox{C: b.c, Namespace: ns}
	data := bytes.Repeat([]byte("x"), identity.MaxRelayBytes+10)
	a.st.Put("ds", &identity.Object{Data: data})
	// A sends B a two-part bundle as itself: allowed, once the mailbox
	// policy has its parameter.
	var bundle *identity.Bundle
	for deadline = time.Now().Add(60 * time.Second); ; time.Sleep(200 * time.Millisecond) {
		if bundle, err = a.srv.SendBundle(ctx, mbA, identity.Of(b.key), "ds", time.Hour); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("agent a cannot send as itself: %v", err)
		}
	}
	msgs, err := mbB.List(ctx, identity.Of(b.key), identity.KindBundle, nil)
	if err != nil || len(msgs) != 2 {
		t.Fatalf("%d parts for b: %v", len(msgs), err)
	}
	// A message forged in b's name, by a: refused by the API server, before
	// any signature is looked at. Wait for the policy to be enforced.
	forged := Encode(ns, msgs[0])
	forged.Meta.Name = "forged"
	forged.Spec.From, forged.Spec.To = identity.Of(b.key).String(), identity.Of(a.key).String()
	forged.Meta.Labels[LabelTo] = toLabel(identity.Of(a.key))
	fu, _ := kube.Encode("Message", forged)
	delete(fu.Object, "status")
	for deadline = time.Now().Add(60 * time.Second); ; time.Sleep(200 * time.Millisecond) {
		_, err := a.c.D.Resource(kube.Messages).Namespace(ns).Create(ctx, fu, metav1.CreateOptions{})
		if forbidden(err) {
			if !strings.Contains(err.Error(), "own identity") {
				t.Fatalf("refused for another reason: %v", err)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("a message in b's name was accepted from a: %v", err)
		}
		a.c.D.Resource(kube.Messages).Namespace(ns).Delete(ctx, "forged", metav1.DeleteOptions{})
	}
	// A recipient label that is not spec.to.
	mislabelled := Encode(ns, msgs[0])
	mislabelled.Meta.Name = "mislabelled"
	mislabelled.Meta.Labels[LabelTo] = toLabel(identity.Of(a.key))
	mu, _ := kube.Encode("Message", mislabelled)
	delete(mu.Object, "status")
	if _, err := a.c.D.Resource(kube.Messages).Namespace(ns).Create(ctx, mu, metav1.CreateOptions{}); !forbidden(err) {
		t.Fatalf("a mislabelled message was accepted: %v", err)
	}
	// A deletes b's message, or relabels it to take it: refused.
	if err := mbA.Delete(ctx, msgs[0]); !forbidden(err) {
		t.Fatalf("a deleted b's message: %v", err)
	}
	u, err := a.c.D.Resource(kube.Messages).Namespace(ns).Get(ctx, msgs[0].Name(), metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	u.SetLabels(map[string]string{LabelTo: toLabel(identity.Of(a.key)), LabelKind: identity.KindBundle})
	if _, err := a.c.D.Resource(kube.Messages).Namespace(ns).Update(ctx, u, metav1.UpdateOptions{}); !forbidden(err) {
		t.Fatalf("a relabelled b's message: %v", err)
	}
	// B takes the bundle, deleting its parts and acknowledging; A reads
	// and deletes the acknowledgement, which is A's.
	got := map[string][]byte{}
	if n, err := b.srv.ReceiveBundles(ctx, mbB, func(d identity.Delivery) error { got[d.Name] = d.Data; return nil }); n != 1 || err != nil || !bytes.Equal(got["ds"], data) {
		t.Fatalf("b did not take the bundle: %d %v", n, err)
	}
	if ok, err := a.srv.Delivered(ctx, mbA, bundle); !ok || err != nil {
		t.Fatalf("a did not take its acknowledgement: %v", err)
	}
	if l, _ := admin.Resource(kube.Messages).Namespace(ns).List(ctx, metav1.ListOptions{}); len(l.Items) != 0 {
		t.Fatalf("%d messages left", len(l.Items))
	}
	// Two more bundles expire unread. An agent's sweep deletes only its
	// own; the sweeper deletes the rest.
	b.st.Put("back", &identity.Object{Data: []byte("to a")})
	if _, err := a.srv.SendBundle(ctx, mbA, identity.Of(b.key), "ds", time.Hour); err != nil {
		t.Fatal(err)
	}
	if _, err := b.srv.SendBundle(ctx, mbB, identity.Of(a.key), "back", time.Hour); err != nil {
		t.Fatal(err)
	}
	later := func() time.Time { return time.Now().Add(2 * time.Hour) }
	if n, err := (&Mailbox{C: a.c, Namespace: ns, Now: later}).Sweep(ctx); n != 1 || err != nil {
		t.Fatalf("a's sweep deleted %d (want its own 1): %v", n, err)
	}
	sweeper := as(t, cfg, "physis-scheduler")
	if n, err := (&Mailbox{C: sweeper, Namespace: ns, Now: later}).Sweep(ctx); n != 2 || err != nil {
		t.Fatalf("the sweeper deleted %d (want b's 2 parts): %v", n, err)
	}
}
