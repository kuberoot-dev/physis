package identity

import (
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"sync"
	"time"

	v1 "github.com/kuberoot-dev/physis/api/v1alpha1"
	"github.com/kuberoot-dev/physis/pkg/cas"
)

// Streams through the mailbox: store and forward for objects of any size.
// A bundle (bundle.go) is posted whole, so it is bounded by what the API
// server should keep at once. A stream is not: the sender posts the
// manifest of the object in pages, then at most Window chunks, each chunk
// a Message of its own. The receiver checks every chunk against the
// manifest, keeps it in its chunk store, deletes its message and posts a
// progress message saying that every chunk before Next is kept; only then
// does the sender post the next ones. The mailbox thus holds at most
// Window chunks of a stream at any time, whatever the size of the object.
//
// Nothing is lost by a break on either side. The chunks the receiver kept
// are on its disk and the manifest pages stay in the mailbox until the
// stream is complete, so a receiver that comes back resumes where it was
// and says so in its next progress message. A sender that hears nothing
// for Resend posts the window again; a move whose holder went away is
// asked again, with the index of the first chunk still missing, and the
// new stream starts there. Every message carries the stream's expiry, and
// whatever is left of an abandoned stream is swept with it.
//
// Two uses share the mechanism. A move asks for a stream with a request
// (body.Stream), and the holder answers with responses under the
// request's nonce (Client.FetchInto). A sender pushes an object with
// SendStream, as chunk messages under a nonce of its own, to a recipient
// that need not be there (ReceiveStreams); SendBundle does this by itself
// for objects over the bundle limit.

// ProgressTTL is the lifetime of a progress report that is not the last
// one of its stream (see incoming.progress).
var ProgressTTL = 5 * time.Minute

// StreamLimits bound the streams of a server; zero values take the
// defaults.
type StreamLimits struct {
	// Window is the most chunks of one stream in the mailbox at once
	// (default 8, 2 MiB at the default chunk size).
	Window int
	// MaxStreams is the most streams a server sends at once (default 16).
	MaxStreams int
	// MaxBytes is the largest object sent or accepted as a stream
	// (default 16 GiB).
	MaxBytes int64
	// Resend is how long the sender waits for progress before posting the
	// window again (default 30 s).
	Resend time.Duration
}

func (l StreamLimits) window() int {
	if l.Window > 0 {
		return l.Window
	}
	return 8
}

func (l StreamLimits) maxStreams() int {
	if l.MaxStreams > 0 {
		return l.MaxStreams
	}
	return 16
}

func (l StreamLimits) maxBytes() int64 {
	if l.MaxBytes > 0 {
		return l.MaxBytes
	}
	return 16 << 30
}

func (l StreamLimits) resend() time.Duration {
	if l.Resend > 0 {
		return l.Resend
	}
	return 30 * time.Second
}

// chunksPerPage keeps a page of the manifest well inside one message.
const chunksPerPage = 3000

// ErrBusy is returned when a server already sends as many streams as it
// may; the receiver asks again later.
var ErrBusy = errors.New("identity: too many streams at once")

// streamBody is the part of a message body that streams use.
type streamBody struct {
	// Stream: a request that asks for the answer as a stream.
	Stream bool `json:"stream,omitempty"`
	// ChunkSize asked for, or of the manifest a page belongs to.
	ChunkSize int64 `json:"chunkSize,omitempty"`
	Window    int   `json:"window,omitempty"`
	// A page of the manifest: chunk hashes, the page number, the number
	// of pages and the Merkle root of all chunks.
	Chunks []string `json:"chunks,omitempty"`
	Page   int      `json:"page,omitempty"`
	Pages  int      `json:"pages,omitempty"`
	Root   string   `json:"root,omitempty"`
	// Jurisdictions the receiver must keep the object under.
	Jurisdictions []string `json:"jurisdictions,omitempty"`
	// Chunk: the message carries chunk Part of Parts in Data.
	Chunk bool `json:"chunk,omitempty"`
	// Next: in progress, every chunk before it is kept; in a request, the
	// chunk to start from. Done: the object is committed.
	Next int  `json:"next,omitempty"`
	Done bool `json:"done,omitempty"`
}

// outStream is a stream being sent.
type outStream struct {
	mu      sync.Mutex
	to      Record
	nonce   Nonce
	kind    string // KindResponse answering a request, KindChunk pushed
	name    string
	o       *Object
	m       *cas.Manifest
	jur     []string
	window  int
	acked   int // the receiver keeps every chunk before acked
	posted  int // chunks [acked, posted) were posted since the last progress
	moved   time.Time
	expires time.Time
	done    bool
	err     error
}

// inStream is what a receiver remembers of a pushed stream between calls;
// it can be rebuilt from the mailbox and the store.
type inStream struct {
	next   int
	acked  time.Time
	posted bool
}

type streamKey struct {
	from  ID
	nonce Nonce
}

type streamTable struct {
	mu  sync.Mutex
	out map[Nonce]*outStream
	in  map[streamKey]*inStream
}

func (t *streamTable) get(n Nonce) *outStream {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.out[n]
}

func (t *streamTable) active() []*outStream {
	t.mu.Lock()
	defer t.mu.Unlock()
	var out []*outStream
	for _, s := range t.out {
		out = append(out, s)
	}
	return out
}

// startStream begins sending o to the identity of to as a stream under
// nonce, from the chunk the request asks for.
func (s *Server) startStream(ctx context.Context, mb Mailbox, o *Object, to Record, n Nonce, expires time.Time, req *body, reply bool) error {
	lim := s.Stream
	if o.Size() > lim.maxBytes() {
		return fmt.Errorf("%w: %d bytes, a stream carries at most %d", ErrTooLarge, o.Size(), lim.maxBytes())
	}
	if to.BoxKey == nil {
		return ErrNoBoxKey
	}
	t := &s.streams
	t.mu.Lock()
	if t.out == nil {
		t.out = map[Nonce]*outStream{}
	}
	if _, dup := t.out[n]; dup {
		t.mu.Unlock()
		return nil // the same request, listed again
	}
	live := 0
	for _, x := range t.out {
		if !x.done && x.err == nil {
			live++
		}
	}
	if live >= lim.maxStreams() {
		t.mu.Unlock()
		return ErrBusy
	}
	cs := req.ChunkSize
	if cs <= 0 || cs > MaxRelayBytes {
		cs = MaxRelayBytes
	}
	win := lim.window()
	if req.Window > 0 && req.Window < win {
		win = req.Window
	}
	kind := KindChunk
	if reply {
		kind = KindResponse
	}
	st := &outStream{to: to, nonce: n, kind: kind, name: req.Name, o: o, jur: req.Jurisdictions, window: win, expires: expires, moved: time.Now()}
	t.out[n] = st
	t.mu.Unlock()

	st.mu.Lock()
	defer st.mu.Unlock()
	m, err := o.Manifest(cs)
	if err != nil {
		st.err = err
		return err
	}
	st.m = m
	st.acked = max(0, min(req.Next, len(m.Chunks)))
	st.posted = st.acked
	if err := s.postPages(ctx, mb, st); err != nil {
		st.err = err
		return err
	}
	return s.postWindow(ctx, mb, st)
}

// postPages posts the manifest of a stream, in pages.
func (s *Server) postPages(ctx context.Context, mb Mailbox, st *outStream) error {
	m := st.m
	pages := max(1, (len(m.Chunks)+chunksPerPage-1)/chunksPerPage)
	for p := range pages {
		b := &body{Name: st.name, Digest: m.Digest, Size: m.Size, Parts: len(m.Chunks), streamBody: streamBody{
			ChunkSize: m.ChunkSize, Chunks: m.Chunks[p*chunksPerPage : min(len(m.Chunks), (p+1)*chunksPerPage)],
			Page: p, Pages: pages, Root: m.Root, Jurisdictions: st.jur}}
		msg, err := newMessage(s.Key, st.kind, st.to, st.nonce, st.expires, b)
		if err != nil {
			return err
		}
		if err := mb.Post(ctx, msg); err != nil {
			return fmt.Errorf("identity: stream %s manifest page %d/%d: %w", st.name, p+1, pages, err)
		}
	}
	return nil
}

// postWindow posts the chunks of the window not posted yet.
func (s *Server) postWindow(ctx context.Context, mb Mailbox, st *outStream) error {
	m := st.m
	var buf []byte
	for st.posted < len(m.Chunks) && st.posted < st.acked+st.window {
		i := st.posted
		n := m.ChunkLen(i)
		if int64(cap(buf)) < n {
			buf = make([]byte, n)
		}
		b := buf[:n]
		if err := st.o.readAt(b, int64(i)*m.ChunkSize); err != nil {
			return fmt.Errorf("identity: stream %s chunk %d: %w", st.name, i, err)
		}
		if cas.HashChunk(b) != m.Chunks[i] {
			// The holder's own bytes changed or rotted: never send them.
			return fmt.Errorf("%w: chunk %d of %s no longer matches its manifest", ErrDigestMismatch, i, m.Digest)
		}
		msg, err := newMessage(s.Key, st.kind, st.to, st.nonce, st.expires,
			&body{Name: st.name, Digest: m.Digest, Part: i, Parts: len(m.Chunks), Data: b, streamBody: streamBody{Chunk: true}})
		if err != nil {
			return err
		}
		if err := mb.Post(ctx, msg); err != nil {
			return fmt.Errorf("identity: stream %s chunk %d: %w", st.name, i, err)
		}
		st.posted++
	}
	return nil
}

// PumpStreams advances the streams this server sends: it reads their
// progress, posts the chunks the window now allows, posts the window again
// to a receiver that showed no progress for Resend, and forgets streams
// that are done, refused or expired. It returns how many are still being
// sent. An agent calls it with ServeRelay.
func (s *Server) PumpStreams(ctx context.Context, mb Mailbox) (int, error) {
	now := time.Now()
	live := 0
	for _, st := range s.streams.active() {
		if err := s.pump(ctx, mb, st, now); err != nil {
			return live, err
		}
		st.mu.Lock()
		gone := st.done || st.err != nil
		if !gone {
			live++
		}
		// Finished streams are remembered until they expire, for Delivered.
		if gone && now.After(st.expires) {
			s.streams.mu.Lock()
			delete(s.streams.out, st.nonce)
			s.streams.mu.Unlock()
		}
		st.mu.Unlock()
	}
	return live, nil
}

func (s *Server) pump(ctx context.Context, mb Mailbox, st *outStream, now time.Time) error {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.done || st.err != nil || st.m == nil {
		return nil
	}
	if !now.Before(st.expires) {
		st.err = fmt.Errorf("identity: stream %s to %s expired at chunk %d of %d", st.name, st.to.ID.Short(), st.acked, len(st.m.Chunks))
		return nil
	}
	acks, err := mb.List(ctx, Of(s.Key), KindProgress, &st.nonce)
	if err != nil {
		return err
	}
	next := st.acked
	for _, a := range acks {
		b, err := readMessage(s.Key, s.Prekeys, a)
		mb.Delete(ctx, a)
		if err != nil || a.From != st.to.ID || b.Digest != st.m.Digest {
			continue
		}
		switch {
		case b.Error != "":
			st.err = remoteError(b.Error)
			s.logf("identity: stream %s refused by %s: %s", st.name, st.to.ID.Short(), b.Error)
			return nil
		case b.Done:
			st.done, st.acked = true, len(st.m.Chunks)
			return nil
		case b.Next > next && b.Next <= len(st.m.Chunks):
			next = b.Next
		}
	}
	switch {
	case next > st.acked:
		st.acked, st.moved = next, now
		st.posted = max(st.posted, st.acked)
	case now.Sub(st.moved) > s.Stream.resend():
		// Nothing heard: the chunks may have been lost, or the receiver
		// lost its place. Post the window again; duplicates are harmless.
		s.logf("identity: stream %s to %s: no progress since %s, posting chunks from %d again", st.name, st.to.ID.Short(), st.moved.Format(time.RFC3339), st.acked)
		st.posted, st.moved = st.acked, now
		if st.acked == 0 {
			if err := s.postPages(ctx, mb, st); err != nil {
				return err
			}
		}
	}
	if err := s.postWindow(ctx, mb, st); err != nil {
		// Tell the receiver rather than let it wait for chunks that will
		// not come.
		st.err = err
		s.logf("identity: stream %s to %s: %v", st.name, st.to.ID.Short(), err)
		if msg, merr := newMessage(s.Key, st.kind, st.to, st.nonce, st.expires, &body{Name: st.name, Digest: st.m.Digest, Error: err.Error()}); merr == nil {
			mb.Post(ctx, msg)
		}
	}
	return nil
}

// SendStream pushes the named object to the identity to as a stream that
// waits in the mailbox until ttl passes. The receiver keeps it under
// jurisdictions (empty: the object's own). The sender's policy is checked
// first, as for any transfer. The caller then calls PumpStreams, or
// Delivered, until the stream is delivered.
func (s *Server) SendStream(ctx context.Context, mb Mailbox, to ID, name string, ttl time.Duration, jurisdictions []string) (*Bundle, error) {
	if ttl < time.Second {
		return nil, fmt.Errorf("identity: stream ttl %v is under a second", ttl)
	}
	o, rec, _, err := s.authorize(ctx, to, name)
	if err != nil {
		return nil, err
	}
	return s.sendStream(ctx, mb, o, rec, name, ttl, jurisdictions)
}

func (s *Server) sendStream(ctx context.Context, mb Mailbox, o *Object, rec Record, name string, ttl time.Duration, jurisdictions []string) (*Bundle, error) {
	n, err := NewNonce()
	if err != nil {
		return nil, err
	}
	if len(jurisdictions) == 0 {
		jurisdictions = o.Jurisdictions
	}
	exp := time.Unix(time.Now().Add(ttl).Unix(), 0).UTC()
	if err := s.startStream(ctx, mb, o, rec, n, exp, &body{Name: name, streamBody: streamBody{Jurisdictions: jurisdictions}}, false); err != nil {
		return nil, err
	}
	st := s.streams.get(n)
	return &Bundle{To: rec.ID, Nonce: n, Name: name, Digest: st.m.Digest, Parts: len(st.m.Chunks), Expires: exp, stream: true}, nil
}

// streamState reports whether a stream was delivered, or why it failed.
func (s *Server) streamState(n Nonce) (bool, error) {
	st := s.streams.get(n)
	if st == nil {
		return false, fmt.Errorf("identity: no such stream (expired or never sent)")
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.done, st.err
}

// StreamDelivery is an object received as a stream: committed in the
// receiver's chunk store by the time keep sees it.
type StreamDelivery struct {
	From          Record
	Name          string
	Digest        string
	Size          int64
	Jurisdictions []string
}

// ReceiveStreams takes the streams pushed to this server's identity into
// st: it checks every chunk against the manifest, keeps it, deletes its
// message and tells the sender how far it got. A stream whose chunks are
// all kept is committed, under the jurisdictions it came with, handed to
// keep, acknowledged as done, and its manifest pages deleted; it returns
// how many it completed. A stream from an identity no substrate holds, one
// over the size limit, one whose chunks do not match its manifest or whose
// manifest does not make its digest is refused: its messages are deleted
// and the sender is told why. When keep fails the stream stays, committed,
// for the next call, so keep must be idempotent.
func (s *Server) ReceiveStreams(ctx context.Context, mb Mailbox, st *cas.Store, keep func(StreamDelivery) error) (int, error) {
	msgs, err := mb.List(ctx, Of(s.Key), KindChunk, nil)
	if err != nil {
		return 0, err
	}
	type group struct {
		msgs   []*Message
		bodies []*body
	}
	groups := map[streamKey]*group{}
	var order []streamKey
	for _, m := range msgs {
		b, err := readMessage(s.Key, s.Prekeys, m)
		if err != nil {
			s.logf("identity: dropped a stream message claiming %s: %v", m.From.Short(), err)
			mb.Delete(ctx, m)
			continue
		}
		k := streamKey{m.From, m.Nonce}
		g := groups[k]
		if g == nil {
			g = &group{}
			groups[k] = g
			order = append(order, k)
		}
		g.msgs, g.bodies = append(g.msgs, m), append(g.bodies, b)
	}
	done := 0
	for _, k := range order {
		g := groups[k]
		from, err := s.Resolver.Resolve(ctx, k.from)
		if err != nil || from.BoxKey == nil {
			s.logf("identity: dropped a stream from %s: %v", k.from.Short(), errors.Join(err, ErrNoBoxKey))
			deleteAll(ctx, mb, g.msgs)
			continue
		}
		in := &incoming{s: s, mb: mb, st: st, from: from, nonce: k.nonce, limit: s.Stream.maxBytes()}
		for i, b := range g.bodies {
			in.add(ctx, g.msgs[i], b)
		}
		ok, err := in.finish(ctx, keep)
		if err != nil {
			return done, err
		}
		if ok {
			done++
		}
	}
	return done, nil
}

func deleteAll(ctx context.Context, mb Mailbox, ms []*Message) {
	for _, m := range ms {
		mb.Delete(ctx, m)
	}
}

// incoming is one call's work on one stream: the receiver's side, shared
// by pushed streams and the answers to a move.
type incoming struct {
	s     *Server // nil for a client's move
	key   ed25519.PrivateKey
	mb    Mailbox
	st    *cas.Store
	from  Record
	nonce Nonce
	limit int64
	// want is the digest asked for (moves); cs the chunk size asked for.
	want string
	cs   int64

	m             *cas.Manifest
	head          *body
	pages         map[int]*body
	heads         []*Message
	pending       []*Message // chunks that came before the manifest
	pendingBodies []*body
	jur           []string
	name          string
	fetched       int
	refused       error // the stream is bad; tell the sender and drop it
	expires       time.Time
	seen          bool // a message was processed in this call
}

func (in *incoming) priv() ed25519.PrivateKey {
	if in.s != nil {
		return in.s.Key
	}
	return in.key
}

// add takes one message of the stream.
func (in *incoming) add(ctx context.Context, m *Message, b *body) {
	if in.refused != nil {
		in.mb.Delete(ctx, m)
		return
	}
	if in.expires.IsZero() || m.Expires.Before(in.expires) {
		in.expires = m.Expires
	}
	switch {
	case b.Error != "":
		in.refused = remoteError(b.Error)
		in.mb.Delete(ctx, m)
	case b.Pages > 0:
		if in.m != nil && in.s == nil {
			// A client keeps the manifest it assembled; the pages are done.
			in.mb.Delete(ctx, m)
			return
		}
		in.heads = append(in.heads, m)
		if in.m != nil {
			return
		}
		if in.pages == nil {
			in.pages = map[int]*body{}
		}
		if b.Page < 0 || b.Page >= b.Pages || (in.head != nil && (b.Pages != in.head.Pages || b.Digest != in.head.Digest || b.Root != in.head.Root || b.ChunkSize != in.head.ChunkSize || b.Size != in.head.Size)) {
			in.refused = fmt.Errorf("%w: inconsistent manifest pages", ErrDigestMismatch)
			return
		}
		if in.head == nil {
			in.head = b
		}
		in.pages[b.Page] = b
		if len(in.pages) == in.head.Pages {
			in.assemble()
		}
	case b.Chunk:
		if in.m == nil {
			in.pending = append(in.pending, m)
			in.pendingBodies = append(in.pendingBodies, b)
			return
		}
		in.chunk(ctx, m, b)
	default:
		in.mb.Delete(ctx, m)
	}
}

// assemble makes the manifest of the pages and checks it.
func (in *incoming) assemble() {
	h := in.head
	m := &cas.Manifest{Digest: h.Digest, Size: h.Size, ChunkSize: h.ChunkSize, Root: h.Root, Chunks: []string{}}
	for p := range h.Pages {
		m.Chunks = append(m.Chunks, in.pages[p].Chunks...)
	}
	switch err := m.Check(); {
	case err != nil:
		in.refused = fmt.Errorf("%w: %v", ErrDigestMismatch, err)
	case in.want != "" && (m.Digest != in.want || m.ChunkSize != in.cs):
		in.refused = fmt.Errorf("%w: asked for %s in chunks of %d, the stream is %s in chunks of %d", ErrDigestMismatch, in.want, in.cs, m.Digest, m.ChunkSize)
	case m.Size > in.limit:
		in.refused = fmt.Errorf("%w: %d bytes, this receiver takes at most %d", ErrTooLarge, m.Size, in.limit)
	default:
		in.m, in.jur, in.name = m, h.Jurisdictions, h.Name
	}
}

// chunk keeps one chunk after checking it against the manifest.
func (in *incoming) chunk(ctx context.Context, m *Message, b *body) {
	if b.Part < 0 || b.Part >= len(in.m.Chunks) || cas.HashChunk(b.Data) != in.m.Chunks[b.Part] {
		in.refused = fmt.Errorf("%w: chunk %d of %s does not match the manifest", ErrDigestMismatch, b.Part, in.m.Digest)
		in.mb.Delete(ctx, m)
		return
	}
	if err := in.st.PutChunk(in.m.Chunks[b.Part], b.Data); err != nil {
		return // the disk failed; the message stays for the next call
	}
	in.mb.Delete(ctx, m)
	in.fetched++
	in.seen = true
}

// next is the first chunk of the manifest the store does not keep.
func (in *incoming) next(from int) int {
	i := from
	for i < len(in.m.Chunks) && in.st.HasChunk(in.m.Chunks[i]) {
		i++
	}
	return i
}

// progress tells the sender how far the receiver is.
//
// A progress report that only says how far the receiver is expires after
// ProgressTTL, not with the stream: a live sender reads it within seconds,
// and the reports a receiver keeps posting to a sender that went away (one
// that comes back has forgotten the stream, and is asked again under
// another nonce) would otherwise wait in the mailbox, unread by anyone,
// until the whole stream expired. The final report, done or refused, keeps
// the stream's expiry.
func (in *incoming) progress(ctx context.Context, b *body) error {
	if in.m != nil {
		b.Digest = in.m.Digest
	} else if in.head != nil {
		b.Digest = in.head.Digest
	}
	exp := in.expires
	if !b.Done && b.Error == "" {
		if t := time.Now().Add(ProgressTTL); t.Before(exp) {
			exp = t
		}
	}
	msg, err := newMessage(in.priv(), KindProgress, in.from, in.nonce, exp, b)
	if err != nil {
		return err
	}
	return in.mb.Post(ctx, msg)
}

// finish ends one call on a pushed stream: refuses it, completes it, or
// reports progress.
func (in *incoming) finish(ctx context.Context, keep func(StreamDelivery) error) (bool, error) {
	key := streamKey{in.from.ID, in.nonce}
	t := &in.s.streams
	t.mu.Lock()
	if t.in == nil {
		t.in = map[streamKey]*inStream{}
	}
	state := t.in[key]
	if state == nil {
		state = &inStream{}
		t.in[key] = state
	}
	t.mu.Unlock()
	forget := func() {
		t.mu.Lock()
		delete(t.in, key)
		t.mu.Unlock()
	}
	if in.m != nil && in.refused == nil {
		for i, m := range in.pending {
			in.chunk(ctx, m, in.pendingBodies[i])
		}
	}
	if in.refused != nil {
		in.s.logf("identity: refused a stream from %s: %v", in.from.ID.Short(), in.refused)
		deleteAll(ctx, in.mb, in.heads)
		deleteAll(ctx, in.mb, in.pending)
		forget()
		return false, in.progress(ctx, &body{Name: in.name, Error: in.refused.Error()})
	}
	if in.m == nil {
		return false, nil // the manifest is on its way
	}
	state.next = in.next(state.next)
	if state.next == len(in.m.Chunks) {
		if err := commit(in.st, in.m, in.jur); err != nil {
			in.refused = err
			in.s.logf("identity: refused a stream from %s: %v", in.from.ID.Short(), err)
			deleteAll(ctx, in.mb, in.heads)
			forget()
			return false, in.progress(ctx, &body{Name: in.name, Error: err.Error()})
		}
		d := StreamDelivery{From: in.from, Name: in.name, Digest: in.m.Digest, Size: in.m.Size, Jurisdictions: in.jur}
		if err := keep(d); err != nil {
			in.s.logf("identity: keeping stream %s from %s: %v (will retry)", in.name, in.from.ID.Short(), err)
			return false, nil
		}
		if err := in.progress(ctx, &body{Name: in.name, streamBody: streamBody{Next: state.next, Done: true}}); err != nil {
			return false, err
		}
		deleteAll(ctx, in.mb, in.heads)
		forget()
		return true, nil
	}
	if in.seen || !state.posted || time.Since(state.acked) > in.s.Stream.resend()/3 {
		if err := in.progress(ctx, &body{Name: in.name, streamBody: streamBody{Next: state.next}}); err != nil {
			return false, err
		}
		state.posted, state.acked = true, time.Now()
	}
	return false, nil
}

// streamInto asks the holder for the content as a stream through the
// mailbox and keeps it in st. A stream that stalls, expires or whose holder
// went away is asked again from the first chunk still missing.
func (c *Client) streamInto(ctx context.Context, mv *Moved, rec Record, digest string, st *cas.Store, jurisdictions []string) (*Moved, error) {
	if rec.BoxKey == nil {
		return nil, fmt.Errorf("identity: %s: %w", rec.ID.Short(), ErrNoBoxKey)
	}
	cs := min(c.moveChunk(), MaxRelayBytes)
	var m *cas.Manifest
	var last error
	for attempt := 0; attempt < c.Attempts; attempt++ {
		if attempt > 0 {
			mv.Retries++
			mv.Failures = append(mv.Failures, last)
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(c.Backoff):
			}
			if r, err := c.Resolver.Resolve(ctx, rec.ID); err == nil {
				mv.Resolutions++
				rec = r
			}
		}
		next := 0
		if m != nil {
			next = (&incoming{st: st, m: m}).next(0)
		}
		got, err := c.streamOnce(ctx, mv, rec, digest, st, cs, next, jurisdictions)
		if got != nil {
			m = got
		}
		if err == nil {
			mv.Via = v1.TransportRelay
			return mv, nil
		}
		var p permanent
		if errors.As(err, &p) {
			return nil, p.error
		}
		last = err
	}
	return nil, fmt.Errorf("identity: stream %s from %s: %w", digest, rec.ID.Short(), last)
}

// streamOnce asks for one stream and follows it until it completes, is
// refused, or stalls for RelayWait. It returns the manifest when it got
// one, so that the next attempt starts after the chunks kept.
func (c *Client) streamOnce(ctx context.Context, mv *Moved, rec Record, digest string, st *cas.Store, cs int64, next int, jurisdictions []string) (*cas.Manifest, error) {
	n, err := NewNonce()
	if err != nil {
		return nil, permanent{err}
	}
	exp := time.Now().Add(c.StreamTTL)
	req, err := newMessage(c.Key, KindRequest, rec, n, exp, &body{Name: digest, streamBody: streamBody{Stream: true, ChunkSize: cs, Next: next}})
	if err != nil {
		return nil, permanent{err}
	}
	if err := c.Relay.Post(ctx, req); err != nil {
		return nil, err
	}
	self := Of(c.Key)
	in := &incoming{key: c.Key, mb: c.Relay, st: st, from: rec, nonce: n, limit: 1 << 62, want: digest, cs: cs, expires: time.Unix(exp.Unix(), 0).UTC()}
	defer func() {
		// Whatever is left of this stream is of no use to anyone.
		if rest, err := c.Relay.List(context.Background(), self, KindResponse, &n); err == nil {
			deleteAll(context.Background(), c.Relay, rest)
		}
	}()
	lastSeen, lastNext, acked := time.Now(), -1, time.Time{}
	for {
		if err := ctx.Err(); err != nil {
			return in.m, err
		}
		msgs, err := c.Relay.List(ctx, self, KindResponse, &n)
		if err != nil {
			return in.m, err
		}
		in.seen = false
		for _, msg := range msgs {
			b, err := readMessage(c.Key, c.Prekeys, msg)
			if err != nil || msg.From != rec.ID {
				// Anyone can post to the mailbox; only the holder's own
				// messages under this nonce count.
				c.Relay.Delete(ctx, msg)
				continue
			}
			in.add(ctx, msg, b)
			in.seen = true
		}
		if in.m != nil && len(in.heads) > 0 {
			deleteAll(ctx, c.Relay, in.heads)
			in.heads = nil
		}
		if in.m != nil && in.refused == nil && len(in.pending) > 0 {
			for i, msg := range in.pending {
				in.chunk(ctx, msg, in.pendingBodies[i])
			}
			in.pending, in.pendingBodies = nil, nil
		}
		if in.refused != nil {
			deleteAll(ctx, c.Relay, in.heads)
			if errors.Is(in.refused, ErrDigestMismatch) || errors.Is(in.refused, ErrRefused) || errors.Is(in.refused, ErrNoObject) || errors.Is(in.refused, ErrTooLarge) {
				return in.m, permanent{in.refused}
			}
			return in.m, in.refused
		}
		if in.seen {
			lastSeen = time.Now()
		}
		if in.m != nil {
			if mv.Chunks == 0 {
				mv.Chunks, mv.Bytes = len(in.m.Chunks), in.m.Size
				mv.Resumed = len(in.m.Chunks) - len(st.Missing(in.m))
			}
			mv.Fetched += in.fetched
			if in.fetched > 0 && c.OnChunk != nil {
				c.OnChunk(int64(mv.Resumed+mv.Fetched), int64(mv.Chunks))
			}
			in.fetched = 0
			nx := in.next(max(lastNext, 0))
			if nx == len(in.m.Chunks) {
				if err := commit(st, in.m, jurisdictions); err != nil {
					in.progress(ctx, &body{Name: digest, Error: err.Error()})
					return in.m, permanent{err}
				}
				in.progress(ctx, &body{Name: digest, streamBody: streamBody{Next: nx, Done: true}})
				deleteAll(ctx, c.Relay, in.heads)
				return in.m, nil
			}
			if nx != lastNext || time.Since(acked) > c.RelayWait/3 {
				if err := in.progress(ctx, &body{Name: digest, streamBody: streamBody{Next: nx}}); err != nil {
					return in.m, err
				}
				lastNext, acked = nx, time.Now()
			}
		}
		if time.Since(lastSeen) > c.RelayWait {
			return in.m, fmt.Errorf("identity: the stream of %s from %s stalled", digest, rec.ID.Short())
		}
		select {
		case <-ctx.Done():
			return in.m, ctx.Err()
		case <-time.After(c.RelayPoll):
		}
	}
}
