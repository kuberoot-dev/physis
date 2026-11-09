package identity

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/kuberoot-dev/physis/pkg/plan"
)

// Bundles over scheduled links. In delay-tolerant networking a bundle waits
// at the node that holds it until the next contact to its next hop (ref:
// rfc4838): sending into a link that is down only fills a queue that
// nobody drains. When the declared link from this server's zone to the
// recipient's carries a contact plan (plan.Window) or is disrupted, the
// Outbox keeps the bundle with the sender and leaves it in the mailbox only
// when a window is open; an unscheduled link, or none declared, is always
// open, and the bundle goes at once, as SendBundle sends it. The expiry is
// fixed when the bundle is handed to the outbox: the wait for a window
// counts against it, and a bundle whose window does not come before it
// expires is dropped, never sent late.

// Contact says whether the path from this server's zone to the record's
// is up at t, and if not, when it next comes up before horizon (zero when
// it does not). A pair of zones with no declared link is always up here:
// whether such a pair may exchange data at all is the policy's decision.
func (s *Server) Contact(ctx context.Context, to Record, t, horizon time.Time) (open bool, next time.Time, err error) {
	if s.Links == nil {
		return true, t, nil
	}
	links, err := s.Links(ctx)
	if err != nil {
		return false, time.Time{}, fmt.Errorf("%w: links unknown: %v", ErrRefused, err)
	}
	l, ok := plan.FindLink(links, s.Zone, to.Zone)
	if !ok || !l.Scheduled() {
		return true, t, nil
	}
	open, _, next = l.OpenAt(t, horizon)
	return open, next, nil
}

// Held is a bundle the outbox keeps until its link's window opens.
type Held struct {
	To      ID
	Name    string
	Expires time.Time
	// Bundle is set once the bundle was left in the mailbox.
	Bundle *Bundle
	// Next is when the link was last seen to open next (zero: unknown, or
	// no window before the expiry).
	Next time.Time
}

// Outbox holds bundles for scheduled links and releases them when a window
// opens. It is safe for concurrent use.
type Outbox struct {
	Server  *Server
	Mailbox Mailbox
	// Now is the clock windows and expiries are judged by (default
	// time.Now).
	Now func() time.Time

	mu   sync.Mutex
	held []*Held
}

func (o *Outbox) now() time.Time {
	if o.Now != nil {
		return o.Now()
	}
	return time.Now()
}

// Send hands the named object for the identity to the outbox, to be left
// in the mailbox now if the link is up and at its next window otherwise,
// and to expire ttl from now in any case. The sender's policy is checked
// at once, so a refusal is not deferred to the window, and again when the
// bundle is released.
func (o *Outbox) Send(ctx context.Context, to ID, name string, ttl time.Duration) (*Held, error) {
	if ttl < time.Second {
		return nil, fmt.Errorf("identity: bundle ttl %v is under a second", ttl)
	}
	if _, _, _, err := o.Server.authorize(ctx, to, name); err != nil {
		return nil, err
	}
	h := &Held{To: to, Name: name, Expires: o.now().Add(ttl)}
	o.mu.Lock()
	o.held = append(o.held, h)
	o.mu.Unlock()
	if _, err := o.Release(ctx); err != nil {
		return h, err
	}
	return h, nil
}

// Release leaves in the mailbox every held bundle whose link is up now,
// drops those that expired waiting, and returns the bundles it released.
// A bundle that cannot be sent for another reason (the policy now refuses
// it, the mailbox fails) stays held, and the first such error is returned.
func (o *Outbox) Release(ctx context.Context) ([]*Held, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	now := o.now()
	var out, keep []*Held
	var first error
	for _, h := range o.held {
		if h.Bundle != nil {
			continue
		}
		if !now.Before(h.Expires) {
			o.Server.logf("identity: bundle %s for %s expired waiting for its link's window", h.Name, h.To.Short())
			continue
		}
		rec, err := o.Server.Resolver.Resolve(ctx, h.To)
		var open bool
		if err == nil {
			open, h.Next, err = o.Server.Contact(ctx, rec, now, h.Expires)
		}
		if err == nil && open {
			h.Bundle, err = o.Server.SendBundle(ctx, o.Mailbox, h.To, h.Name, h.Expires.Sub(now))
			if err == nil {
				out = append(out, h)
				continue
			}
		}
		if err != nil && first == nil {
			first = err
		}
		keep = append(keep, h)
	}
	o.held = keep
	return out, first
}

// Held lists the bundles still waiting for a window.
func (o *Outbox) Held() []Held {
	o.mu.Lock()
	defer o.mu.Unlock()
	out := make([]Held, 0, len(o.held))
	for _, h := range o.held {
		out = append(out, *h)
	}
	return out
}
