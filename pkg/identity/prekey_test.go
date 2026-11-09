package identity

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	v1 "github.com/kuberoot-dev/physis/api/v1alpha1"
)

// withPrekeys publishes priv's box key and the prekeys of s.
func withPrekeys(t *testing.T, priv []byte, s *PrekeyStore) v1.SubstrateStatus {
	t.Helper()
	st := published(t, priv)
	ps, err := s.Rotate(priv)
	if err != nil {
		t.Fatal(err)
	}
	st.Prekeys = ps
	return st
}

// TestPrekeyForwardSecrecy is the point of prekeys: a message sealed to a
// prekey opens while the prekey is kept, also after a restart, and never
// again once it expired and was erased, not even with the identity key.
func TestPrekeyForwardSecrecy(t *testing.T) {
	alice, bob := newKey(t), newKey(t)
	clk := newClock()
	dirPath := t.TempDir()
	store := &PrekeyStore{Dir: dirPath, Lifetime: 2 * time.Hour, Now: clk.Now}
	rb := recordOf(t, "b", withPrekeys(t, bob, store))
	if len(rb.Prekeys) != 1 {
		t.Fatalf("%d prekeys resolved, want 1", len(rb.Prekeys))
	}
	n, _ := NewNonce()
	secret := []byte("sealed with forward secrecy")
	m, err := newMessage(alice, KindBundle, rb, n, clk.Now().Add(30*time.Minute), &body{Name: "x", Data: secret})
	if err != nil {
		t.Fatal(err)
	}
	if m.Prekey != rb.Prekeys[0].ID {
		t.Fatalf("sealed to prekey %s, want %s", m.Prekey, rb.Prekeys[0].ID)
	}
	if b, err := readMessage(bob, store, m); err != nil || !bytes.Equal(b.Data, secret) {
		t.Fatalf("recipient cannot open: %v", err)
	}
	// The identity key alone, which is all an attacker who takes it later
	// has once the prekey is gone, does not open it.
	if _, err := readMessage(bob, nil, m); !errors.Is(err, ErrPrekeyGone) {
		t.Fatalf("opened without the prekey: %v", err)
	}
	if _, err := readMessage(bob, &PrekeyStore{}, m); !errors.Is(err, ErrPrekeyGone) {
		t.Fatalf("opened with another store: %v", err)
	}
	// A restart keeps the prekey while it lives.
	restarted := &PrekeyStore{Dir: dirPath, Lifetime: 2 * time.Hour, Now: clk.Now}
	if _, err := readMessage(bob, restarted, m); err != nil {
		t.Fatalf("a restarted store does not open a live prekey's message: %v", err)
	}
	// The prekey expires; the next look erases it.
	clk.Add(2*time.Hour + time.Second)
	if _, err := readMessage(bob, store, m); !errors.Is(err, ErrPrekeyGone) {
		t.Fatalf("opened after the prekey expired: %v", err)
	}
	if files, _ := filepath.Glob(filepath.Join(dirPath, "*.prekey")); len(files) != 0 {
		t.Fatalf("prekey files left after erasure: %v", files)
	}
	if _, err := readMessage(bob, &PrekeyStore{Dir: dirPath, Now: clk.Now}, m); !errors.Is(err, ErrPrekeyGone) {
		t.Fatalf("a store reloaded from disk opened an erased prekey's message: %v", err)
	}
	// Even an attacker holding the identity key and the erased prekey's
	// ID cannot open it: the box-key agreement alone derives another key.
	plain := m
	plain.Prekey = PrekeyID{}
	if _, err := open(bob, nil, PrekeyID{}, plain.From, message("message", plain.header()...), m.Sealed); !errors.Is(err, ErrNotSealedForUs) {
		t.Fatalf("opened with the box key alone: %v", err)
	}
}

// TestPrekeyHeaderIsSigned: the prekey a message names cannot be removed,
// changed or re-signed by someone else without the message failing.
func TestPrekeyHeaderIsSigned(t *testing.T) {
	alice, bob, eve := newKey(t), newKey(t), newKey(t)
	clk := newClock()
	store := &PrekeyStore{Now: clk.Now}
	rb := recordOf(t, "b", withPrekeys(t, bob, store))
	n, _ := NewNonce()
	m, err := newMessage(alice, KindRequest, rb, n, clk.Now().Add(time.Minute), &body{Name: "x"})
	if err != nil {
		t.Fatal(err)
	}
	stripped := *m
	stripped.Prekey = PrekeyID{}
	if _, err := readMessage(bob, store, &stripped); !errors.Is(err, ErrNotProven) {
		t.Fatalf("prekey removed: %v", err)
	}
	changed := *m
	changed.Prekey[0] ^= 1
	if _, err := readMessage(bob, store, &changed); !errors.Is(err, ErrNotProven) {
		t.Fatalf("prekey changed: %v", err)
	}
	// Eve re-signs Alice's sealed bytes as her own: the derivation is
	// bound to the sender, so it does not open.
	resigned := *m
	resigned.From = Of(eve)
	resigned.Sig = sign(eve, "message", resigned.parts()...)
	if _, err := readMessage(bob, store, &resigned); !errors.Is(err, ErrNotSealedForUs) {
		t.Fatalf("re-signed message: %v", err)
	}
}

// TestPrekeysPublished: what a sender accepts of a recipient's status.
func TestPrekeysPublished(t *testing.T) {
	bob, eve := newKey(t), newKey(t)
	clk := newClock()
	store := &PrekeyStore{Lifetime: time.Hour, Now: clk.Now}
	st := withPrekeys(t, bob, store)
	good := st.Prekeys[0]

	// Eve signs a prekey of her own and puts it in Bob's status.
	evil := SignPrekey(eve, BoxKeyOf(eve).PublicKey(), clk.Now().Add(time.Hour))
	// A valid signature of Bob's with another key in it.
	swapped := good
	swapped.Key = evil.Key
	// A valid prekey with its expiry extended.
	extended := good
	extended.Expires = good.Expires.Add(24 * time.Hour)
	// A prekey whose ID is not the hash of its key.
	misnamed := good
	misnamed.ID = "0000000000000000"
	got := VerifyPrekeys(Of(bob), []v1.Prekey{evil, swapped, extended, misnamed, good}, clk.Now())
	if len(got) != 1 || got[0].ID.String() != good.ID {
		t.Fatalf("accepted %v, want only Bob's own prekey", got)
	}
	if got := VerifyPrekeys(Of(bob), []v1.Prekey{good}, good.Expires); len(got) != 0 {
		t.Fatal("an expired prekey was accepted")
	}
	// No box key, no prekeys: nothing is sealed to the identity at all.
	st.BoxKey = ""
	if r := recordOf(t, "b", st); r.Prekeys != nil {
		t.Fatal("prekeys resolved without a box key")
	}
}

// TestPrekeyRotation: a new prekey when the freshest is past half its
// life, the freshest outliving the message is chosen, and a message that
// outlives every prekey is sealed to the box key alone.
func TestPrekeyRotation(t *testing.T) {
	alice, bob := newKey(t), newKey(t)
	clk := newClock()
	store := &PrekeyStore{Lifetime: 4 * time.Hour, Now: clk.Now}
	first := withPrekeys(t, bob, store)
	if again := withPrekeys(t, bob, store); len(again.Prekeys) != 1 {
		t.Fatalf("rotated before half the lifetime: %d prekeys", len(again.Prekeys))
	}
	clk.Add(2*time.Hour + time.Minute)
	second := withPrekeys(t, bob, store)
	if len(second.Prekeys) != 2 || second.Prekeys[0].ID == first.Prekeys[0].ID {
		t.Fatalf("no new prekey after half the lifetime: %+v", second.Prekeys)
	}
	rb := recordOf(t, "b", second)
	n, _ := NewNonce()
	m, _ := newMessage(alice, KindRequest, rb, n, clk.Now().Add(time.Minute), &body{Name: "x"})
	if m.Prekey.String() != second.Prekeys[0].ID {
		t.Fatalf("sealed to %s, not the freshest %s", m.Prekey, second.Prekeys[0].ID)
	}
	long, _ := newMessage(alice, KindBundle, rb, n, clk.Now().Add(10*time.Hour), &body{Name: "x"})
	if !long.Prekey.IsZero() {
		t.Fatal("a message outliving every prekey was sealed to one")
	}
	if _, err := readMessage(bob, store, long); err != nil {
		t.Fatalf("a message sealed to the box key alone does not open: %v", err)
	}
	clk.Add(2 * time.Hour)
	if n, _ := store.Erase(); n != 1 || store.Len() != 1 {
		t.Fatalf("erased %d, kept %d; want 1 and 1", n, store.Len())
	}
}

// TestPrekeyBundleThroughRelay: a bundle and its acknowledgement through
// the mailbox, both sealed to prekeys, and a bundle that waited longer
// than its prekey lived cannot be taken.
func TestPrekeyBundleThroughRelay(t *testing.T) {
	d := newDir()
	clk := newClock()
	mb := &MemMailbox{Now: clk.Now}
	a := startAgent(t, d, newKey(t), "a", "DE", "EU", "")
	b := startAgent(t, d, newKey(t), "b", "DE", "EU", "")
	a.srv.Prekeys = &PrekeyStore{Lifetime: time.Hour, Now: clk.Now}
	b.srv.Prekeys = &PrekeyStore{Lifetime: time.Hour, Now: clk.Now}
	for _, x := range []*agent{a, b} {
		ps, err := x.srv.Prekeys.Rotate(x.key)
		if err != nil {
			t.Fatal(err)
		}
		x.rec.Prekeys = VerifyPrekeys(x.rec.ID, ps, clk.Now())
		d.set(x.rec)
	}
	data := randomBytes(t, MaxRelayBytes+10)
	a.store.Put("ds", &Object{Data: data})
	bundle, err := a.srv.SendBundle(context.Background(), mb, b.rec.ID, "ds", 20*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	msgs, _ := mb.List(context.Background(), b.rec.ID, KindBundle, nil)
	for _, m := range msgs {
		if m.Prekey != b.rec.Prekeys[0].ID {
			t.Fatalf("part sealed to %s, want prekey %s", m.Prekey, b.rec.Prekeys[0].ID)
		}
	}
	got := map[string][]byte{}
	if n, err := b.srv.ReceiveBundles(context.Background(), mb, keepInto(got)); n != 1 || err != nil || !bytes.Equal(got["ds"], data) {
		t.Fatalf("bundle not delivered: %d %v", n, err)
	}
	if ok, err := a.srv.Delivered(context.Background(), mb, bundle); !ok || err != nil {
		t.Fatalf("ack sealed to A's prekey not read: %v", err)
	}

	// A second bundle is sealed to B's current prekey. B's prekey store is
	// lost (B's prekeys are erased), as after their expiry: B cannot take
	// it, and drops it as unreadable instead of keeping it.
	if _, err := a.srv.SendBundle(context.Background(), mb, b.rec.ID, "ds", 20*time.Minute); err != nil {
		t.Fatal(err)
	}
	b.srv.Prekeys = &PrekeyStore{Now: clk.Now}
	got = map[string][]byte{}
	if n, _ := b.srv.ReceiveBundles(context.Background(), mb, keepInto(got)); n != 0 || len(got) != 0 {
		t.Fatalf("a bundle sealed to an erased prekey was delivered: %d", n)
	}
	if mb.Len() != 0 {
		t.Fatalf("%d unreadable messages left in the mailbox", mb.Len())
	}
}

// TestPrekeyFilesArePrivate: the private parts are written 0600 and the
// file names match the keys.
func TestPrekeyFilesArePrivate(t *testing.T) {
	dirPath := t.TempDir()
	s := &PrekeyStore{Dir: dirPath}
	ps, err := s.Rotate(newKey(t))
	if err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(filepath.Join(dirPath, ps[0].ID+".prekey"))
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("prekey file: %v %v", fi, err)
	}
}
