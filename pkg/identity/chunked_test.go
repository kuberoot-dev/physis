package identity

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"errors"
	"io"
	"math/rand/v2"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	v1 "github.com/kuberoot-dev/physis/api/v1alpha1"
	"github.com/kuberoot-dev/physis/pkg/cas"
)

// generated is size pseudo-random bytes made on the fly, never held whole.
func generated(seed byte, size int64) io.Reader {
	var s [32]byte
	s[0] = seed
	return io.LimitReader(rand.NewChaCha8(s), size)
}

// heapPeak runs fn and returns the largest growth of the live heap seen
// while it ran.
func heapPeak(fn func()) uint64 {
	old := debug.SetGCPercent(10)
	defer debug.SetGCPercent(old)
	runtime.GC()
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	base := ms.HeapAlloc
	var peak atomic.Uint64
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		var m runtime.MemStats
		for {
			runtime.ReadMemStats(&m)
			if m.HeapAlloc > base && m.HeapAlloc-base > peak.Load() {
				peak.Store(m.HeapAlloc - base)
			}
			select {
			case <-stop:
				return
			case <-time.After(time.Millisecond):
			}
		}
	}()
	fn()
	close(stop)
	wg.Wait()
	return peak.Load()
}

// holder is an in-process substrate whose store is a LocalStore: plain
// files and a chunk store.
type holder struct {
	key   ed25519.PrivateKey
	rec   Record
	store LocalStore
	srv   *Server
	ln    *Listener
}

func newHolder(t *testing.T, d *dir, name, zone, jur string, direct, relay bool, store Store) *holder {
	t.Helper()
	h := &holder{key: newKey(t)}
	tmp := t.TempDir()
	h.store = LocalStore{Files: DirStore{Dir: filepath.Join(tmp, "files")}, CAS: &cas.Store{Dir: filepath.Join(tmp, "cas")}}
	os.MkdirAll(h.store.Files.Dir, 0o700)
	if store == nil {
		store = h.store
	}
	h.rec = Record{ID: Of(h.key), Substrate: name, Zone: zone, Jurisdiction: jur, BoxKey: BoxKeyOf(h.key).PublicKey()}
	h.srv = &Server{Key: h.key, Zone: zone, Store: store, Resolver: &Resolver{Dir: d}, Logf: t.Logf}
	if direct {
		ln, err := h.srv.Start("127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { ln.Close() })
		h.ln = ln
		h.rec.Endpoints = append(h.rec.Endpoints, v1.Endpoint{Transport: v1.TransportHTTPS, Address: ln.Addr()})
	}
	if relay {
		h.rec.Endpoints = append(h.rec.Endpoints, v1.Endpoint{Transport: v1.TransportRelay})
	}
	d.set(h.rec)
	return h
}

func (h *holder) client(d *dir, mb Mailbox) *Client {
	return &Client{Key: h.key, Resolver: &Resolver{Dir: d}, Relay: mb, Backoff: time.Millisecond, RelayPoll: time.Millisecond, RelayWait: 2 * time.Second}
}

// A dataset six times larger than the memory budget moves between two
// identities over the direct channel, chunk by chunk, from one chunk store
// into another, and is committed under its digest.
func TestFetchIntoLargerThanMemory(t *testing.T) {
	const size, budget = 64 << 20, 10 << 20
	d := newDir()
	src := newHolder(t, d, "b", "DE", "EU", true, false, nil)
	m, err := src.store.CAS.Put(generated(3, size), []string{"EU"})
	if err != nil {
		t.Fatal(err)
	}
	dst := newHolder(t, d, "a", "DE", "EU", false, false, nil)
	var mv *Moved
	peak := heapPeak(func() {
		if mv, err = dst.client(d, nil).FetchInto(context.Background(), src.rec.ID, m.Digest, dst.store.CAS, []string{"EU"}); err != nil {
			t.Fatal(err)
		}
	})
	t.Logf("%d MiB moved in %d chunks, live heap grew by at most %.1f MiB", size>>20, mv.Chunks, float64(peak)/(1<<20))
	if peak > budget {
		t.Fatalf("heap grew by %d bytes moving %d: the object was buffered (budget %d)", peak, size, budget)
	}
	if mv.Bytes != size || mv.Fetched != mv.Chunks || mv.Via != v1.TransportHTTPS {
		t.Fatalf("moved %+v", mv)
	}
	e, err := dst.store.CAS.Entry(m.Digest)
	if err != nil || e.Jurisdictions[0] != "EU" {
		t.Fatalf("not committed: %v %+v", err, e)
	}
	// What the receiver now serves is the same content.
	o, err := dst.store.Get(m.Digest)
	if err != nil || o.Digest() != m.Digest || o.Size() != size {
		t.Fatalf("not served: %v", err)
	}
}

// A transfer broken after some chunks resumes from the chunks kept, with
// the same holder or with another holder of the same content.
func TestFetchIntoResumes(t *testing.T) {
	d := newDir()
	data := randomBytes(t, 10*cas.DefaultChunkSize+123)
	b := newHolder(t, d, "b", "DE", "EU", true, false, nil)
	c := newHolder(t, d, "c", "FR", "EU", true, false, nil)
	// b keeps it as a plain file, c in its chunk store: the adapter and
	// the store serve the same manifest.
	os.WriteFile(filepath.Join(b.store.Files.Dir, "dataset"), data, 0o600)
	m, _ := c.store.CAS.Put(bytes.NewReader(data), nil)
	a := newHolder(t, d, "a", "DE", "EU", false, false, nil)

	ctx, cancel := context.WithCancel(context.Background())
	cl := a.client(d, nil)
	cl.OnChunk = func(done, total int64) {
		if done == 4 {
			cancel() // the receiver goes away after four chunks
		}
	}
	if _, err := cl.FetchInto(ctx, b.rec.ID, m.Digest, a.store.CAS, nil); err == nil {
		t.Fatal("the broken transfer succeeded")
	}
	if a.store.CAS.Has(m.Digest) {
		t.Fatal("committed half an object")
	}
	if got := len(m.Chunks) - len(a.store.CAS.Missing(m)); got != 4 {
		t.Fatalf("%d chunks kept before the break", got)
	}
	// b goes away for good; the receiver resumes from c.
	b.ln.Close()
	cl.OnChunk = func(done, total int64) {
		if done == 7 {
			c.ln.Close() // and c drops the connection too, then comes back
			c.ln, _ = c.srv.Start("127.0.0.1:0")
			c.rec.Endpoints = []v1.Endpoint{{Transport: v1.TransportHTTPS, Address: c.ln.Addr()}}
			d.set(c.rec)
		}
	}
	t.Cleanup(func() { c.ln.Close() })
	mv, err := cl.FetchInto(context.Background(), c.rec.ID, m.Digest, a.store.CAS, nil)
	if err != nil {
		t.Fatal(err)
	}
	if mv.Resumed != 4 || mv.Fetched != len(m.Chunks)-4 || mv.Retries < 1 {
		t.Fatalf("resume: %+v", mv)
	}
	r, _ := a.store.CAS.Open(m.Digest)
	got, _ := io.ReadAll(io.NewSectionReader(r, 0, r.Size()))
	if !bytes.Equal(got, data) {
		t.Fatal("resumed object differs")
	}
}

// tampered serves the manifest of good but the bytes of bad: a holder
// whose data rotted after it described it, or a liar.
type tampered struct {
	good, bad []byte
}

func (x tampered) ReadAt(p []byte, off int64) (int, error) {
	return bytes.NewReader(x.bad).ReadAt(p, off)
}
func (x tampered) Size() int64    { return int64(len(x.good)) }
func (x tampered) Digest() string { return Digest(x.good) }
func (x tampered) Manifest(cs int64) (*cas.Manifest, error) {
	return cas.ManifestOf(bytes.NewReader(x.good), cs)
}

// One damaged chunk is detected at that chunk: the chunks before it are
// kept, the damaged one is not, nothing is committed, and the error is
// ErrDigestMismatch, on the direct channel and through the mailbox alike.
func TestCorruptedChunkDetected(t *testing.T) {
	good := randomBytes(t, 6*cas.DefaultChunkSize)
	bad := append([]byte{}, good...)
	bad[3*cas.DefaultChunkSize+17] ^= 0x40
	for _, relay := range []bool{false, true} {
		d := newDir()
		mb := &MemMailbox{}
		store := &MemStore{}
		store.Put(Digest(good), &Object{Content: tampered{good, bad}})
		h := newHolder(t, d, "b", "DE", "EU", !relay, relay, store)
		a := newHolder(t, d, "a", "DE", "EU", false, false, nil)
		stop := serveLoop(h.srv, mb)
		_, err := a.client(d, mb).FetchInto(context.Background(), h.rec.ID, Digest(good), a.store.CAS, nil)
		stop()
		if !errors.Is(err, ErrDigestMismatch) {
			t.Fatalf("relay %v: %v", relay, err)
		}
		m, _ := cas.ManifestOf(bytes.NewReader(good), cas.DefaultChunkSize)
		if relay {
			// The holder checks its own chunks before posting them and
			// refuses to send a rotten one.
			if a.store.CAS.HasChunk(m.Chunks[3]) {
				t.Fatal("a damaged chunk was kept")
			}
		} else if miss := a.store.CAS.Missing(m); len(miss) != 3 || miss[0] != 3 {
			t.Fatalf("relay %v: missing %v", relay, miss)
		}
		if a.store.CAS.Has(Digest(good)) {
			t.Fatal("committed")
		}
	}

	// A manifest that names the digest but describes other content: every
	// chunk matches it, the whole does not.
	d := newDir()
	store := &MemStore{}
	other := randomBytes(t, len(good))
	store.Put(Digest(good), &Object{Content: liar{good, other}})
	h := newHolder(t, d, "b", "DE", "EU", true, false, store)
	a := newHolder(t, d, "a", "DE", "EU", false, false, nil)
	if _, err := a.client(d, nil).FetchInto(context.Background(), h.rec.ID, Digest(good), a.store.CAS, nil); !errors.Is(err, ErrDigestMismatch) {
		t.Fatalf("lying manifest: %v", err)
	}
	if a.store.CAS.Has(Digest(good)) {
		t.Fatal("committed other content under the digest")
	}
}

// liar announces good's digest but describes and serves other.
type liar struct{ good, other []byte }

func (x liar) ReadAt(p []byte, off int64) (int, error) {
	return bytes.NewReader(x.other).ReadAt(p, off)
}
func (x liar) Size() int64    { return int64(len(x.other)) }
func (x liar) Digest() string { return Digest(x.good) }
func (x liar) Manifest(cs int64) (*cas.Manifest, error) {
	m, err := cas.ManifestOf(bytes.NewReader(x.other), cs)
	if err == nil {
		m.Digest = Digest(x.good)
	}
	return m, err
}

// serveLoop runs a holder's mailbox side, as the agent's loop does, until
// stopped.
func serveLoop(s *Server, mb Mailbox) (stop func()) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		for ctx.Err() == nil {
			s.ServeRelay(ctx, mb)
			s.PumpStreams(ctx, mb)
			time.Sleep(time.Millisecond)
		}
	}()
	return func() { cancel(); <-done }
}

// A holder reachable only through the mailbox moves a dataset far larger
// than one message (and than a bundle) as a stream; the mailbox never
// holds more than the window of chunks, and is empty afterwards.
func TestStreamMoveThroughMailbox(t *testing.T) {
	d := newDir()
	mb := &MemMailbox{}
	h := newHolder(t, d, "b", "DE", "EU", false, true, nil)
	h.srv.Stream = StreamLimits{Window: 3}
	const size = 20<<20 + 5
	m, _ := h.store.CAS.Put(generated(9, size), []string{"EU"})
	a := newHolder(t, d, "a", "FR", "EU", false, false, nil)

	var most atomic.Int64
	stopWatch := make(chan struct{})
	go func() {
		for {
			select {
			case <-stopWatch:
				return
			default:
			}
			if n := int64(mb.Len()); n > most.Load() {
				most.Store(n)
			}
			time.Sleep(100 * time.Microsecond)
		}
	}()
	stop := serveLoop(h.srv, mb)
	mv, err := a.client(d, mb).FetchInto(context.Background(), h.rec.ID, m.Digest, a.store.CAS, []string{"EU"})
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(20 * time.Millisecond) // the holder reads the final progress
	stop()
	close(stopWatch)
	if mv.Via != v1.TransportRelay || mv.Bytes != size || mv.Fetched != len(m.Chunks) || !a.store.CAS.Has(m.Digest) {
		t.Fatalf("moved %+v", mv)
	}
	// Window, one manifest page, the request and a progress message or two.
	if most.Load() > 3+1+1+2 {
		t.Fatalf("the mailbox held %d messages at once for a window of 3", most.Load())
	}
	if n := mb.Len(); n != 0 {
		t.Fatalf("%d messages left in the mailbox", n)
	}
	t.Logf("%d chunks through the mailbox, at most %d messages in it at once", mv.Chunks, most.Load())
}

// The holder goes away in the middle of a stream and comes back without
// any memory of it; the receiver asks again from the first chunk missing.
func TestStreamResumesAfterHolderRestart(t *testing.T) {
	d := newDir()
	mb := &MemMailbox{}
	h := newHolder(t, d, "b", "DE", "EU", false, true, nil)
	h.srv.Stream = StreamLimits{Window: 2}
	data := randomBytes(t, 12*cas.DefaultChunkSize)
	m, _ := h.store.CAS.Put(bytes.NewReader(data), nil)
	a := newHolder(t, d, "a", "FR", "EU", false, false, nil)

	stop := serveLoop(h.srv, mb)
	var restarted atomic.Bool
	cl := a.client(d, mb)
	cl.RelayWait = 200 * time.Millisecond
	cl.OnChunk = func(done, total int64) {
		if done >= 5 && !restarted.Load() {
			restarted.Store(true)
			stop()
			// The same identity, a new process: no streams remembered.
			h.srv = &Server{Key: h.key, Zone: "DE", Store: h.store, Resolver: &Resolver{Dir: d}, Logf: t.Logf, Stream: StreamLimits{Window: 2}}
			go func() {
				time.Sleep(50 * time.Millisecond)
				stop = serveLoop(h.srv, mb)
			}()
		}
	}
	mv, err := cl.FetchInto(context.Background(), h.rec.ID, m.Digest, a.store.CAS, nil)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(10 * time.Millisecond)
	stop()
	if !restarted.Load() || mv.Retries < 1 || mv.Fetched != len(m.Chunks) {
		t.Fatalf("resume: %+v", mv)
	}
	r, _ := a.store.CAS.Open(m.Digest)
	got, _ := io.ReadAll(io.NewSectionReader(r, 0, r.Size()))
	if !bytes.Equal(got, data) {
		t.Fatal("resumed object differs")
	}
	t.Logf("resumed after: %v", mv.Failures)
	// The reports posted to the holder while it was away belong to a
	// stream nobody remembers; they must not wait for the stream's expiry.
	mb.Now = func() time.Time { return time.Now().Add(ProgressTTL + 2*time.Second) }
	mb.Sweep()
	if n := mb.Len(); n != 0 {
		t.Fatalf("%d messages left %v after the progress reports expired", n, ProgressTTL)
	}
}

// A pushed stream (SendBundle of an object over the bundle limit) waits
// in the mailbox while its recipient is away, a window at a time, and is
// delivered, committed and acknowledged when it comes back; a recipient
// with a smaller limit refuses it and the sender learns why.
func TestPushStream(t *testing.T) {
	d := newDir()
	mb := &MemMailbox{}
	b := newHolder(t, d, "b", "DE", "EU", false, true, nil)
	b.srv.Stream = StreamLimits{Window: 4}
	size := int64(MaxBundleParts*MaxRelayBytes + 1)
	m, _ := b.store.CAS.Put(generated(5, size), nil)
	b.store.CAS.Name("big", m.Digest)
	a := newHolder(t, d, "a", "FR", "EU", false, true, nil)
	ctx := context.Background()

	bu, err := b.srv.SendBundle(ctx, mb, a.rec.ID, "big", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if !bu.stream || bu.Parts != len(m.Chunks) {
		t.Fatalf("not sent as a stream: %+v", bu)
	}
	// The recipient is away: only the window is in the mailbox.
	for range 3 {
		b.srv.Delivered(ctx, mb, bu)
	}
	if n := mb.Len(); n != 4+1 {
		t.Fatalf("%d messages while the recipient is away", n)
	}
	var got []StreamDelivery
	keep := func(x StreamDelivery) error { got = append(got, x); return nil }
	for i := 0; i < 1000; i++ {
		if _, err := a.srv.ReceiveStreams(ctx, mb, a.store.CAS, keep); err != nil {
			t.Fatal(err)
		}
		ok, err := b.srv.Delivered(ctx, mb, bu)
		if err != nil {
			t.Fatal(err)
		}
		if ok {
			break
		}
	}
	if len(got) != 1 || got[0].Digest != m.Digest || got[0].Name != "big" || !a.store.CAS.Has(m.Digest) {
		t.Fatalf("delivered %+v", got)
	}
	if n := mb.Len(); n != 0 {
		t.Fatalf("%d messages left", n)
	}

	// A recipient that takes less.
	a.srv.Stream.MaxBytes = 1 << 20
	a2 := &cas.Store{Dir: t.TempDir()}
	bu, err = b.srv.SendBundle(ctx, mb, a.rec.ID, "big", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	a.srv.ReceiveStreams(ctx, mb, a2, keep)
	if _, err := b.srv.Delivered(ctx, mb, bu); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("refusal not heard: %v", err)
	}
	if b.srv.Delivered(ctx, mb, bu); mb.Len() != 0 {
		t.Fatalf("%d messages left after the refusal", mb.Len())
	}
}

// Plain files keep being served as before, without being read whole, and
// can be migrated into the chunk store, under their names.
func TestLocalStoreFilesAndMigration(t *testing.T) {
	tmp := t.TempDir()
	s := LocalStore{Files: DirStore{Dir: filepath.Join(tmp, "files"), Jurisdictions: []string{"EU"}}, CAS: &cas.Store{Dir: filepath.Join(tmp, "cas")}}
	os.MkdirAll(s.Files.Dir, 0o700)
	data := randomBytes(t, 3000)
	os.WriteFile(filepath.Join(s.Files.Dir, "G22"), data, 0o600)
	for _, name := range []string{"G22", Digest(data)} {
		o, err := s.Get(name)
		if err != nil || o.Content == nil || o.Digest() != Digest(data) || o.Jurisdictions[0] != "EU" {
			t.Fatalf("%s: %v", name, err)
		}
		if b, _ := o.Bytes(); !bytes.Equal(b, data) {
			t.Fatal("bytes differ")
		}
	}
	if _, err := s.Get("../G22"); err == nil {
		t.Fatal("a path was served")
	}
	if len(s.Holds()) != 0 {
		t.Fatal("plain files are not announced")
	}
	if n, err := s.Migrate(); err != nil || n != 1 {
		t.Fatalf("migrated %d: %v", n, err)
	}
	if h := s.Holds(); len(h) != 1 || h[0] != Digest(data) {
		t.Fatalf("holds %v", h)
	}
	o, _ := s.Get("G22")
	if _, ok := o.Content.(casContent); !ok {
		t.Fatal("the migrated copy is not served")
	}
	// An object received with jurisdictions of its own keeps them,
	// narrowed by the store's; restrictions that do not overlap allow
	// nobody.
	m, _ := s.CAS.Put(bytes.NewReader([]byte("ch data")), []string{"CH"})
	o, _ = s.Get(m.Digest)
	if err := AllowSend(o.Jurisdictions, nil, Record{Zone: "DE"}, Record{Zone: "DE", Jurisdiction: "EU", ID: Of(newKey(t))}); err == nil {
		t.Fatal("data restricted to CH in an EU-only store went to EU")
	}
}
