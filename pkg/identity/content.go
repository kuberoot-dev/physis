package identity

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/kuberoot-dev/physis/pkg/cas"
)

// Content is an object read in place rather than held whole: a file, or an
// object of a chunk store. Reading it holds at most one chunk in memory.
type Content interface {
	io.ReaderAt
	Size() int64
	Digest() string
	// Manifest of the content cut into chunks of chunkSize.
	Manifest(chunkSize int64) (*cas.Manifest, error)
}

// Size of the object in bytes.
func (o *Object) Size() int64 {
	if o.Content != nil {
		return o.Content.Size()
	}
	return int64(len(o.Data))
}

// Reader reads the object from its start, seeking as ranged requests need.
func (o *Object) Reader() io.ReadSeeker {
	if o.Content != nil {
		return io.NewSectionReader(o.Content, 0, o.Content.Size())
	}
	return bytes.NewReader(o.Data)
}

// Bytes returns the object whole: for objects small enough for one
// relayed answer or a bundle.
func (o *Object) Bytes() ([]byte, error) {
	if o.Content == nil {
		return o.Data, nil
	}
	b, err := io.ReadAll(o.Reader())
	if err != nil {
		return nil, err
	}
	if Digest(b) != o.Content.Digest() {
		return nil, fmt.Errorf("%w: %s changed while read", ErrDigestMismatch, o.Content.Digest())
	}
	return b, nil
}

// readAt fills b from off.
func (o *Object) readAt(b []byte, off int64) error {
	if o.Content != nil {
		_, err := o.Content.ReadAt(b, off)
		if err == io.EOF && off+int64(len(b)) <= o.Content.Size() {
			err = nil
		}
		return err
	}
	if off < 0 || off+int64(len(b)) > int64(len(o.Data)) {
		return io.ErrUnexpectedEOF
	}
	copy(b, o.Data[off:])
	return nil
}

// Manifest of the object in chunks of chunkSize.
func (o *Object) Manifest(chunkSize int64) (*cas.Manifest, error) {
	if o.Content != nil {
		return o.Content.Manifest(chunkSize)
	}
	return cas.ManifestOf(bytes.NewReader(o.Data), chunkSize)
}

// noJurisdiction is a jurisdiction no substrate declares: the result of
// two restrictions that do not overlap, which must allow nobody rather
// than, as an empty list would, everybody.
const noJurisdiction = "\x00none"

// narrow combines the store's jurisdictions with an object's own.
func narrow(store, own []string) []string {
	switch {
	case len(own) == 0:
		return store
	case len(store) == 0:
		return own
	}
	var out []string
	for _, j := range own {
		if slices.Contains(store, j) {
			out = append(out, j)
		}
	}
	if len(out) == 0 {
		return []string{noJurisdiction}
	}
	return out
}

// LocalStore is a substrate's store of objects: the plain files of a
// directory, served as DirStore serves them, and a chunk store for what
// the substrate received or imported. Nothing is read whole: files and
// chunked objects are streamed, so objects larger than memory are served
// with one chunk in memory. Objects received with jurisdictions of their
// own (those of the problem they were moved for) keep them: a substrate
// that became a holder by receiving data passes it on under the same
// restriction, narrowed by the store's.
type LocalStore struct {
	Files DirStore
	CAS   *cas.Store
}

// manifests caches manifests of contents at chunk sizes other than their
// own, by digest and chunk size.
var manifests sync.Map // manifestKey -> *cas.Manifest

type manifestKey struct {
	digest string
	size   int64
}

func (s LocalStore) Get(name string) (*Object, error) {
	if !ValidName(name) {
		return nil, ErrNoObject
	}
	if s.CAS != nil {
		d := name
		if !IsDigest(d) {
			d, _ = s.CAS.Lookup(name)
		}
		if e, err := s.CAS.Entry(d); err == nil {
			r, err := s.CAS.Open(d)
			if err != nil {
				return nil, err
			}
			return &Object{Content: casContent{r}, Jurisdictions: narrow(s.Files.Jurisdictions, e.Jurisdictions)}, nil
		}
	}
	if s.Files.Dir == "" {
		return nil, ErrNoObject
	}
	p := filepath.Join(s.Files.Dir, name)
	if fc, err := openFile(p); err == nil {
		if !IsDigest(name) || fc.digest == name {
			return &Object{Content: fc, Jurisdictions: s.Files.Jurisdictions}, nil
		}
	}
	if !IsDigest(name) {
		return nil, ErrNoObject
	}
	fc, err := s.fileByContent(name)
	if err != nil {
		return nil, ErrNoObject
	}
	return &Object{Content: fc, Jurisdictions: s.Files.Jurisdictions}, nil
}

// Holds lists the digests of the objects in the chunk store, newest first:
// what the substrate announces it holds.
func (s LocalStore) Holds() []string {
	if s.CAS == nil {
		return nil
	}
	l, _ := s.CAS.List()
	return l
}

// Migrate imports the plain files of the directory into the chunk store,
// each under its own name as well as its digest, and returns how many it
// imported. The files stay where they are; the store then serves the
// chunked copy, and announces it.
func (s LocalStore) Migrate() (int, error) {
	if s.CAS == nil {
		return 0, fmt.Errorf("identity: no chunk store to migrate into")
	}
	des, err := os.ReadDir(s.Files.Dir)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, de := range des {
		if !de.Type().IsRegular() || !ValidName(de.Name()) || de.Name()[0] == '.' {
			continue
		}
		f, err := os.Open(filepath.Join(s.Files.Dir, de.Name()))
		if err != nil {
			return n, err
		}
		m, err := s.CAS.Put(f, nil)
		f.Close()
		if err != nil {
			return n, fmt.Errorf("identity: migrating %s: %w", de.Name(), err)
		}
		if !IsDigest(de.Name()) {
			if err := s.CAS.Name(de.Name(), m.Digest); err != nil {
				return n, err
			}
		}
		n++
	}
	return n, nil
}

// fileByContent finds the file of the directory whose content is digest,
// hashing as a stream (cached by path, size and modification time).
func (s LocalStore) fileByContent(digest string) (*fileContent, error) {
	des, err := os.ReadDir(s.Files.Dir)
	if err != nil {
		return nil, err
	}
	for _, de := range des {
		if !de.Type().IsRegular() {
			continue
		}
		if fc, err := openFile(filepath.Join(s.Files.Dir, de.Name())); err == nil && fc.digest == digest {
			return fc, nil
		}
	}
	return nil, ErrNoObject
}

// fileContent is a file read in place.
type fileContent struct {
	path   string
	size   int64
	mod    time.Time
	digest string
}

// openFile describes a regular file, hashing it as a stream unless the
// digest of this path, size and modification time is known (the cache is
// DirStore's).
func openFile(p string) (*fileContent, error) {
	info, err := os.Stat(p)
	if err != nil || !info.Mode().IsRegular() {
		return nil, ErrNoObject
	}
	fc := &fileContent{path: p, size: info.Size(), mod: info.ModTime()}
	if c, ok := digests.Load(p); ok {
		if fd := c.(fileDigest); fd.size == fc.size && fd.mod.Equal(fc.mod) {
			fc.digest = fd.digest
			return fc, nil
		}
	}
	f, err := os.Open(p)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return nil, err
	}
	fc.digest = "sha256:" + hex.EncodeToString(h.Sum(nil))
	digests.Store(p, fileDigest{size: fc.size, mod: fc.mod, digest: fc.digest})
	return fc, nil
}

func (f *fileContent) Size() int64    { return f.size }
func (f *fileContent) Digest() string { return f.digest }

// ReadAt reads from the file. A file that changed since it was described
// is an error rather than other bytes under the same digest.
func (f *fileContent) ReadAt(p []byte, off int64) (int, error) {
	fh, err := os.Open(f.path)
	if err != nil {
		return 0, err
	}
	defer fh.Close()
	if info, err := fh.Stat(); err != nil || info.Size() != f.size || !info.ModTime().Equal(f.mod) {
		return 0, fmt.Errorf("%w: %s changed while served", ErrDigestMismatch, filepath.Base(f.path))
	}
	return fh.ReadAt(p, off)
}

func (f *fileContent) Manifest(chunkSize int64) (*cas.Manifest, error) {
	return cachedManifest(f, chunkSize)
}

// casContent is an object of the chunk store.
type casContent struct{ r *cas.Reader }

func (c casContent) ReadAt(p []byte, off int64) (int, error) { return c.r.ReadAt(p, off) }
func (c casContent) Size() int64                             { return c.r.Size() }
func (c casContent) Digest() string                          { return c.r.Manifest().Digest }

func (c casContent) Manifest(chunkSize int64) (*cas.Manifest, error) {
	if m := c.r.Manifest(); chunkSize == m.ChunkSize {
		return m, nil
	}
	return cachedManifest(c, chunkSize)
}

// cachedManifest computes the manifest of a content at a chunk size by
// reading it once as a stream, and remembers it.
func cachedManifest(c Content, chunkSize int64) (*cas.Manifest, error) {
	k := manifestKey{c.Digest(), chunkSize}
	if m, ok := manifests.Load(k); ok {
		return m.(*cas.Manifest), nil
	}
	m, err := cas.ManifestOf(io.NewSectionReader(c, 0, c.Size()), chunkSize)
	if err != nil {
		return nil, err
	}
	if m.Digest != c.Digest() {
		return nil, fmt.Errorf("%w: %s reads as %s", ErrDigestMismatch, c.Digest(), m.Digest)
	}
	manifests.Store(k, m)
	return m, nil
}
