package identity

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"

	"github.com/kuberoot-dev/physis/pkg/plan"
)

// TestOutboxReleasesAtWindow: A in DE sends B in FR a bundle over a link
// that is up ten minutes every hour. While the link is down the bundle
// stays with A and nothing is in the mailbox; when the window opens it is
// released, and B takes it as any bundle.
func TestOutboxReleasesAtWindow(t *testing.T) {
	d := newDir()
	clk := newClock()
	base := clk.Now().Truncate(time.Hour)
	// Twenty minutes past the hour: the link is down until the next one.
	clk.t = base.Add(20 * time.Minute)
	mb := &MemMailbox{Now: clk.Now}
	a := startAgent(t, d, newKey(t), "a", "DE", "EU", "")
	b := startAgent(t, d, newKey(t), "b", "FR", "EU", "")
	link := plan.Link{Name: "de-fr", From: "DE", To: "FR", Jurisdictions: []string{"EU"},
		Windows: []plan.Window{{Period: time.Hour, Duration: 10 * time.Minute}}}
	a.srv.Links = func(context.Context) ([]plan.Link, error) { return []plan.Link{link}, nil }
	data := randomBytes(t, 3000)
	a.store.Put("dataset", &Object{Data: data, Jurisdictions: []string{"EU"}})
	out := &Outbox{Server: a.srv, Mailbox: mb, Now: clk.Now}
	ctx := context.Background()

	h, err := out.Send(ctx, b.rec.ID, "dataset", 3*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if h.Bundle != nil || mb.Len() != 0 || !h.Next.Equal(base.Add(time.Hour)) {
		t.Fatalf("sent into a closed link: bundle %v, %d messages, next %v", h.Bundle, mb.Len(), h.Next)
	}
	clk.Add(30 * time.Minute) // 00:50, still down
	if rel, err := out.Release(ctx); err != nil || len(rel) != 0 || mb.Len() != 0 {
		t.Fatalf("released before the window: %v %v", rel, err)
	}
	clk.Add(12 * time.Minute) // 01:02, the window is open
	rel, err := out.Release(ctx)
	if err != nil || len(rel) != 1 || rel[0].Bundle == nil || mb.Len() != 1 || len(out.Held()) != 0 {
		t.Fatalf("not released in the window: %v %v, %d messages", rel, err, mb.Len())
	}
	got := map[string][]byte{}
	if n, err := b.srv.ReceiveBundles(ctx, mb, keepInto(got)); err != nil || n != 1 || !bytes.Equal(got["dataset"], data) {
		t.Fatalf("B took %d: %v", n, err)
	}
	if ok, err := a.srv.Delivered(ctx, mb, rel[0].Bundle); !ok || err != nil {
		t.Fatalf("no acknowledgement: %v", err)
	}
}

// A bundle whose window does not come before it expires is dropped, not
// sent late; an unscheduled link sends at once; a refusal is immediate.
func TestOutboxExpiryAndPolicy(t *testing.T) {
	d := newDir()
	clk := newClock()
	mb := &MemMailbox{Now: clk.Now}
	a := startAgent(t, d, newKey(t), "a", "DE", "EU", "")
	b := startAgent(t, d, newKey(t), "b", "FR", "EU", "")
	c := startAgent(t, d, newKey(t), "c", "GB", "UK", "")
	now := clk.Now()
	links := []plan.Link{
		{Name: "de-fr", From: "DE", To: "FR", Jurisdictions: []string{"EU"}, Windows: []plan.Window{{Start: now.Add(2 * time.Hour), End: now.Add(3 * time.Hour)}}},
		{Name: "de-gb", From: "DE", To: "GB", Jurisdictions: []string{"EU", "UK"}},
	}
	a.srv.Links = func(context.Context) ([]plan.Link, error) { return links, nil }
	a.store.Put("dataset", &Object{Data: []byte("x"), Jurisdictions: []string{"EU"}})
	a.store.Put("open", &Object{Data: []byte("y")})
	out := &Outbox{Server: a.srv, Mailbox: mb, Now: clk.Now}
	ctx := context.Background()

	h, err := out.Send(ctx, b.rec.ID, "dataset", time.Hour)
	if err != nil || h.Bundle != nil || !h.Next.IsZero() {
		t.Fatalf("held %+v: %v", h, err)
	}
	clk.Add(61 * time.Minute)
	if rel, err := out.Release(ctx); len(rel) != 0 || err != nil || len(out.Held()) != 0 {
		t.Fatalf("an expired bundle was kept or sent: %v %v %v", rel, err, out.Held())
	}
	clk.Add(90 * time.Minute) // the window is open now, but the bundle is gone
	if rel, _ := out.Release(ctx); len(rel) != 0 || mb.Len() != 0 {
		t.Fatalf("sent after expiry: %v", rel)
	}
	// The link to GB has no windows: the bundle goes at once.
	if h, err = out.Send(ctx, c.rec.ID, "open", time.Hour); err != nil || h.Bundle == nil || mb.Len() != 1 {
		t.Fatalf("unscheduled link: %+v %v", h, err)
	}
	// The policy is applied when the bundle is handed over, not at the window.
	if _, err := out.Send(ctx, c.rec.ID, "dataset", time.Hour); !errors.Is(err, ErrRefused) {
		t.Fatalf("EU data to the UK: %v", err)
	}
	// A disrupted link holds bundles like a closed window.
	links[1].Disrupted = &plan.Disruption{Since: clk.Now().Add(-time.Minute), Reason: "cut"}
	if h, err = out.Send(ctx, c.rec.ID, "open", time.Hour); err != nil || h.Bundle != nil {
		t.Fatalf("sent over a disrupted link: %+v %v", h, err)
	}
}

// TestResumeDigest: a fetch stopped part way (the window closed) keeps the
// bytes it has and continues from there; bytes that are not a prefix of
// the content fail the digest.
func TestResumeDigest(t *testing.T) {
	d := newDir()
	a := startAgent(t, d, newKey(t), "a", "DE", "EU", "")
	b := startAgent(t, d, newKey(t), "b", "DE", "EU", "127.0.0.1:0")
	data := randomBytes(t, 300<<10)
	b.store.Put("dataset", &Object{Data: data})
	c := a.client(d)
	ctx, cancel := context.WithCancel(context.Background())
	c.OnChunk = func(done, total int64) {
		if done >= 128<<10 {
			cancel()
		}
	}
	f := &Fetched{Digest: Digest(data)}
	if err := c.ResumeDigest(ctx, b.rec.ID, f); err == nil {
		t.Fatal("the fetch went on after the window closed")
	}
	if n := len(f.Data); n != 128<<10 || !bytes.Equal(f.Data, data[:n]) {
		t.Fatalf("kept %d bytes", n)
	}
	c.OnChunk = nil
	if err := c.ResumeDigest(context.Background(), b.rec.ID, f); err != nil || !bytes.Equal(f.Data, data) {
		t.Fatalf("resume: %v, %d bytes", err, len(f.Data))
	}
	bad := &Fetched{Digest: Digest(data), Data: []byte("not the start")}
	if err := c.ResumeDigest(context.Background(), b.rec.ID, bad); !errors.Is(err, ErrDigestMismatch) {
		t.Fatalf("a wrong prefix: %v", err)
	}
}
