package identity

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// Store and forward, the idea of the Bundle Protocol in its smallest form.
// A request through the relay needs the callee to be there within seconds.
// A bundle does not: the sender seals an object to the recipient, in parts
// of at most MaxRelayBytes, and leaves them in the mailbox with an expiry.
// Whenever the recipient comes back, it takes the parts, checks each
// signature and the digest of the whole, keeps the object, posts a sealed
// acknowledgement and only then deletes the parts: custody passes from the
// mailbox to the recipient at the acknowledgement. The sender learns of the
// delivery from the acknowledgement; a bundle nobody acknowledged before
// its expiry was not delivered, and its parts are swept.
//
// The sender's policy is checked when the bundle is sent, as for any
// transfer: the recipient must be a registered substrate that the object's
// jurisdictions and the declared links allow.

// MaxBundleParts bounds a bundle at MaxBundleParts × MaxRelayBytes (16 MiB):
// the mailbox lives in the API server's store and is not a data plane.
const MaxBundleParts = 64

// Bundle is what the sender keeps of a bundle it sent, to learn of its
// delivery.
type Bundle struct {
	To      ID
	Nonce   Nonce
	Name    string
	Digest  string
	Parts   int
	Expires time.Time
	// stream: sent as a stream (stream.go), the parts are its chunks.
	stream bool
}

// SendBundle seals the named object to the identity to and leaves it in
// the mailbox until ttl passes.
func (s *Server) SendBundle(ctx context.Context, mb Mailbox, to ID, name string, ttl time.Duration) (*Bundle, error) {
	if ttl < time.Second {
		return nil, fmt.Errorf("identity: bundle ttl %v is under a second", ttl)
	}
	o, rec, _, err := s.authorize(ctx, to, name)
	if err != nil {
		return nil, err
	}
	if o.Size() > MaxBundleParts*MaxRelayBytes {
		// Too large to leave in the mailbox at once: it goes as a stream,
		// a window of chunks at a time.
		return s.sendStream(ctx, mb, o, rec, name, ttl, nil)
	}
	data, err := o.Bytes()
	if err != nil {
		return nil, err
	}
	parts := max(1, (len(data)+MaxRelayBytes-1)/MaxRelayBytes)
	n, err := NewNonce()
	if err != nil {
		return nil, err
	}
	b := &Bundle{To: to, Nonce: n, Name: name, Digest: o.Digest(), Parts: parts, Expires: time.Unix(time.Now().Add(ttl).Unix(), 0).UTC()}
	for i := range parts {
		chunk := data[i*MaxRelayBytes : min(len(data), (i+1)*MaxRelayBytes)]
		m, err := newMessage(s.Key, KindBundle, rec, n, b.Expires,
			&body{Name: name, Digest: b.Digest, Part: i, Parts: parts, Size: int64(len(data)), Data: chunk})
		if err != nil {
			return nil, err
		}
		if err := mb.Post(ctx, m); err != nil {
			// The parts already posted expire with the bundle.
			return nil, fmt.Errorf("identity: bundle %s part %d/%d: %w", name, i+1, parts, err)
		}
	}
	return b, nil
}

// Delivered says whether the recipient acknowledged the bundle, and takes
// the acknowledgement out of the mailbox when it did.
func (s *Server) Delivered(ctx context.Context, mb Mailbox, b *Bundle) (bool, error) {
	if b.stream {
		if _, err := s.PumpStreams(ctx, mb); err != nil {
			return false, err
		}
		return s.streamState(b.Nonce)
	}
	acks, err := mb.List(ctx, Of(s.Key), KindAck, &b.Nonce)
	if err != nil {
		return false, err
	}
	for _, a := range acks {
		ab, err := readMessage(s.Key, s.Prekeys, a)
		if err != nil || a.From != b.To || ab.Name != b.Name || ab.Digest != b.Digest {
			continue
		}
		if err := mb.Delete(ctx, a); err != nil {
			return false, err
		}
		return true, nil
	}
	return false, nil
}

// Delivery is an object received as a bundle.
type Delivery struct {
	From   Record
	Name   string
	Digest string
	Data   []byte
}

// ReceiveBundles takes the complete bundles waiting for this server's
// identity, hands each to keep, acknowledges it and deletes its parts, and
// returns how many it took. A bundle whose parts are not all there yet is
// left for a later call. Parts that do not verify or open, bundles that do
// not match their digest, and bundles from identities no substrate holds
// are deleted. When keep fails the bundle stays, unacknowledged, for the
// next call; keep may then see a bundle again whose acknowledgement was
// posted but whose parts were not yet deleted, so it must be idempotent.
func (s *Server) ReceiveBundles(ctx context.Context, mb Mailbox, keep func(Delivery) error) (int, error) {
	msgs, err := mb.List(ctx, Of(s.Key), KindBundle, nil)
	if err != nil {
		return 0, err
	}
	type key struct {
		from  ID
		nonce Nonce
	}
	type group struct {
		msgs    []*Message
		parts   map[int]*body
		first   *body
		expires time.Time
		bad     bool
	}
	groups := map[key]*group{}
	var order []key
	for _, m := range msgs {
		b, err := readMessage(s.Key, s.Prekeys, m)
		if err != nil {
			s.logf("identity: dropped a bundle part claiming %s: %v", m.From.Short(), err)
			mb.Delete(ctx, m)
			continue
		}
		k := key{m.From, m.Nonce}
		g := groups[k]
		if g == nil {
			g = &group{parts: map[int]*body{}, first: b, expires: m.Expires}
			groups[k] = g
			order = append(order, k)
		}
		g.msgs = append(g.msgs, m)
		if m.Expires.Before(g.expires) {
			g.expires = m.Expires
		}
		if !ValidName(b.Name) || b.Parts < 1 || b.Parts > MaxBundleParts || b.Part < 0 || b.Part >= b.Parts ||
			b.Name != g.first.Name || b.Digest != g.first.Digest || b.Parts != g.first.Parts || b.Size != g.first.Size {
			g.bad = true
		}
		g.parts[b.Part] = b
	}
	drop := func(g *group) error {
		for _, m := range g.msgs {
			if err := mb.Delete(ctx, m); err != nil {
				return err
			}
		}
		return nil
	}
	n := 0
	for _, k := range order {
		g := groups[k]
		if !g.bad && len(g.parts) < g.first.Parts {
			continue // the rest is on its way, or never comes and expires
		}
		var data []byte
		if !g.bad {
			for i := range g.first.Parts {
				data = append(data, g.parts[i].Data...)
			}
		}
		if g.bad || int64(len(data)) != g.first.Size || Digest(data) != g.first.Digest {
			s.logf("identity: dropped bundle %s from %s: parts do not make the object they claim", g.first.Name, k.from.Short())
			if err := drop(g); err != nil {
				return n, err
			}
			continue
		}
		from, err := s.Resolver.Resolve(ctx, k.from)
		if err != nil || from.BoxKey == nil {
			s.logf("identity: dropped bundle %s from %s: %v", g.first.Name, k.from.Short(), errors.Join(err, ErrNoBoxKey))
			if err := drop(g); err != nil {
				return n, err
			}
			continue
		}
		if err := keep(Delivery{From: from, Name: g.first.Name, Digest: g.first.Digest, Data: data}); err != nil {
			s.logf("identity: keeping bundle %s from %s: %v (will retry)", g.first.Name, k.from.Short(), err)
			continue
		}
		ack, err := newMessage(s.Key, KindAck, from, k.nonce, g.expires, &body{Name: g.first.Name, Digest: g.first.Digest})
		if err != nil {
			return n, err
		}
		if err := mb.Post(ctx, ack); err != nil {
			return n, err
		}
		if err := drop(g); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}
