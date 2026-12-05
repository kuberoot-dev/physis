package identity

import (
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	v1 "github.com/kuberoot-dev/physis/api/v1alpha1"
	"github.com/kuberoot-dev/physis/pkg/plan"
)

// Client fetches objects from identities.
type Client struct {
	Key      ed25519.PrivateKey
	Resolver *Resolver
	// Relay is used when the identity publishes api-relay and has no
	// direct endpoint, or its direct endpoint does not answer; nil turns
	// the fallback off.
	Relay Mailbox
	// ChunkSize is the size of one ranged request (default 1 MiB). A
	// broken transfer loses at most one chunk.
	ChunkSize int64
	// Attempts per chunk before giving up (default 5); every attempt after
	// the first resolves the identity again.
	Attempts int
	// Backoff between attempts (default 200 ms).
	Backoff time.Duration
	// RelayWait bounds the wait for an answer through the relay (default
	// 30 s).
	RelayWait time.Duration
	// RelayPoll is the interval between looks for the answer (default
	// 100 ms).
	RelayPoll time.Duration
	// OnChunk, when set, is called after every chunk received directly.
	OnChunk func(done, total int64)

	// Transport selection (transport.go, choose.go). Transports are the
	// transports this side can dial; nil means DefaultTransports(). Zone
	// and Paths describe this side; an empty Zone is read from this
	// identity's own substrate when it has one. Links, when set, lets a
	// declared low-latency link between two zones count as local.
	Transports []Transport
	Zone       string
	Paths      int
	Links      func(ctx context.Context) ([]plan.Link, error)
	// DialTimeout bounds setting up a connection on one transport
	// (default 10 s), so a dead transport falls back quickly.
	DialTimeout time.Duration
	// Peers, when set, also accepts a server that presents a chain other
	// than a self-signed identity certificate, such as an X.509-SVID, if
	// it maps to the identity asked for (package svid).
	Peers PeerMapper
	// Prekeys, when set, holds this identity's signed prekeys, so that
	// answers sealed to them through the relay open.
	Prekeys *PrekeyStore
	// MoveChunkSize is the chunk size FetchInto asks manifests in
	// (default cas.DefaultChunkSize, which also fits the mailbox).
	MoveChunkSize int64
	// StreamTTL is how long a stream asked through the mailbox may take
	// before it is asked again from the last chunk kept (default 1 h).
	StreamTTL time.Duration

	// defaultsOnce fills the zero fields above once: the anchors measure
	// many substrates in parallel through one Client, and filling them on
	// every call raced.
	defaultsOnce sync.Once
}

// Fetched is the result of a fetch and how it went.
type Fetched struct {
	Data   []byte
	Digest string
	// Via is the transport the last chunk actually travelled on: https
	// (TCP), mptcp (only when the kernel negotiated Multipath TCP), quic,
	// homa or api-relay.
	Via string
	// Asked is the transport the selection chose for the last chunk; it
	// differs from Via when an mptcp connection came up as plain TCP.
	Asked string
	// Reason explains the choice of transport (see Choose).
	Reason string
	// Fallbacks lists, in order, the transports that failed and were
	// demoted during the fetch.
	Fallbacks []string
	// Resolutions counts lookups of the identity; Retries counts failed
	// attempts that were retried, and Failures says why they failed.
	Resolutions, Retries int
	Failures             []error
}

// ErrDigestMismatch is returned when the bytes received are not the ones
// their digest names: the peer serves other content under the name, or
// the object changed during the transfer.
var ErrDigestMismatch = errors.New("identity: content does not match its digest")

// ErrNoEndpoint is returned when the identity has no endpoint the client
// can use.
var ErrNoEndpoint = errors.New("identity: no usable endpoint")

// permanent marks errors that another attempt will not change: the peer
// was reached, authenticated and said no.
type permanent struct{ error }

func (p permanent) Unwrap() error { return p.error }

func (c *Client) defaults() { c.defaultsOnce.Do(c.fillDefaults) }

func (c *Client) fillDefaults() {
	if c.ChunkSize <= 0 {
		c.ChunkSize = 1 << 20
	}
	if c.Attempts <= 0 {
		c.Attempts = 5
	}
	if c.Backoff == 0 {
		c.Backoff = 200 * time.Millisecond
	}
	if c.RelayWait <= 0 {
		c.RelayWait = 30 * time.Second
	}
	if c.DialTimeout <= 0 {
		c.DialTimeout = 10 * time.Second
	}
	if c.RelayPoll <= 0 {
		c.RelayPoll = 100 * time.Millisecond
	}
	if c.StreamTTL <= 0 {
		c.StreamTTL = time.Hour
	}
}

// viaRelayInto fetches the whole object through the relay into f, if the
// identity publishes api-relay and the client has a mailbox; ok is false
// when it does not. Bytes already received directly must be a prefix of
// the same object.
func (c *Client) viaRelayInto(ctx context.Context, f *Fetched, rec Record, name string) (ok bool, err error) {
	if _, relay := rec.Endpoint(v1.TransportRelay); !relay || c.Relay == nil {
		return false, nil
	}
	data, err := c.viaRelay(ctx, rec, name)
	if err != nil {
		return true, err
	}
	// The digest is pinned either by FetchDigest or by the direct chunks
	// already received; the unsealed bytes must be that content.
	if f.Digest != "" && Digest(data) != f.Digest {
		return true, fmt.Errorf("%w: %s through the relay is %s, expected %s", ErrDigestMismatch, name, Digest(data), f.Digest)
	}
	f.Data, f.Digest, f.Via, f.Asked = data, Digest(data), v1.TransportRelay, v1.TransportRelay
	return true, nil
}

// Fetch gets a named object from an identity. It resolves the identity to
// its current endpoints, picks the transports for this pair of substrates
// in order of preference (Choose), connects, and checks that the peer
// holds the identity's key before asking for anything. When the endpoint
// stops answering or turns out to be held by someone else (the substrate
// moved, restarted elsewhere, or the address was given to another
// machine), the client demotes that transport, resolves the identity again
// and continues from the last byte it has, on the next transport in the
// order. The result is checked against the content digest the peer
// announced at the first chunk.
func (c *Client) Fetch(ctx context.Context, from ID, name string) (*Fetched, error) {
	return c.fetch(ctx, from, name, "")
}

// FetchDigest gets the object whose content is digest from an identity:
// content addressing end to end. The digest is the name asked for, it is
// pinned from the first byte (a peer announcing other content fails at
// once, before the transfer), and the whole result is checked against it,
// so bytes that are not the named content are never returned. A mismatch
// is ErrDigestMismatch.
func (c *Client) FetchDigest(ctx context.Context, from ID, digest string) (*Fetched, error) {
	if !IsDigest(digest) {
		return nil, fmt.Errorf("identity: %q is not a content digest (sha256:<64 hex>)", digest)
	}
	return c.fetch(ctx, from, digest, digest)
}

// fetch gets name from an identity; want, when set, is the digest the
// content must have.
func (c *Client) fetch(ctx context.Context, from ID, name, want string) (*Fetched, error) {
	f := &Fetched{Digest: want}
	if err := c.fetchInto(ctx, from, name, f); err != nil {
		return nil, err
	}
	return f, nil
}

// ResumeDigest fetches the content f.Digest from an identity into f,
// continuing after the bytes f already holds, which must be a prefix of
// that content. On an error f keeps every byte received so far, so a move
// stopped at the end of a contact window continues in the next one with
// another call; only a complete result is checked against the digest and
// returned without error.
func (c *Client) ResumeDigest(ctx context.Context, from ID, f *Fetched) error {
	if !IsDigest(f.Digest) {
		return fmt.Errorf("identity: %q is not a content digest (sha256:<64 hex>)", f.Digest)
	}
	return c.fetchInto(ctx, from, f.Digest, f)
}

// fetchInto gets name from an identity into f, after the bytes f holds.
func (c *Client) fetchInto(ctx context.Context, from ID, name string, f *Fetched) error {
	c.defaults()
	conns := newSessions(c, from)
	defer conns.closeAll()
	var rec Record
	var choice Choice
	var err error
	total := int64(-1)
	for total < 0 || int64(len(f.Data)) < total {
		var last error
		ok := false
		for attempt := 0; attempt < c.Attempts && !ok; attempt++ {
			if attempt > 0 {
				f.Retries++
				f.Failures = append(f.Failures, last)
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-time.After(c.Backoff):
				}
			}
			if attempt > 0 || f.Resolutions == 0 {
				f.Resolutions++
				if rec, err = c.Resolver.Resolve(ctx, from); err != nil {
					last = err
					continue
				}
				choice = c.choose(ctx, rec)
				f.Reason = choice.Reason
			}
			cand, direct := conns.next(choice.Candidates)
			if !direct {
				if relayed, err := c.viaRelayInto(ctx, f, rec, name); relayed {
					return err
				}
				last = fmt.Errorf("%w for %s (substrate %s)", ErrNoEndpoint, from.Short(), rec.Substrate)
				continue
			}
			sess, err := conns.get(ctx, cand)
			var chunk []byte
			var size int64
			var etag string
			if err == nil {
				chunk, size, etag, err = sess.chunk(ctx, name, int64(len(f.Data)), f.Digest)
			}
			if err != nil {
				var p permanent
				if errors.As(err, &p) {
					return p.error
				}
				// A stale connection to the old endpoint must not be
				// reused, and the next attempt prefers another transport.
				if conns.fail(cand, choice.Candidates) {
					f.Fallbacks = append(f.Fallbacks, cand.Transport)
				}
				last = fmt.Errorf("%s %s: %w", cand.Transport, cand.Address, err)
				continue
			}
			if len(chunk) == 0 && size > int64(len(f.Data)) {
				return fmt.Errorf("identity: %s: empty range before the end", name)
			}
			if f.Digest == "" {
				f.Digest = etag
			}
			f.Data = append(f.Data, chunk...)
			f.Via, f.Asked = sess.via(), cand.Transport
			total = size
			ok = true
			if c.OnChunk != nil {
				c.OnChunk(int64(len(f.Data)), total)
			}
		}
		if !ok {
			// The direct endpoint did not answer: an identity that also
			// publishes api-relay is asked through the mailbox.
			f.Failures = append(f.Failures, last)
			if relayed, err := c.viaRelayInto(ctx, f, rec, name); relayed {
				return err
			}
			return fmt.Errorf("identity: fetch %s from %s: %w", name, from.Short(), last)
		}
	}
	if Digest(f.Data) != f.Digest {
		return fmt.Errorf("%w: %s, expected %s", ErrDigestMismatch, name, f.Digest)
	}
	return nil
}

// chunk asks for the bytes of name from offset on, at most one chunk. It
// returns the bytes, the size of the whole object and its digest.
func (c *Client) chunk(ctx context.Context, hc *http.Client, addr, name string, offset int64, digest string) ([]byte, int64, string, error) {
	u := "https://" + addr + objectPath + url.PathEscape(name)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, 0, "", permanent{err}
	}
	req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", offset, offset+c.ChunkSize-1))
	if digest != "" {
		// If the object changed since the first chunk, the server answers
		// with the whole new object instead of a range: detected below.
		req.Header.Set("If-Range", `"`+digest+`"`)
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, 0, "", err
	}
	defer resp.Body.Close()
	etag := strings.Trim(resp.Header.Get("ETag"), `"`)
	switch resp.StatusCode {
	case http.StatusPartialContent:
		if digest != "" && etag != digest {
			return nil, 0, "", permanent{fmt.Errorf("%w: %s is announced as %s, expected %s", ErrDigestMismatch, name, etag, digest)}
		}
		size, err := rangeTotal(resp.Header.Get("Content-Range"))
		if err != nil {
			return nil, 0, "", err
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, c.ChunkSize))
		if err != nil {
			return nil, 0, "", err
		}
		return body, size, etag, nil
	case http.StatusOK:
		if offset > 0 {
			return nil, 0, "", permanent{fmt.Errorf("%w: %s changed during the transfer", ErrDigestMismatch, name)}
		}
		if digest != "" && etag != digest {
			return nil, 0, "", permanent{fmt.Errorf("%w: %s is announced as %s, expected %s", ErrDigestMismatch, name, etag, digest)}
		}
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			return nil, 0, "", err
		}
		return body, int64(len(body)), etag, nil
	case http.StatusRequestedRangeNotSatisfiable:
		// An empty object has no byte 0.
		if size, err := rangeTotal(resp.Header.Get("Content-Range")); err == nil && size == 0 && offset == 0 {
			return nil, 0, etag, nil
		}
		return nil, 0, "", permanent{fmt.Errorf("identity: %s: range not satisfiable", name)}
	default:
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		text := strings.TrimSpace(string(msg))
		var err error
		switch resp.StatusCode {
		case http.StatusNotFound:
			err = fmt.Errorf("%w: %s", ErrNoObject, name)
		case http.StatusForbidden:
			if err = remoteError(text); !errors.Is(err, ErrRefused) {
				err = fmt.Errorf("%w: %s", ErrRefused, text)
			}
		default:
			err = fmt.Errorf("identity: %s: %s: %s", name, resp.Status, text)
		}
		if resp.StatusCode >= 500 {
			return nil, 0, "", err
		}
		return nil, 0, "", permanent{err}
	}
}

// rangeTotal reads the size from "bytes a-b/size" or "bytes */size".
func rangeTotal(h string) (int64, error) {
	i := strings.LastIndexByte(h, '/')
	if i < 0 {
		return 0, fmt.Errorf("identity: bad Content-Range %q", h)
	}
	return strconv.ParseInt(h[i+1:], 10, 64)
}
