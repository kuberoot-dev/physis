package identity

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	v1 "github.com/kuberoot-dev/physis/api/v1alpha1"
	"github.com/kuberoot-dev/physis/pkg/cas"
)

// Chunked moves (docs/network.md, "Chunked data"). The receiver asks the
// holder for the manifest of the content at a chunk size, then for every
// chunk its store does not keep yet, checks each chunk against the
// manifest before keeping it, and commits the object only when the chunks,
// read back in order, make the digest it asked for. Nothing is held whole
// on either side, and a transfer broken at any point resumes from the
// chunks already kept, also with another holder of the same content.

// Path of a manifest on the direct channel: GET <path><name>?chunk=<size>.
const manifestPath = "/physis/v1/manifests/"

// serveManifest answers with the manifest of an object, under the same
// policy as the object itself.
func (s *Server) serveManifest(w http.ResponseWriter, r *http.Request) {
	if r.TLS == nil || len(r.TLS.PeerCertificates) == 0 {
		http.Error(w, "an identity is required", http.StatusUnauthorized)
		return
	}
	peer, err := peerID([][]byte{r.TLS.PeerCertificates[0].Raw})
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}
	name := r.PathValue("name")
	cs, err := strconv.ParseInt(r.URL.Query().Get("chunk"), 10, 64)
	if err != nil || cs <= 0 || cs > cas.MaxChunkSize {
		http.Error(w, "chunk must be a size in bytes up to "+strconv.Itoa(cas.MaxChunkSize), http.StatusBadRequest)
		return
	}
	o, _, code, err := s.authorize(r.Context(), peer, name)
	if err != nil {
		s.logf("identity: %s asked for the manifest of %s: %v", peer.Short(), name, err)
		http.Error(w, err.Error(), code)
		return
	}
	m, err := o.Manifest(cs)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(m)
}

// Moved is the result of a chunked fetch into a store and how it went.
type Moved struct {
	Digest string
	Bytes  int64
	// Via is the transport that delivered the last chunk: https, mptcp,
	// quic or api-relay. Reason explains the choice (see Choose).
	Via, Reason string
	// Chunks of the object; Fetched were moved by this call, Resumed were
	// already in the store (an earlier, broken transfer, or another
	// object sharing them).
	Chunks, Fetched, Resumed int
	// Resolutions counts lookups of the identity; Retries counts failed
	// attempts that were retried, and Failures says why they failed.
	Resolutions, Retries int
	Failures             []error
}

// FetchInto moves the content digest from an identity into st, chunk by
// chunk: the direct channel when the identity publishes one that answers,
// otherwise a stream through the mailbox. Chunks already in st are not
// fetched again. Each chunk is checked against the manifest before it is
// kept, and the object is committed, under jurisdictions, only when the
// whole matches digest. Bytes that are not the named content are
// ErrDigestMismatch; they are never committed.
func (c *Client) FetchInto(ctx context.Context, from ID, digest string, st *cas.Store, jurisdictions []string) (*Moved, error) {
	if !IsDigest(digest) {
		return nil, fmt.Errorf("identity: %q is not a content digest (sha256:<64 hex>)", digest)
	}
	c.defaults()
	mv := &Moved{Digest: digest}
	if e, err := st.Entry(digest); err == nil {
		mv.Bytes, mv.Chunks, mv.Resumed = e.Size, len(e.Chunks), len(e.Chunks)
		return mv, nil
	}
	conns := newSessions(c, from)
	defer conns.closeAll()
	var cands []Candidate
	var err error
	cs := c.moveChunk()

	var m *cas.Manifest
	var rec Record
	next := 0 // index into the missing chunks
	var missing []int
	for {
		var last error
		progressed := false
		for attempt := 0; attempt < c.Attempts && !progressed; attempt++ {
			if attempt > 0 {
				mv.Retries++
				mv.Failures = append(mv.Failures, last)
				select {
				case <-ctx.Done():
					return nil, ctx.Err()
				case <-time.After(c.Backoff):
				}
			}
			if attempt > 0 || mv.Resolutions == 0 {
				mv.Resolutions++
				if rec, err = c.Resolver.Resolve(ctx, from); err != nil {
					last = err
					continue
				}
				var reason string
				cands, reason = c.chooseHTTP(ctx, rec)
				mv.Reason = reason
			}
			cand, direct := conns.next(cands)
			if !direct {
				if _, relay := rec.Endpoint(v1.TransportRelay); relay && c.Relay != nil {
					return c.streamInto(ctx, mv, rec, digest, st, jurisdictions)
				}
				last = fmt.Errorf("%w for %s (substrate %s)", ErrNoEndpoint, from.Short(), rec.Substrate)
				continue
			}
			sess, err := conns.get(ctx, cand)
			if err != nil {
				conns.fail(cand, cands)
				last = fmt.Errorf("%s %s: %w", cand.Transport, cand.Address, err)
				continue
			}
			hs := sess.(*httpSession)
			if m == nil {
				got, err := c.manifest(ctx, hs.hc, hs.addr, digest, cs)
				if err != nil {
					var p permanent
					if errors.As(err, &p) {
						return nil, p.error
					}
					conns.fail(cand, cands)
					last = fmt.Errorf("%s %s: %w", cand.Transport, cand.Address, err)
					continue
				}
				m, missing = got, st.Missing(got)
				mv.Chunks, mv.Bytes, mv.Resumed = len(m.Chunks), m.Size, len(m.Chunks)-len(missing)
				progressed = true
				break
			}
			if next >= len(missing) {
				progressed = true
				break
			}
			i := missing[next]
			off := int64(i) * m.ChunkSize
			b, err := c.rangeOf(ctx, hs.hc, hs.addr, digest, off, m.ChunkLen(i))
			if err == nil && cas.HashChunk(b) != m.Chunks[i] {
				// The authenticated holder sends bytes that are not those of
				// its own manifest: not a network accident.
				return nil, fmt.Errorf("%w: chunk %d of %s from %s does not match the manifest", ErrDigestMismatch, i, digest, from.Short())
			}
			if err != nil {
				var p permanent
				if errors.As(err, &p) {
					return nil, p.error
				}
				conns.fail(cand, cands)
				last = fmt.Errorf("%s %s: %w", cand.Transport, cand.Address, err)
				continue
			}
			if err := st.PutChunk(m.Chunks[i], b); err != nil {
				return nil, err
			}
			next++
			mv.Fetched++
			mv.Via = hs.via()
			progressed = true
			if c.OnChunk != nil {
				c.OnChunk(int64(mv.Resumed+mv.Fetched), int64(mv.Chunks))
			}
		}
		if !progressed {
			mv.Failures = append(mv.Failures, last)
			if _, relay := rec.Endpoint(v1.TransportRelay); relay && c.Relay != nil {
				return c.streamInto(ctx, mv, rec, digest, st, jurisdictions)
			}
			return nil, fmt.Errorf("identity: fetch %s from %s: %w", digest, from.Short(), last)
		}
		if m != nil && next >= len(missing) {
			break
		}
	}
	if mv.Via == "" {
		mv.Via = v1.TransportHTTPS
	}
	return mv, commit(st, m, jurisdictions)
}

// commit keeps the object, mapping the store's mismatch to the identity
// error a move reports.
func commit(st *cas.Store, m *cas.Manifest, jurisdictions []string) error {
	err := st.Commit(m, jurisdictions)
	if errors.Is(err, cas.ErrDigestMismatch) || errors.Is(err, cas.ErrCorrupt) {
		return fmt.Errorf("%w: %v", ErrDigestMismatch, err)
	}
	return err
}

func (c *Client) moveChunk() int64 {
	if c.MoveChunkSize > 0 {
		return min(c.MoveChunkSize, cas.MaxChunkSize)
	}
	return cas.DefaultChunkSize
}

// manifest asks the holder for the manifest of digest at chunk size cs and
// checks it: well formed, of the content asked for.
func (c *Client) manifest(ctx context.Context, hc *http.Client, addr, digest string, cs int64) (*cas.Manifest, error) {
	u := "https://" + addr + manifestPath + url.PathEscape(digest) + "?chunk=" + strconv.FormatInt(cs, 10)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, permanent{err}
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, statusError(resp, digest)
	}
	m := &cas.Manifest{}
	// A manifest of the largest object the store takes in chunks of 4 KiB
	// is far under this bound.
	if err := json.NewDecoder(io.LimitReader(resp.Body, 256<<20)).Decode(m); err != nil {
		return nil, err
	}
	if err := m.Check(); err != nil {
		return nil, permanent{fmt.Errorf("%w: %v", ErrDigestMismatch, err)}
	}
	if m.Digest != digest || m.ChunkSize != cs {
		return nil, permanent{fmt.Errorf("%w: asked for %s in chunks of %d, the manifest is of %s in chunks of %d", ErrDigestMismatch, digest, cs, m.Digest, m.ChunkSize)}
	}
	return m, nil
}

// rangeOf asks for n bytes of digest from off, pinned to the digest.
func (c *Client) rangeOf(ctx context.Context, hc *http.Client, addr, digest string, off, n int64) ([]byte, error) {
	u := "https://" + addr + objectPath + url.PathEscape(digest)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, permanent{err}
	}
	req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", off, off+n-1))
	req.Header.Set("If-Range", `"`+digest+`"`)
	resp, err := hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusPartialContent:
		if etag := strings.Trim(resp.Header.Get("ETag"), `"`); etag != digest {
			return nil, permanent{fmt.Errorf("%w: announced as %s, expected %s", ErrDigestMismatch, etag, digest)}
		}
		b, err := io.ReadAll(io.LimitReader(resp.Body, n+1))
		if err != nil {
			return nil, err
		}
		if int64(len(b)) != n {
			return nil, fmt.Errorf("identity: range of %d bytes came with %d", n, len(b))
		}
		return b, nil
	case http.StatusOK:
		// The whole object instead of a range: its digest is not the one
		// pinned, or the server ignores ranges.
		return nil, permanent{fmt.Errorf("%w: %s changed during the transfer", ErrDigestMismatch, digest)}
	default:
		return nil, statusError(resp, digest)
	}
}

// statusError reads a refusal; server errors are worth another attempt,
// the rest are final.
func statusError(resp *http.Response, name string) error {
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
		return err
	}
	return permanent{err}
}
