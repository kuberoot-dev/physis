package relay

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"sync"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	v1 "github.com/kuberoot-dev/physis/api/v1alpha1"
	"github.com/kuberoot-dev/physis/pkg/identity"
	"github.com/kuberoot-dev/physis/pkg/kube"
	"github.com/kuberoot-dev/physis/pkg/kube/kubefake"
)

const ns = "physis-system"

// node is one substrate: its key, its record as the Substrate status
// publishes it, and its server.
type node struct {
	key ed25519.PrivateKey
	rec identity.Record
	srv *identity.Server
	st  *identity.MemStore
}

type world struct {
	mu   sync.Mutex
	recs []identity.Record
}

func (w *world) dir() identity.Directory {
	return identity.DirectoryFunc(func(context.Context) ([]identity.Record, error) {
		w.mu.Lock()
		defer w.mu.Unlock()
		return append([]identity.Record(nil), w.recs...), nil
	})
}

func (w *world) add(t *testing.T, name string, endpoints ...v1.Endpoint) *node {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	k, s := identity.PublishBoxKey(priv)
	rec, ok := identity.RecordOf(name, v1.SubstrateSpec{Zone: "DE", Jurisdiction: "EU"},
		v1.SubstrateStatus{PublicKey: identity.Of(priv).Hex(), BoxKey: k, BoxKeySignature: s, Endpoints: endpoints})
	if !ok || rec.BoxKey == nil {
		t.Fatal("record")
	}
	w.mu.Lock()
	w.recs = append(w.recs, rec)
	w.mu.Unlock()
	st := &identity.MemStore{}
	return &node{key: priv, rec: rec, st: st, srv: &identity.Server{Key: priv, Zone: "DE", Store: st,
		Resolver: &identity.Resolver{Dir: w.dir()}, Logf: t.Logf}}
}

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) Now() time.Time      { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) Add(d time.Duration) { c.mu.Lock(); c.t = c.t.Add(d); c.mu.Unlock() }

func count(t *testing.T, c *kube.Client) int {
	t.Helper()
	l, err := c.D.Resource(kube.Messages).Namespace(ns).List(context.Background(), metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return len(l.Items)
}

// TestMailboxOnObjects: messages survive the trip through Message objects
// with their signatures intact, are listed only for their recipient and
// kind, are posted idempotently, and the size limit holds.
func TestMailboxOnObjects(t *testing.T) {
	c, _ := kubefake.New()
	clk := &clock{t: time.Now()}
	mb := &Mailbox{C: c, Namespace: ns, Now: clk.Now}
	w := &world{}
	a, b := w.add(t, "a", v1.Endpoint{Transport: v1.TransportRelay}), w.add(t, "b", v1.Endpoint{Transport: v1.TransportRelay})
	ctx := context.Background()
	b.st.Put("x", &identity.Object{Data: []byte("hello")})

	bundle, err := b.srv.SendBundle(ctx, mb, a.rec.ID, "x", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	// Posting the same message again is not an error and adds nothing.
	got, err := mb.List(ctx, a.rec.ID, identity.KindBundle, &bundle.Nonce)
	if err != nil || len(got) != 1 {
		t.Fatalf("list: %d, %v", len(got), err)
	}
	if err := got[0].Verify(); err != nil {
		t.Fatalf("signature did not survive the object: %v", err)
	}
	if err := mb.Post(ctx, got[0]); err != nil || count(t, c) != 1 {
		t.Fatalf("second post: %v, %d objects", err, count(t, c))
	}
	// Not for b, not of another kind, not with another nonce.
	other, _ := identity.NewNonce()
	for _, l := range []struct {
		to    identity.ID
		kind  string
		nonce *identity.Nonce
	}{{b.rec.ID, identity.KindBundle, nil}, {a.rec.ID, identity.KindRequest, nil}, {a.rec.ID, identity.KindBundle, &other}} {
		if m, _ := mb.List(ctx, l.to, l.kind, l.nonce); len(m) != 0 {
			t.Errorf("listed %d messages for %s/%s", len(m), l.to.Short(), l.kind)
		}
	}
	// The object as stored: labelled for its recipient, readable by no one
	// but a.
	u, err := c.D.Resource(kube.Messages).Namespace(ns).Get(ctx, got[0].Name(), metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if u.GetLabels()[LabelTo] != toLabel(a.rec.ID) || u.GetLabels()[LabelKind] != identity.KindBundle {
		t.Fatalf("labels %v", u.GetLabels())
	}
	if bytes.Contains(got[0].Sealed, []byte("hello")) {
		t.Fatal("the object carries the plaintext")
	}
	// A message relabelled for b by whoever can write objects is not
	// listed for b: the spec, which is signed, says a.
	u.SetLabels(map[string]string{LabelTo: toLabel(b.rec.ID), LabelKind: identity.KindBundle})
	if _, err := c.D.Resource(kube.Messages).Namespace(ns).Update(ctx, u, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	if m, _ := mb.List(ctx, b.rec.ID, identity.KindBundle, nil); len(m) != 0 {
		t.Fatal("a relabelled message was listed")
	}
	if err := mb.Delete(ctx, got[0]); err != nil || count(t, c) != 0 {
		t.Fatalf("delete: %v", err)
	}
	if err := mb.Delete(ctx, got[0]); err != nil {
		t.Fatalf("deleting a deleted message: %v", err)
	}
	big := *got[0]
	big.Sealed = make([]byte, identity.MaxSealedBytes+1)
	if err := mb.Post(ctx, &big); !errors.Is(err, identity.ErrTooLarge) {
		t.Fatalf("over the limit: %v", err)
	}
}

// TestStoreAndForwardThroughAPI: A sends B a dataset of several parts as
// a bundle; B is offline for two hours, then comes back, takes it, and A
// learns of the delivery. A second bundle B never collects expires and is
// swept.
func TestStoreAndForwardThroughAPI(t *testing.T) {
	c, _ := kubefake.New()
	clk := &clock{t: time.Now()}
	mb := &Mailbox{C: c, Namespace: ns, Now: clk.Now}
	w := &world{}
	a, b := w.add(t, "a", v1.Endpoint{Transport: v1.TransportRelay}), w.add(t, "b", v1.Endpoint{Transport: v1.TransportRelay})
	ctx := context.Background()
	data := make([]byte, 3*identity.MaxRelayBytes+17)
	rand.Read(data)
	a.st.Put("dataset", &identity.Object{Data: data})
	a.st.Put("late", &identity.Object{Data: []byte("too late")})

	bundle, err := a.srv.SendBundle(ctx, mb, b.rec.ID, "dataset", 6*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if count(t, c) != 4 {
		t.Fatalf("%d objects for 4 parts", count(t, c))
	}
	clk.Add(2 * time.Hour)
	if ok, _ := a.srv.Delivered(ctx, mb, bundle); ok {
		t.Fatal("delivered while B was offline")
	}
	var got []byte
	n, err := b.srv.ReceiveBundles(ctx, mb, func(d identity.Delivery) error {
		if d.From.ID != a.rec.ID || d.Name != "dataset" {
			t.Errorf("delivery from %s named %s", d.From.ID.Short(), d.Name)
		}
		got = d.Data
		return nil
	})
	if err != nil || n != 1 || !bytes.Equal(got, data) {
		t.Fatalf("B took %d bundles: %v", n, err)
	}
	if ok, err := a.srv.Delivered(ctx, mb, bundle); !ok || err != nil {
		t.Fatalf("no acknowledgement: %v", err)
	}
	if count(t, c) != 0 {
		t.Fatalf("%d objects left after delivery", count(t, c))
	}

	late, err := a.srv.SendBundle(ctx, mb, b.rec.ID, "late", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	clk.Add(90 * time.Minute)
	if n, _ := b.srv.ReceiveBundles(ctx, mb, func(identity.Delivery) error { t.Error("expired bundle kept"); return nil }); n != 0 {
		t.Fatal("expired bundle taken")
	}
	if ok, _ := a.srv.Delivered(ctx, mb, late); ok {
		t.Fatal("expired bundle delivered")
	}
	// B's listing already deleted the expired part it saw; Sweep gets the
	// rest, whoever they are for.
	mb2 := &Mailbox{C: c, Namespace: ns}
	if _, err := mb2.Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	if count(t, c) != 0 {
		t.Fatalf("%d objects left after the sweep", count(t, c))
	}
}

// TestFetchThroughAPIRelay: B has only api-relay; A's fetch goes through
// Message objects, and B answers by policy.
func TestFetchThroughAPIRelay(t *testing.T) {
	c, _ := kubefake.New()
	mb := &Mailbox{C: c, Namespace: ns}
	w := &world{}
	a, b := w.add(t, "a"), w.add(t, "b", v1.Endpoint{Transport: v1.TransportRelay})
	data := make([]byte, 100<<10)
	rand.Read(data)
	b.st.Put("x", &identity.Object{Data: data})
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for ctx.Err() == nil {
			if _, err := b.srv.ServeRelay(ctx, mb); err != nil && ctx.Err() == nil {
				t.Error(err)
			}
			time.Sleep(5 * time.Millisecond)
		}
	}()
	defer func() { cancel(); wg.Wait() }()
	cl := &identity.Client{Key: a.key, Resolver: &identity.Resolver{Dir: w.dir()}, Relay: mb, RelayPoll: 5 * time.Millisecond, RelayWait: 5 * time.Second}
	f, err := cl.Fetch(context.Background(), b.rec.ID, "x")
	if err != nil || !bytes.Equal(f.Data, data) || f.Via != v1.TransportRelay {
		t.Fatalf("fetch via API relay: %v", err)
	}
	if _, err := cl.Fetch(context.Background(), b.rec.ID, "missing"); !errors.Is(err, identity.ErrNoObject) {
		t.Fatalf("missing object: %v", err)
	}
}
