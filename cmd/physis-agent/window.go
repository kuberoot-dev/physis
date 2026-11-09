package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/kuberoot-dev/physis/pkg/identity"
	"github.com/kuberoot-dev/physis/pkg/plan"
)

// Contact windows (docs/network.md). A Link with a contact plan carries
// data only inside its windows. A bundle sent with -send waits with the
// sender until the link to the recipient's zone is up; a move planned over
// such a link runs only inside the windows the plan lists, and a move that
// does not finish in one window stops at its end and continues in the next.

// releaseAtWindow hands a bundle to an outbox and waits until it is left
// in the mailbox, at the link's next window when the link is down now.
func releaseAtWindow(ctx context.Context, srv *identity.Server, mb identity.Mailbox, to identity.ID, name string, ttl time.Duration) (*identity.Bundle, error) {
	out := &identity.Outbox{Server: srv, Mailbox: mb}
	h, err := out.Send(ctx, to, name, ttl)
	if h == nil {
		return nil, err // refused, or not a bundle at all
	}
	for h.Bundle == nil {
		switch {
		case !time.Now().Before(h.Expires):
			return nil, fmt.Errorf("%s expired before the link to %s opened", name, to.Short())
		case err != nil:
			log.Printf("send: %v (will retry)", err)
		case !h.Next.IsZero():
			log.Printf("send: the link to %s is down; %s waits for the window at %s", to.Short(), name, h.Next.Format(time.RFC3339))
		default:
			log.Printf("send: the link to %s has no window before %s expires", to.Short(), name)
		}
		step := time.Minute
		if !h.Next.IsZero() {
			step = min(step, time.Until(h.Next))
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(max(step, time.Second)):
		}
		// Release fills in h.Bundle when it leaves the bundle in the mailbox.
		_, err = out.Release(ctx)
	}
	return h.Bundle, nil
}

// errWindowClosed marks a move that ran out of planned windows.
var errWindowClosed = errors.New("the move did not complete within the link's planned windows")

// fetchInWindows fetches the content from the holder inside the windows
// of the plan, continuing in each window where the last one stopped. It
// returns the fetch and the seconds spent moving (inside windows only, not
// the waits between them, which the link's learned speed must not include).
func fetchInWindows(ctx context.Context, c *identity.Client, from identity.ID, digest string, windows []plan.Segment) (*identity.Fetched, float64, error) {
	f := &identity.Fetched{Digest: digest}
	var secs float64
	for _, w := range windows {
		if !time.Now().Before(w.End) {
			continue
		}
		if err := waitUntil(ctx, w.Start); err != nil {
			return nil, secs, err
		}
		wctx, cancel := context.WithDeadline(ctx, w.End)
		began := time.Now()
		err := c.ResumeDigest(wctx, from, f)
		secs += time.Since(began).Seconds()
		closed := wctx.Err() != nil && ctx.Err() == nil
		cancel()
		if err == nil {
			return f, secs, nil
		}
		if !closed {
			return nil, secs, err
		}
		log.Printf("move: the window closed at %s with %d bytes of %s; continuing in the next", w.End.Format(time.RFC3339), len(f.Data), digest)
	}
	return nil, secs, fmt.Errorf("%w (%d windows, %d bytes received)", errWindowClosed, len(windows), len(f.Data))
}
