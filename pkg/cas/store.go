package cas

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// Store keeps chunks and manifests in a directory:
//
//	chunks/<2 hex>/<64 hex>   one file per chunk, named by its hash
//	objects/<64 hex>.json     an Entry: the manifest of a committed object
//	names/<name>              the digest of an object kept under a name
//
// Every file is written to a temporary name and renamed, so a file that
// exists is complete. A chunk file that exists has been checked against
// its name when it was written; it is checked again whenever it is read.
type Store struct {
	Dir string
	// ChunkSize of objects written with Put (default DefaultChunkSize).
	// Objects received from elsewhere keep the chunk size they came with.
	ChunkSize int64
}

// Entry is a committed object: its manifest and what the store knows of
// it.
type Entry struct {
	Manifest
	// Jurisdictions the object may be sent to, as it was received or
	// imported (empty: no restriction of its own).
	Jurisdictions []string  `json:"jurisdictions,omitempty"`
	Added         time.Time `json:"added"`
}

func (s *Store) chunkSize() int64 {
	if s.ChunkSize > 0 {
		return s.ChunkSize
	}
	return DefaultChunkSize
}

func (s *Store) chunkPath(h string) string { return filepath.Join(s.Dir, "chunks", h[:2], h) }

func (s *Store) entryPath(digest string) string {
	return filepath.Join(s.Dir, "objects", strings.TrimPrefix(digest, "sha256:")+".json")
}

// writeFile writes b to p whole or not at all.
func writeFile(p string, b []byte) error {
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(p), ".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), p)
}

// PutChunk keeps one chunk under its hash. Bytes that do not match the
// hash are refused with ErrCorrupt and not written.
func (s *Store) PutChunk(hash string, b []byte) error {
	if !isHex64(hash) {
		return fmt.Errorf("%w: chunk hash %q", ErrBadManifest, hash)
	}
	if HashChunk(b) != hash {
		return fmt.Errorf("%w: %s", ErrCorrupt, hash)
	}
	if s.HasChunk(hash) {
		return nil
	}
	return writeFile(s.chunkPath(hash), b)
}

// HasChunk reports whether the chunk is kept.
func (s *Store) HasChunk(hash string) bool {
	if !isHex64(hash) {
		return false
	}
	_, err := os.Stat(s.chunkPath(hash))
	return err == nil
}

// ReadChunk reads a chunk into buf (grown when too small) and checks it
// against its hash. A chunk damaged on disk is ErrCorrupt.
func (s *Store) ReadChunk(hash string, buf []byte) ([]byte, error) {
	if !isHex64(hash) {
		return nil, fmt.Errorf("%w: chunk hash %q", ErrBadManifest, hash)
	}
	f, err := os.Open(s.chunkPath(hash))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("%w: chunk %s", ErrIncomplete, hash)
		}
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if info.Size() > MaxChunkSize {
		return nil, fmt.Errorf("%w: %s has %d bytes", ErrCorrupt, hash, info.Size())
	}
	n := int(info.Size())
	if cap(buf) < n {
		buf = make([]byte, n)
	}
	buf = buf[:n]
	if _, err := io.ReadFull(f, buf); err != nil {
		return nil, err
	}
	if HashChunk(buf) != hash {
		return nil, fmt.Errorf("%w: %s", ErrCorrupt, hash)
	}
	return buf, nil
}

// Missing returns the indexes of the manifest's chunks the store does not
// keep: what a resumed transfer still has to fetch.
func (s *Store) Missing(m *Manifest) []int {
	var out []int
	for i, h := range m.Chunks {
		if !s.HasChunk(h) {
			out = append(out, i)
		}
	}
	return out
}

// Put reads r to its end, keeps it as chunks and commits it. It holds one
// chunk in memory whatever the size of the object.
func (s *Store) Put(r io.Reader, jurisdictions []string) (*Manifest, error) {
	m, err := chunked(r, s.chunkSize(), s.PutChunk)
	if err != nil {
		return nil, err
	}
	return m, s.commit(m, jurisdictions, false)
}

// Commit makes an object of chunks already kept: it checks the manifest,
// that every chunk is there, and that the chunks, read in order and each
// checked against its hash, make the content the digest names. Only then
// is the object kept. A manifest whose chunks are missing is
// ErrIncomplete; one whose chunks do not make the digest is
// ErrDigestMismatch.
func (s *Store) Commit(m *Manifest, jurisdictions []string) error {
	return s.commit(m, jurisdictions, true)
}

func (s *Store) commit(m *Manifest, jurisdictions []string, verify bool) error {
	if err := m.Check(); err != nil {
		return err
	}
	if verify {
		if miss := s.Missing(m); len(miss) > 0 {
			return fmt.Errorf("%w: %d of %d, first %d", ErrIncomplete, len(miss), len(m.Chunks), miss[0])
		}
		whole := sha256.New()
		var buf []byte
		for _, h := range m.Chunks {
			b, err := s.ReadChunk(h, buf)
			if err != nil {
				return err
			}
			whole.Write(b)
			buf = b
		}
		if got := "sha256:" + hex.EncodeToString(whole.Sum(nil)); got != m.Digest {
			return fmt.Errorf("%w: the chunks make %s, the manifest names %s", ErrDigestMismatch, got, m.Digest)
		}
	}
	if e, err := s.Entry(m.Digest); err == nil && e.ChunkSize == m.ChunkSize && slices.Equal(e.Jurisdictions, jurisdictions) {
		return nil
	}
	b, err := json.Marshal(&Entry{Manifest: *m, Jurisdictions: jurisdictions, Added: time.Now().UTC()})
	if err != nil {
		return err
	}
	return writeFile(s.entryPath(m.Digest), b)
}

// Entry returns the committed object with this digest.
func (s *Store) Entry(digest string) (*Entry, error) {
	if !IsDigest(digest) {
		return nil, ErrNotFound
	}
	b, err := os.ReadFile(s.entryPath(digest))
	if err != nil {
		return nil, ErrNotFound
	}
	e := &Entry{}
	if err := json.Unmarshal(b, e); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrBadManifest, err)
	}
	if e.Digest != digest {
		return nil, fmt.Errorf("%w: entry %s names %s", ErrBadManifest, digest, e.Digest)
	}
	return e, e.Check()
}

// Has reports whether the object is committed.
func (s *Store) Has(digest string) bool {
	_, err := s.Entry(digest)
	return err == nil
}

// Name keeps a name for a committed object.
func (s *Store) Name(name, digest string) error {
	if !s.Has(digest) {
		return ErrNotFound
	}
	if name == "" || strings.ContainsAny(name, `/\`) || name == "." || name == ".." {
		return fmt.Errorf("cas: %q is not a name", name)
	}
	return writeFile(filepath.Join(s.Dir, "names", name), []byte(digest))
}

// Lookup returns the digest kept under a name.
func (s *Store) Lookup(name string) (string, error) {
	if name == "" || strings.ContainsAny(name, `/\`) || name == "." || name == ".." {
		return "", ErrNotFound
	}
	b, err := os.ReadFile(filepath.Join(s.Dir, "names", name))
	if err != nil || !IsDigest(string(b)) {
		return "", ErrNotFound
	}
	return string(b), nil
}

// List returns the digests of the committed objects, newest first.
func (s *Store) List() ([]string, error) {
	des, err := os.ReadDir(filepath.Join(s.Dir, "objects"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	type kept struct {
		d string
		t time.Time
	}
	var ks []kept
	for _, de := range des {
		h, ok := strings.CutSuffix(de.Name(), ".json")
		if !ok || !isHex64(h) {
			continue
		}
		if e, err := s.Entry("sha256:" + h); err == nil {
			ks = append(ks, kept{e.Digest, e.Added})
		}
	}
	slices.SortFunc(ks, func(a, b kept) int { return b.t.Compare(a.t) })
	out := make([]string, len(ks))
	for i, k := range ks {
		out[i] = k.d
	}
	return out, nil
}

// Prune removes chunk files that no committed object uses and that are
// older than age, and returns how many it removed. The age keeps the
// chunks of a transfer still in progress.
func (s *Store) Prune(age time.Duration) (int, error) {
	used := map[string]bool{}
	ds, err := s.List()
	if err != nil {
		return 0, err
	}
	for _, d := range ds {
		e, err := s.Entry(d)
		if err != nil {
			continue
		}
		for _, h := range e.Chunks {
			used[h] = true
		}
	}
	cut := time.Now().Add(-age)
	n := 0
	root := filepath.Join(s.Dir, "chunks")
	err = filepath.WalkDir(root, func(p string, de os.DirEntry, err error) error {
		if err != nil || de.IsDir() || !isHex64(de.Name()) || used[de.Name()] {
			return nil
		}
		if info, err := de.Info(); err == nil && info.ModTime().Before(cut) {
			if os.Remove(p) == nil {
				n++
			}
		}
		return nil
	})
	if errors.Is(err, os.ErrNotExist) {
		err = nil
	}
	return n, err
}

// Open returns a reader of a committed object.
func (s *Store) Open(digest string) (*Reader, error) {
	e, err := s.Entry(digest)
	if err != nil {
		return nil, err
	}
	return &Reader{s: s, m: &e.Manifest, cur: -1}, nil
}

// Reader reads an object chunk by chunk, checking each chunk as it reads
// it. It keeps one chunk in memory. It is safe for concurrent use.
type Reader struct {
	s   *Store
	m   *Manifest
	mu  sync.Mutex
	cur int
	buf []byte
}

// Manifest of the object read.
func (r *Reader) Manifest() *Manifest { return r.m }

// Size of the object.
func (r *Reader) Size() int64 { return r.m.Size }

// Chunk returns chunk i, checked. The slice is valid until the next call.
func (r *Reader) Chunk(i int) ([]byte, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.chunkLocked(i)
}

func (r *Reader) chunkLocked(i int) ([]byte, error) {
	if i < 0 || i >= len(r.m.Chunks) {
		return nil, fmt.Errorf("cas: chunk %d of %d", i, len(r.m.Chunks))
	}
	if r.cur != i {
		b, err := r.s.ReadChunk(r.m.Chunks[i], r.buf)
		if err != nil {
			r.cur = -1
			return nil, err
		}
		if int64(len(b)) != r.m.ChunkLen(i) {
			r.cur = -1
			return nil, fmt.Errorf("%w: chunk %d has %d bytes, expected %d", ErrCorrupt, i, len(b), r.m.ChunkLen(i))
		}
		r.buf, r.cur = b, i
	}
	return r.buf, nil
}

// ReadAt reads len(p) bytes from off, across chunks.
func (r *Reader) ReadAt(p []byte, off int64) (int, error) {
	if off < 0 {
		return 0, fmt.Errorf("cas: negative offset")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for n < len(p) {
		if off >= r.m.Size {
			return n, io.EOF
		}
		i := int(off / r.m.ChunkSize)
		b, err := r.chunkLocked(i)
		if err != nil {
			return n, err
		}
		c := copy(p[n:], b[off-int64(i)*r.m.ChunkSize:])
		n += c
		off += int64(c)
	}
	return n, nil
}
