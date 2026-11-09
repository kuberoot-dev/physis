package identity

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// Content addressing end to end: the digest is the name asked for, a peer
// serving other bytes under it fails before the transfer, and a holder
// that keeps the data under another name still serves it by content.
func TestFetchByDigest(t *testing.T) {
	d := newDir()
	a := startAgent(t, d, newKey(t), "a", "DE", "EU", "")
	b := startAgent(t, d, newKey(t), "b", "DE", "EU", "127.0.0.1:0")
	data := randomBytes(t, 200<<10)
	b.store.Put("G1", &Object{Data: data, Jurisdictions: []string{"EU"}})
	f, err := a.client(d).FetchDigest(context.Background(), b.rec.ID, Digest(data))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(f.Data, data) || f.Digest != Digest(data) {
		t.Fatal("fetched other bytes than the digest names")
	}

	// A corrupted holder: the object stored under the digest is not that
	// content. The receiver must never get it.
	c := startAgent(t, d, newKey(t), "c", "DE", "EU", "127.0.0.1:0")
	bad := append([]byte(nil), data...)
	bad[1000] ^= 0xff
	c.store.Put(Digest(data), &Object{Data: bad})
	f, err = a.client(d).FetchDigest(context.Background(), c.rec.ID, Digest(data))
	if !errors.Is(err, ErrDigestMismatch) || f != nil {
		t.Fatalf("corrupted holder: got %v, err %v", f != nil, err)
	}
	// Content nobody holds is missing, not mismatched.
	if _, err = a.client(d).FetchDigest(context.Background(), b.rec.ID, Digest([]byte("other"))); !errors.Is(err, ErrNoObject) {
		t.Fatalf("missing content: %v", err)
	}
	if _, err = a.client(d).FetchDigest(context.Background(), b.rec.ID, "G1"); err == nil {
		t.Fatal("a name was accepted as a digest")
	}
}

func TestIsDigest(t *testing.T) {
	good := Digest([]byte("x"))
	for s, want := range map[string]bool{
		good:                       true,
		"sha256:" + good[7:70]:     false,
		"SHA256:" + good[7:]:       false,
		"sha256:" + good[8:] + "g": false,
		"G1":                       false,
	} {
		if IsDigest(s) != want {
			t.Errorf("IsDigest(%q) = %v", s, !want)
		}
	}
}

// A directory store serves a file by its content whatever its name, and
// Put stores received data under its digest.
func TestDirStoreByContent(t *testing.T) {
	dir := t.TempDir()
	data := []byte("1 2 3\n")
	if err := os.WriteFile(filepath.Join(dir, "G1"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	s := DirStore{Dir: dir, Jurisdictions: []string{"EU"}}
	for i := 0; i < 2; i++ { // the second lookup goes through the cache
		o, err := s.Get(Digest(data))
		if err != nil || !bytes.Equal(o.Data, data) {
			t.Fatalf("by content: %v", err)
		}
	}
	if _, err := s.Get(Digest([]byte("other"))); !errors.Is(err, ErrNoObject) {
		t.Fatalf("unknown content: %v", err)
	}
	moved := []byte("moved")
	d, err := s.Put(moved)
	if err != nil || d != Digest(moved) {
		t.Fatal(err)
	}
	if o, err := s.Get(d); err != nil || !bytes.Equal(o.Data, moved) {
		t.Fatalf("stored by digest: %v", err)
	}
}
