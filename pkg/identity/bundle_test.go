package identity

import (
	"bytes"
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

// clock is a settable time for the mailbox's expiry.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) Now() time.Time      { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) Add(d time.Duration) { c.mu.Lock(); c.t = c.t.Add(d); c.mu.Unlock() }
func newClock() *clock               { return &clock{t: time.Now()} }
func keepInto(m map[string][]byte) func(Delivery) error {
	return func(d Delivery) error { m[d.Name] = d.Data; return nil }
}

// TestBundleStoreAndForward: A sends B an object of three parts while B is
// away. Nothing is delivered until B comes back; then B takes the bundle,
// A learns of the delivery, and the mailbox is empty.
func TestBundleStoreAndForward(t *testing.T) {
	d := newDir()
	clk := newClock()
	mb := &MemMailbox{Now: clk.Now}
	a := startAgent(t, d, newKey(t), "a", "DE", "EU", "")
	b := startAgent(t, d, newKey(t), "b", "DE", "EU", "")
	data := randomBytes(t, 2*MaxRelayBytes+1000)
	a.store.Put("dataset", &Object{Data: data, Jurisdictions: []string{"EU"}})

	bundle, err := a.srv.SendBundle(context.Background(), mb, b.rec.ID, "dataset", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if bundle.Parts != 3 || mb.Len() != 3 {
		t.Fatalf("%d parts, %d messages", bundle.Parts, mb.Len())
	}
	// B is away for half an hour; A keeps asking.
	for range 3 {
		clk.Add(10 * time.Minute)
		if ok, err := a.srv.Delivered(context.Background(), mb, bundle); ok || err != nil {
			t.Fatalf("delivered while B was away: %v", err)
		}
	}
	got := map[string][]byte{}
	n, err := b.srv.ReceiveBundles(context.Background(), mb, keepInto(got))
	if err != nil || n != 1 || !bytes.Equal(got["dataset"], data) {
		t.Fatalf("B took %d bundles: %v", n, err)
	}
	if ok, err := a.srv.Delivered(context.Background(), mb, bundle); !ok || err != nil {
		t.Fatalf("A did not learn of the delivery: %v", err)
	}
	if mb.Len() != 0 {
		t.Fatalf("%d messages left after custody passed", mb.Len())
	}
}

// TestBundleExpires: a bundle B does not take before its expiry is never
// delivered, and is swept.
func TestBundleExpires(t *testing.T) {
	d := newDir()
	clk := newClock()
	mb := &MemMailbox{Now: clk.Now}
	a := startAgent(t, d, newKey(t), "a", "DE", "EU", "")
	b := startAgent(t, d, newKey(t), "b", "DE", "EU", "")
	a.store.Put("x", &Object{Data: []byte("short-lived")})
	bundle, err := a.srv.SendBundle(context.Background(), mb, b.rec.ID, "x", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	clk.Add(2 * time.Minute)
	got := map[string][]byte{}
	if n, err := b.srv.ReceiveBundles(context.Background(), mb, keepInto(got)); n != 0 || err != nil || len(got) != 0 {
		t.Fatalf("an expired bundle was taken: %d, %v", n, err)
	}
	if ok, _ := a.srv.Delivered(context.Background(), mb, bundle); ok {
		t.Fatal("an expired bundle counts as delivered")
	}
	if n := mb.Sweep(); n != 1 || mb.Len() != 0 {
		t.Fatalf("swept %d, %d left", n, mb.Len())
	}
	if _, err := a.srv.SendBundle(context.Background(), mb, b.rec.ID, "x", 0); err == nil {
		t.Fatal("a bundle with no time to live was sent")
	}
}

// TestBundleWaitsForAllParts: a bundle whose last part is not there yet is
// left alone; keep failing leaves it unacknowledged for the next call.
func TestBundleWaitsForAllParts(t *testing.T) {
	d := newDir()
	full := &MemMailbox{}
	a := startAgent(t, d, newKey(t), "a", "DE", "EU", "")
	b := startAgent(t, d, newKey(t), "b", "DE", "EU", "")
	a.store.Put("x", &Object{Data: randomBytes(t, MaxRelayBytes+1)})
	bundle, err := a.srv.SendBundle(context.Background(), full, b.rec.ID, "x", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	parts, _ := full.List(context.Background(), b.rec.ID, KindBundle, nil)
	partial := &MemMailbox{}
	partial.Post(context.Background(), parts[0])
	got := map[string][]byte{}
	if n, _ := b.srv.ReceiveBundles(context.Background(), partial, keepInto(got)); n != 0 || partial.Len() != 1 {
		t.Fatalf("an incomplete bundle was taken or dropped: %d, %d left", n, partial.Len())
	}
	partial.Post(context.Background(), parts[1])
	fail := func(Delivery) error { return errors.New("disk full") }
	if n, _ := b.srv.ReceiveBundles(context.Background(), partial, fail); n != 0 || partial.Len() != 2 {
		t.Fatalf("a bundle that could not be kept was acknowledged: %d, %d left", n, partial.Len())
	}
	if n, _ := b.srv.ReceiveBundles(context.Background(), partial, keepInto(got)); n != 1 {
		t.Fatal("the complete bundle was not taken")
	}
	if ok, _ := a.srv.Delivered(context.Background(), partial, bundle); !ok {
		t.Fatal("no acknowledgement")
	}
}

// TestBundleRefusedAndForged: the sender's policy applies to bundles, and
// parts forged in another identity's name are dropped.
func TestBundleRefusedAndForged(t *testing.T) {
	d := newDir()
	mb := &MemMailbox{}
	a := startAgent(t, d, newKey(t), "a", "DE", "EU", "")
	b := startAgent(t, d, newKey(t), "b", "DE", "EU", "")
	gb := startAgent(t, d, newKey(t), "gb", "GB", "UK", "")
	a.store.Put("eu", &Object{Data: []byte("eu only"), Jurisdictions: []string{"EU"}})
	if _, err := a.srv.SendBundle(context.Background(), mb, gb.rec.ID, "eu", time.Hour); !errors.Is(err, ErrRefused) {
		t.Fatalf("bundle to UK: %v", err)
	}
	if _, err := a.srv.SendBundle(context.Background(), mb, b.rec.ID, "missing", time.Hour); !errors.Is(err, ErrNoObject) {
		t.Fatalf("missing object: %v", err)
	}
	forger := newKey(t)
	n, _ := NewNonce()
	fake := []byte("forged")
	mb.Post(context.Background(), forge(t, forger, a.rec.ID, KindBundle, b.rec, n,
		&body{Name: "eu", Digest: Digest(fake), Parts: 1, Size: int64(len(fake)), Data: fake}))
	got := map[string][]byte{}
	if k, _ := b.srv.ReceiveBundles(context.Background(), mb, keepInto(got)); k != 0 || len(got) != 0 || mb.Len() != 0 {
		t.Fatalf("forged bundle: taken %d, %d left", k, mb.Len())
	}
	// A real sender whose parts do not make the digest they claim.
	mb.Post(context.Background(), forge(t, a.key, a.rec.ID, KindBundle, b.rec, n,
		&body{Name: "eu", Digest: Digest([]byte("other")), Parts: 1, Size: int64(len(fake)), Data: fake}))
	if k, _ := b.srv.ReceiveBundles(context.Background(), mb, keepInto(got)); k != 0 || len(got) != 0 || mb.Len() != 0 {
		t.Fatalf("bundle with a wrong digest: taken %d, %d left", k, mb.Len())
	}
}
