package relay

import (
	"bytes"
	"context"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	v1 "github.com/kuberoot-dev/physis/api/v1alpha1"
	"github.com/kuberoot-dev/physis/pkg/identity"
	"github.com/kuberoot-dev/physis/pkg/kube"
	"github.com/kuberoot-dev/physis/pkg/kube/kubefake"
)

// TestPrekeyThroughObjects: the prekey a message is sealed to survives the
// Message object, is signed with it, and the recipient opens the bundle
// with its prekey store and not without it.
func TestPrekeyThroughObjects(t *testing.T) {
	c, _ := kubefake.New()
	mb := &Mailbox{C: c, Namespace: ns}
	w := &world{}
	a, b := w.add(t, "a"), w.add(t, "b")
	b.srv.Prekeys = &identity.PrekeyStore{Lifetime: 2 * time.Hour}
	ps, err := b.srv.Prekeys.Rotate(b.key)
	if err != nil {
		t.Fatal(err)
	}
	w.mu.Lock()
	for i := range w.recs {
		if w.recs[i].ID == b.rec.ID {
			w.recs[i].Prekeys = identity.VerifyPrekeys(b.rec.ID, ps, time.Now())
		}
	}
	w.mu.Unlock()
	data := []byte("a dataset sealed to a prekey")
	a.st.Put("ds", &identity.Object{Data: data})
	if _, err := a.srv.SendBundle(context.Background(), mb, b.rec.ID, "ds", time.Hour); err != nil {
		t.Fatal(err)
	}
	l, err := c.D.Resource(kube.Messages).Namespace(ns).List(context.Background(), metav1.ListOptions{})
	if err != nil || len(l.Items) != 1 {
		t.Fatalf("%d objects: %v", len(l.Items), err)
	}
	o, err := kube.Decode[v1.MessageSpec, struct{}](&l.Items[0])
	if err != nil || o.Spec.Prekey != ps[0].ID {
		t.Fatalf("spec.prekey %q, want %q (%v)", o.Spec.Prekey, ps[0].ID, err)
	}
	// With its prekey store B takes it; a second bundle, after the store
	// is gone, does not open.
	got := map[string][]byte{}
	keep := func(d identity.Delivery) error { got[d.Name] = d.Data; return nil }
	if n, err := b.srv.ReceiveBundles(context.Background(), mb, keep); n != 1 || err != nil || !bytes.Equal(got["ds"], data) {
		t.Fatalf("B did not take the bundle: %d %v", n, err)
	}
	if _, err := a.srv.SendBundle(context.Background(), mb, b.rec.ID, "ds", time.Hour); err != nil {
		t.Fatal(err)
	}
	b.srv.Prekeys = nil
	got = map[string][]byte{}
	if n, _ := b.srv.ReceiveBundles(context.Background(), mb, keep); n != 0 || len(got) != 0 {
		t.Fatalf("opened without the prekey: %d", n)
	}
}
