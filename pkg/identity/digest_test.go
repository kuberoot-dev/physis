package identity

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	v1 "github.com/kuberoot-dev/physis/api/v1alpha1"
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

// Content addressing through the relay: the holder has no direct endpoint,
// answers by content from the mailbox, and the unsealed bytes are checked
// against the digest asked for.
func TestFetchByDigestThroughRelay(t *testing.T) {
	d := newDir()
	relay := &MemMailbox{}
	a := startAgent(t, d, newKey(t), "a", "DE", "EU", "")
	b := startAgent(t, d, newKey(t), "b", "DE", "EU", "")
	b.rec.Endpoints = []v1.Endpoint{{Transport: v1.TransportRelay}}
	d.set(b.rec)
	data := randomBytes(t, 10<<10)
	b.store.Put("G1", &Object{Data: data, Jurisdictions: []string{"EU"}})
	serveRelay(t, b.srv, relay)

	c := a.client(d)
	c.Relay = relay
	f, err := c.FetchDigest(context.Background(), b.rec.ID, Digest(data))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(f.Data, data) || f.Digest != Digest(data) || f.Via != v1.TransportRelay {
		t.Fatalf("relay fetch by digest: via %s, digest %s", f.Via, f.Digest)
	}

	// A corrupted holder behind the relay: the receiver never gets the bytes.
	bad := append([]byte(nil), data...)
	bad[100] ^= 0xff
	other := randomBytes(t, 1<<10)
	b.store.Put(Digest(other), &Object{Data: bad, Jurisdictions: []string{"EU"}})
	f, err = c.FetchDigest(context.Background(), b.rec.ID, Digest(other))
	if !errors.Is(err, ErrDigestMismatch) || f != nil {
		t.Fatalf("corrupted holder through the relay: got %v, err %v", f != nil, err)
	}
	// Content nobody holds is missing, not mismatched.
	if _, err = c.FetchDigest(context.Background(), b.rec.ID, Digest([]byte("other"))); !errors.Is(err, ErrNoObject) {
		t.Fatalf("missing content through the relay: %v", err)
	}
}
