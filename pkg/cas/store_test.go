package cas

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"math/rand/v2"
	"os"
	"runtime"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// stream is size pseudo-random bytes generated on the fly: an object that
// is never in memory whole.
func stream(seed uint64, size int64) io.Reader {
	var s [32]byte
	s[0] = byte(seed)
	return io.LimitReader(rand.NewChaCha8(s), size)
}

func digestOf(t *testing.T, r io.Reader) string {
	t.Helper()
	h := sha256.New()
	if _, err := io.Copy(h, r); err != nil {
		t.Fatal(err)
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil))
}

// heapPeak runs fn and returns the largest growth of the live heap seen
// while it ran, sampled every millisecond.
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

func TestPutOpenRoundTrip(t *testing.T) {
	for _, size := range []int64{0, 1, 4096, 4097, 3*4096 + 5} {
		s := &Store{Dir: t.TempDir(), ChunkSize: 4096}
		data := make([]byte, size)
		stream(uint64(size), size).Read(data)
		m, err := s.Put(bytes.NewReader(data), []string{"EU"})
		if err != nil {
			t.Fatal(err)
		}
		if m.Digest != digestOf(t, bytes.NewReader(data)) || m.Size != size || len(m.Chunks) != Count(size, 4096) {
			t.Fatalf("size %d: manifest %+v", size, m)
		}
		if err := m.Check(); err != nil {
			t.Fatal(err)
		}
		r, err := s.Open(m.Digest)
		if err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(io.NewSectionReader(r, 0, r.Size()))
		if err != nil || !bytes.Equal(got, data) {
			t.Fatalf("size %d: read back %d bytes, %v", size, len(got), err)
		}
		e, _ := s.Entry(m.Digest)
		if len(e.Jurisdictions) != 1 || e.Jurisdictions[0] != "EU" {
			t.Fatalf("jurisdictions not kept: %+v", e)
		}
	}
}

// An object eight times larger than the memory budget is written, read and
// checked chunk by chunk without ever being held whole.
func TestLargerThanMemory(t *testing.T) {
	const size, budget = 96 << 20, 12 << 20
	s := &Store{Dir: t.TempDir()}
	var m *Manifest
	peak := heapPeak(func() {
		var err error
		if m, err = s.Put(stream(7, size), nil); err != nil {
			t.Fatal(err)
		}
		r, err := s.Open(m.Digest)
		if err != nil {
			t.Fatal(err)
		}
		if got := digestOf(t, io.NewSectionReader(r, 0, r.Size())); got != m.Digest {
			t.Fatalf("read back %s, stored %s", got, m.Digest)
		}
		if err := s.Commit(m, nil); err != nil {
			t.Fatal(err)
		}
	})
	if want := digestOf(t, stream(7, size)); m.Digest != want {
		t.Fatalf("digest %s, want %s", m.Digest, want)
	}
	t.Logf("%d MiB object, live heap grew by at most %.1f MiB", size>>20, float64(peak)/(1<<20))
	if peak > budget {
		t.Fatalf("heap grew by %d bytes for a %d-byte object: it was buffered, not streamed (budget %d)", peak, size, budget)
	}
}

// A chunk damaged on disk is detected when it is read, at that chunk; the
// chunks before it still read.
func TestCorruptChunkDetected(t *testing.T) {
	s := &Store{Dir: t.TempDir(), ChunkSize: 1024}
	data := make([]byte, 5000)
	stream(1, 5000).Read(data)
	m, err := s.Put(bytes.NewReader(data), nil)
	if err != nil {
		t.Fatal(err)
	}
	p := s.chunkPath(m.Chunks[2])
	b, _ := os.ReadFile(p)
	b[10] ^= 1
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}
	r, _ := s.Open(m.Digest)
	buf := make([]byte, 1024)
	if _, err := r.ReadAt(buf, 1024); err != nil {
		t.Fatalf("an intact chunk did not read: %v", err)
	}
	if _, err := r.ReadAt(buf, 2048); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("damaged chunk read: %v", err)
	}
	if err := s.Commit(m, nil); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("commit over a damaged chunk: %v", err)
	}
	// Bytes that do not match the hash are never written.
	if err := s.PutChunk(m.Chunks[0], []byte("other")); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("PutChunk accepted wrong bytes: %v", err)
	}
}

// A manifest is committed only when every chunk is there and they make the
// digest; a manifest altered in any field does not check.
func TestCommitChecks(t *testing.T) {
	src := &Store{Dir: t.TempDir(), ChunkSize: 1000}
	data := make([]byte, 3500)
	stream(2, 3500).Read(data)
	m, _ := src.Put(bytes.NewReader(data), nil)

	dst := &Store{Dir: t.TempDir()}
	for i := 0; i < 3; i++ {
		b := data[i*1000 : (i+1)*1000]
		if err := dst.PutChunk(m.Chunks[i], b); err != nil {
			t.Fatal(err)
		}
	}
	if miss := dst.Missing(m); len(miss) != 1 || miss[0] != 3 {
		t.Fatalf("missing %v", miss)
	}
	if err := dst.Commit(m, nil); !errors.Is(err, ErrIncomplete) {
		t.Fatalf("committed with a chunk missing: %v", err)
	}
	dst.PutChunk(m.Chunks[3], data[3000:])
	if err := dst.Commit(m, nil); err != nil {
		t.Fatal(err)
	}
	if !dst.Has(m.Digest) {
		t.Fatal("not committed")
	}

	// Chunks that match their hashes but not the digest: a manifest
	// describing other content under the digest.
	lie := *m
	lie.Digest = "sha256:" + hex.EncodeToString(make([]byte, 32))
	if err := (&Store{Dir: dst.Dir}).Commit(&lie, nil); !errors.Is(err, ErrDigestMismatch) {
		t.Fatalf("lying manifest: %v", err)
	}
	swapped := *m
	swapped.Chunks = append([]string{}, m.Chunks...)
	swapped.Chunks[0], swapped.Chunks[1] = swapped.Chunks[1], swapped.Chunks[0]
	if err := swapped.Check(); !errors.Is(err, ErrBadManifest) {
		t.Fatalf("reordered chunks pass the root: %v", err)
	}
	short := *m
	short.Size = 2500
	if err := short.Check(); !errors.Is(err, ErrBadManifest) {
		t.Fatalf("wrong size passes: %v", err)
	}
	big := *m
	big.ChunkSize = MaxChunkSize + 1
	if err := big.Check(); !errors.Is(err, ErrBadManifest) {
		t.Fatalf("chunk size over the bound passes: %v", err)
	}
}

func TestNamesListPrune(t *testing.T) {
	s := &Store{Dir: t.TempDir(), ChunkSize: 100}
	m1, _ := s.Put(bytes.NewReader(bytes.Repeat([]byte("a"), 250)), nil)
	time.Sleep(10 * time.Millisecond)
	m2, _ := s.Put(bytes.NewReader([]byte("b")), nil)
	if err := s.Name("first", m1.Digest); err != nil {
		t.Fatal(err)
	}
	if d, err := s.Lookup("first"); err != nil || d != m1.Digest {
		t.Fatalf("lookup %s %v", d, err)
	}
	if _, err := s.Lookup("../x"); err == nil {
		t.Fatal("a path was looked up")
	}
	if l, _ := s.List(); len(l) != 2 || l[0] != m2.Digest {
		t.Fatalf("list %v", l)
	}
	// An orphan chunk, as left by a transfer given up.
	orphan := []byte("orphan")
	s.PutChunk(HashChunk(orphan), orphan)
	if n, _ := s.Prune(time.Hour); n != 0 {
		t.Fatal("a fresh chunk was pruned")
	}
	if n, _ := s.Prune(-time.Second); n != 1 {
		t.Fatalf("pruned %d", n)
	}
	if s.HasChunk(HashChunk(orphan)) || !s.HasChunk(m1.Chunks[0]) {
		t.Fatal("pruned the wrong chunk")
	}
}
