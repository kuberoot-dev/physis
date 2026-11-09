package identity

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"
)

// The relay is the way to an identity with no direct endpoint, such as an
// agent behind NAT that can reach the API server but accepts no
// connections, or one that is away for a while. Both sides exchange
// messages through a shared mailbox, which the agents keep as Message
// objects in the API server (package relay) and the tests keep in memory.
//
// Every message is sealed to the recipient's box key and signed by the
// sender's identity key over the sealed bytes and the header: kind, both
// identities, nonce and expiry. The mailbox, and whoever can read or write
// it, can drop, delay or replay a message, but cannot read it, change it or
// write one in someone else's name. A response echoes the request's nonce,
// so it is a challenge-response: only the holder of the callee's key can
// produce it, and it answers no other request. Expired messages are left
// out of every listing and swept.

// MaxRelayBytes is the most data one relayed message may carry. A larger
// object goes as a bundle of several messages (SendBundle).
const MaxRelayBytes = 256 << 10

// MaxSealedBytes is the most sealed bytes a mailbox accepts in one message:
// MaxRelayBytes of data in base64 inside the sealed JSON, and room for the
// rest. Base64 of it again in the object stays far under what the API
// server stores in one object.
const MaxSealedBytes = MaxRelayBytes*4/3 + 4<<10

// Kinds of relay messages.
const (
	KindRequest  = "request"
	KindResponse = "response"
	KindBundle   = "bundle"
	KindAck      = "ack"
	// KindChunk carries a page of the manifest or one chunk of a stream
	// pushed to its recipient (SendStream); a stream answering a request
	// travels as responses under the request's nonce.
	KindChunk = "chunk"
	// KindProgress acknowledges the chunks of a stream received so far.
	KindProgress = "progress"
)

// Message is one relayed message as the mailbox keeps it.
type Message struct {
	Kind    string
	From    ID
	To      ID
	Nonce   Nonce
	Expires time.Time // whole seconds
	// Prekey names the recipient's prekey the message was also sealed to;
	// zero when it was sealed to the box key alone.
	Prekey PrekeyID
	Sealed []byte
	Sig    []byte
}

func (m *Message) header() [][]byte {
	exp := binary.BigEndian.AppendUint64(nil, uint64(m.Expires.Unix()))
	h := [][]byte{[]byte(m.Kind), m.From[:], m.To[:], m.Nonce[:], exp}
	if !m.Prekey.IsZero() {
		// Only when set, so that messages without a prekey sign the same
		// bytes as before prekeys existed.
		h = append(h, []byte("prekey"), m.Prekey[:])
	}
	return h
}

func (m *Message) parts() [][]byte {
	h := sha256.Sum256(m.Sealed)
	return append(m.header(), h[:])
}

// Verify checks that the message was signed by the identity in From.
func (m *Message) Verify() error {
	if !verify(m.From, "message", m.Sig, m.parts()...) {
		return fmt.Errorf("%w: relay message claims %s", ErrNotProven, m.From.Short())
	}
	return nil
}

// Name is a name for the message's object, derived from its signature, so
// posting the same message twice is idempotent.
func (m *Message) Name() string {
	h := sha256.Sum256(m.Sig)
	return "m-" + hex.EncodeToString(h[:16])
}

// Expired says whether the message is past its expiry at now.
func (m *Message) Expired(now time.Time) bool { return !now.Before(m.Expires) }

// body is the sealed content of a message. A request names the object; a
// response carries it or the refusal; a part of a bundle carries one piece
// of the object, its number and the digest of the whole; an ack names the
// bundle it acknowledges by name and digest.
type body struct {
	Name   string `json:"name"`
	Digest string `json:"digest,omitempty"`
	Error  string `json:"error,omitempty"`
	Part   int    `json:"part,omitempty"`
	Parts  int    `json:"parts,omitempty"`
	Size   int64  `json:"size,omitempty"`
	Data   []byte `json:"data,omitempty"`
	// Fields of chunked streams (stream.go).
	streamBody
}

// newMessage seals b to the identity of to and signs it.
func newMessage(priv ed25519.PrivateKey, kind string, to Record, n Nonce, expires time.Time, b *body) (*Message, error) {
	if len(b.Data) > MaxRelayBytes {
		return nil, fmt.Errorf("%w: %d bytes, limit %d", ErrTooLarge, len(b.Data), MaxRelayBytes)
	}
	plain, err := json.Marshal(b)
	if err != nil {
		return nil, err
	}
	m := &Message{Kind: kind, From: Of(priv), To: to.ID, Nonce: n, Expires: time.Unix(expires.Unix(), 0).UTC()}
	// The freshest prekey that outlives the message, when the recipient
	// publishes one; a message that would outlive every prekey is sealed to
	// the box key alone, as before prekeys.
	pk := choosePrekey(to.Prekeys, m.Expires)
	if pk != nil {
		m.Prekey = pk.ID
	}
	if m.Sealed, err = seal(priv, to.ID, to.BoxKey, pk, message("message", m.header()...), plain); err != nil {
		return nil, err
	}
	m.Sig = sign(priv, "message", m.parts()...)
	return m, nil
}

// readMessage checks the signature of a message to priv's identity and
// opens it, with the prekey of pks the message names, if it names one.
func readMessage(priv ed25519.PrivateKey, pks *PrekeyStore, m *Message) (*body, error) {
	if m.To != Of(priv) {
		return nil, ErrNotSealedForUs
	}
	if err := m.Verify(); err != nil {
		return nil, err
	}
	plain, err := open(priv, pks, m.Prekey, m.From, message("message", m.header()...), m.Sealed)
	if err != nil {
		return nil, err
	}
	b := &body{}
	if err := json.Unmarshal(plain, b); err != nil {
		return nil, fmt.Errorf("identity: relay message from %s: %w", m.From.Short(), err)
	}
	return b, nil
}

// Mailbox keeps messages between identities until their recipient takes
// them. Post must refuse sealed bytes over MaxSealedBytes and accept the
// same message twice; List returns the unexpired messages of a kind to an
// identity, only those with the given nonce when one is set; Delete
// removes one message and succeeds when it is already gone.
type Mailbox interface {
	Post(ctx context.Context, m *Message) error
	List(ctx context.Context, to ID, kind string, nonce *Nonce) ([]*Message, error)
	Delete(ctx context.Context, m *Message) error
}

// ErrTooLarge is returned for data over MaxRelayBytes.
var ErrTooLarge = errors.New("identity: too large for the relay")

// CheckSize is the size check every Mailbox makes in Post.
func CheckSize(m *Message) error {
	if len(m.Sealed) > MaxSealedBytes {
		return fmt.Errorf("%w: %d sealed bytes, limit %d", ErrTooLarge, len(m.Sealed), MaxSealedBytes)
	}
	return nil
}

// MemMailbox is a Mailbox in memory.
type MemMailbox struct {
	// Now, when set, is the clock expiry is judged by.
	Now func() time.Time
	mu  sync.Mutex
	box []*Message
}

func (r *MemMailbox) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

func (r *MemMailbox) Post(_ context.Context, m *Message) error {
	if err := CheckSize(m); err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, x := range r.box {
		if x.Name() == m.Name() {
			return nil
		}
	}
	c := *m
	r.box = append(r.box, &c)
	return nil
}

func (r *MemMailbox) List(_ context.Context, to ID, kind string, nonce *Nonce) ([]*Message, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	var out []*Message
	for _, m := range r.box {
		if m.To == to && m.Kind == kind && (nonce == nil || m.Nonce == *nonce) && !m.Expired(now) {
			c := *m
			out = append(out, &c)
		}
	}
	return out, nil
}

func (r *MemMailbox) Delete(_ context.Context, m *Message) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.box = slices.DeleteFunc(r.box, func(x *Message) bool { return x.Name() == m.Name() })
	return nil
}

// Sweep deletes the expired messages and returns how many there were.
func (r *MemMailbox) Sweep() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	now, n := r.now(), len(r.box)
	r.box = slices.DeleteFunc(r.box, func(x *Message) bool { return x.Expired(now) })
	return n - len(r.box)
}

// Len is the number of messages kept, expired or not.
func (r *MemMailbox) Len() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.box)
}

// viaRelay asks for an object through the relay and waits for the answer.
func (c *Client) viaRelay(ctx context.Context, to Record, name string) ([]byte, error) {
	n, err := NewNonce()
	if err != nil {
		return nil, err
	}
	req, err := newMessage(c.Key, KindRequest, to, n, time.Now().Add(c.RelayWait), &body{Name: name})
	if err != nil {
		return nil, err
	}
	if err := c.Relay.Post(ctx, req); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, c.RelayWait)
	defer cancel()
	self := Of(c.Key)
	for {
		answers, err := c.Relay.List(ctx, self, KindResponse, &n)
		if err != nil {
			return nil, err
		}
		for _, a := range answers {
			// Anyone can post to the mailbox; only an answer signed by the
			// identity asked, for this nonce, that opens, counts.
			b, err := readMessage(c.Key, c.Prekeys, a)
			if err != nil || a.From != to.ID || b.Name != name {
				continue
			}
			c.Relay.Delete(ctx, a)
			if b.Error != "" {
				return nil, remoteError(b.Error)
			}
			if Digest(b.Data) != b.Digest {
				return nil, fmt.Errorf("identity: relayed %s does not match its digest", name)
			}
			return b.Data, nil
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("identity: no relayed answer from %s for %s: %w", to.ID.Short(), name, ctx.Err())
		case <-time.After(c.RelayPoll):
		}
	}
}

// remoteError restores the sentinel of a peer's refusal carried as text.
func remoteError(msg string) error {
	for _, e := range []error{ErrTooLarge, ErrNoObject, ErrRefused, ErrDigestMismatch, ErrBusy} {
		if strings.HasPrefix(msg, e.Error()) {
			return fmt.Errorf("%w%s", e, strings.TrimPrefix(msg, e.Error()))
		}
	}
	return errors.New(msg)
}

// ServeRelay answers the requests waiting in the mailbox for this server's
// identity, under the same policy as the direct channel, and returns how
// many it answered. A request that does not verify or open is deleted; so
// is one from an identity that cannot be answered, because no substrate
// holds it or it publishes no box key. An agent calls it periodically.
func (s *Server) ServeRelay(ctx context.Context, mb Mailbox) (int, error) {
	reqs, err := mb.List(ctx, Of(s.Key), KindRequest, nil)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, q := range reqs {
		b, err := readMessage(s.Key, s.Prekeys, q)
		if err != nil {
			s.logf("identity: dropped a relay request claiming %s: %v", q.From.Short(), err)
			mb.Delete(ctx, q)
			continue
		}
		o, to, _, err := s.authorize(ctx, q.From, b.Name)
		if to.BoxKey == nil {
			s.logf("identity: cannot answer %s via relay for %s: %v", q.From.Short(), b.Name, errors.Join(err, ErrNoBoxKey))
			mb.Delete(ctx, q)
			continue
		}
		if err == nil && b.Stream {
			// A request for a stream is answered chunk by chunk (stream.go).
			err = s.startStream(ctx, mb, o, to, q.Nonce, q.Expires, b, true)
			if err == nil {
				if err := mb.Delete(ctx, q); err != nil {
					return n, err
				}
				n++
				continue
			}
		}
		a := &body{Name: b.Name}
		switch {
		case err != nil:
			a.Error = err.Error()
		case o.Size() > MaxRelayBytes:
			a.Error = fmt.Sprintf("%v: %d bytes, limit %d", ErrTooLarge, o.Size(), MaxRelayBytes)
		default:
			if a.Data, err = o.Bytes(); err != nil {
				a.Error = err.Error()
			} else {
				a.Digest = Digest(a.Data)
			}
		}
		if err != nil {
			s.logf("identity: %s asked via relay for %s: %v", q.From.Short(), b.Name, err)
		}
		m, err := newMessage(s.Key, KindResponse, to, q.Nonce, q.Expires, a)
		if err != nil {
			return n, err
		}
		if err := mb.Post(ctx, m); err != nil {
			return n, err
		}
		if err := mb.Delete(ctx, q); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}
