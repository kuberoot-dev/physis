package identity

import (
	"bytes"
	"crypto/ed25519"
	"errors"
	"testing"
	"time"

	v1 "github.com/kuberoot-dev/physis/api/v1alpha1"
)

func recordOf(t *testing.T, name string, status v1.SubstrateStatus) Record {
	t.Helper()
	r, ok := RecordOf(name, v1.SubstrateSpec{Zone: "DE", Jurisdiction: "EU"}, status)
	if !ok {
		t.Fatalf("RecordOf %s", name)
	}
	return r
}

func published(t *testing.T, priv ed25519.PrivateKey) v1.SubstrateStatus {
	t.Helper()
	k, s := PublishBoxKey(priv)
	return v1.SubstrateStatus{PublicKey: Of(priv).Hex(), BoxKey: k, BoxKeySignature: s}
}

func TestBoxKeyIsStableAndSigned(t *testing.T) {
	a, b := newKey(t), newKey(t)
	if !bytes.Equal(BoxKeyOf(a).Bytes(), BoxKeyOf(a).Bytes()) {
		t.Fatal("the box key of one identity key changes")
	}
	if bytes.Equal(BoxKeyOf(a).Bytes(), BoxKeyOf(b).Bytes()) {
		t.Fatal("two identities share a box key")
	}
	ra := recordOf(t, "a", published(t, a))
	if ra.BoxKey == nil || !ra.BoxKey.Equal(BoxKeyOf(a).PublicKey()) {
		t.Fatal("published box key not read")
	}
	// Whoever writes a's status puts b's box key there, with b's valid
	// signature over it: the signature is a's to give, so it is ignored.
	sb := published(t, b)
	swapped := published(t, a)
	swapped.BoxKey, swapped.BoxKeySignature = sb.BoxKey, sb.BoxKeySignature
	if r := recordOf(t, "a", swapped); r.BoxKey != nil {
		t.Fatal("a box key signed by another identity was accepted")
	}
	// A key of the writer's own, unsigned or with a's old signature.
	swapped = published(t, a)
	swapped.BoxKey = sb.BoxKey
	if r := recordOf(t, "a", swapped); r.BoxKey != nil {
		t.Fatal("a swapped box key was accepted")
	}
	if _, err := VerifyBoxKey(Of(a), "zz", ""); !errors.Is(err, ErrNoBoxKey) {
		t.Fatalf("malformed key: %v", err)
	}
}

func TestSealOpen(t *testing.T) {
	alice, bob, eve := newKey(t), newKey(t), newKey(t)
	rb := recordOf(t, "b", published(t, bob))
	n, _ := NewNonce()
	secret := []byte("the dataset")
	m, err := newMessage(alice, KindRequest, rb, n, time.Now().Add(time.Minute), &body{Name: "x", Data: secret})
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(m.Sealed, secret) {
		t.Fatal("sealed bytes carry the plaintext")
	}
	b, err := readMessage(bob, nil, m)
	if err != nil || !bytes.Equal(b.Data, secret) || b.Name != "x" {
		t.Fatalf("recipient cannot open: %v", err)
	}

	// Another identity cannot open it: not as it is, and not re-addressed
	// to it with a valid signature of Alice's, because it was sealed to
	// Bob's box key and Bob's identity.
	if _, err := readMessage(eve, nil, m); err == nil {
		t.Fatal("opened by a third party")
	}
	readdressed := *m
	readdressed.To = Of(eve)
	readdressed.Sig = sign(alice, "message", readdressed.parts()...)
	if _, err := readMessage(eve, nil, &readdressed); !errors.Is(err, ErrNotSealedForUs) {
		t.Fatalf("wrong recipient: %v", err)
	}

	// Tampering with any part breaks the signature.
	for name, change := range map[string]func(*Message){
		"sealed":  func(x *Message) { x.Sealed = bytes.Clone(x.Sealed); x.Sealed[40] ^= 1 },
		"kind":    func(x *Message) { x.Kind = KindResponse },
		"nonce":   func(x *Message) { x.Nonce[0] ^= 1 },
		"expires": func(x *Message) { x.Expires = x.Expires.Add(time.Hour) },
		"from":    func(x *Message) { x.From = Of(eve) },
	} {
		x := *m
		change(&x)
		if _, err := readMessage(bob, nil, &x); err == nil {
			t.Errorf("tampered %s accepted", name)
		}
	}
	// Changed ciphertext re-signed by the sender still fails to open: GCM
	// authenticates it.
	x := *m
	x.Sealed = bytes.Clone(m.Sealed)
	x.Sealed[len(x.Sealed)-1] ^= 1
	x.Sig = sign(alice, "message", x.parts()...)
	if _, err := readMessage(bob, nil, &x); !errors.Is(err, ErrNotSealedForUs) {
		t.Fatalf("changed ciphertext: %v", err)
	}
	// Eve strips Alice's signature and signs as herself: Bob derives the
	// key with Eve as the sender and the message does not open, so Eve
	// cannot pass Alice's message off as hers.
	x = *m
	x.From = Of(eve)
	x.Sig = sign(eve, "message", x.parts()...)
	if _, err := readMessage(bob, nil, &x); !errors.Is(err, ErrNotSealedForUs) {
		t.Fatalf("re-signed by another sender: %v", err)
	}

	// Nothing is sealed to an identity without a verified box key.
	noBox := rb
	noBox.BoxKey = nil
	if _, err := newMessage(alice, KindRequest, noBox, n, time.Now().Add(time.Minute), &body{}); !errors.Is(err, ErrNoBoxKey) {
		t.Fatalf("sealed to no key: %v", err)
	}
	// A box key swapped in the status is not used: the message would be
	// sealed to the swapper.
	st := published(t, bob)
	st.BoxKey, _ = PublishBoxKey(eve)
	if r := recordOf(t, "b", st); r.BoxKey != nil {
		t.Fatal("swapped box key resolved")
	}
	if _, err := newMessage(alice, KindRequest, rb, n, time.Now(), &body{Data: make([]byte, MaxRelayBytes+1)}); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("over the limit: %v", err)
	}
}
