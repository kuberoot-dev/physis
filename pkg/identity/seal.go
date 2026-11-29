package identity

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ed25519"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
)

// Relayed messages are sealed to the recipient, so the mailbox, and
// whoever can read it, sees who talks to whom and how much, but not what.
// Ed25519 keys sign and do not agree on secrets, so every identity has a
// second key, an X25519 box key, published next to the identity key and
// signed by it.
//
// The box key is derived from the identity key's seed. There is one secret
// to keep, and the box key follows the identity across restarts and moves
// without being stored anywhere.
//
// Sealing is ephemeral-static ECDH: the sender draws a fresh X25519 key,
// agrees a secret with the recipient's box key, and derives an AES-256-GCM
// key with HKDF-SHA256 over the secret, bound to the ephemeral key, both
// identities and the recipient's box key. The key is used once, so the
// GCM nonce can be fixed. The sealed bytes are the ephemeral public key
// followed by the ciphertext. The sender's identity key then signs the
// sealed bytes with the message's header (see Message), so a message
// proves who sent it, and the sender's identity inside the derivation
// keeps someone who strips the signature and signs anew from passing the
// message off as their own: the recipient would derive another key and
// fail to open it.

// ErrNoBoxKey is returned for an identity that publishes no valid box key.
var ErrNoBoxKey = errors.New("identity: no verified box key")

// ErrNotSealedForUs is returned when sealed bytes do not open: they were
// sealed to another key, or changed.
var ErrNotSealedForUs = errors.New("identity: message does not open")

// BoxKeyOf derives the X25519 box key of an identity key.
func BoxKeyOf(priv ed25519.PrivateKey) *ecdh.PrivateKey {
	k, err := hkdf.Key(sha256.New, priv.Seed(), nil, "physis/identity/v1/box-key", 32)
	if err != nil {
		panic(err) // only for impossible lengths
	}
	bk, err := ecdh.X25519().NewPrivateKey(k)
	if err != nil {
		panic(err) // any 32 bytes are an X25519 key
	}
	return bk
}

// PublishBoxKey returns the box key of priv and the identity's signature
// over it, in the hex forms of status.boxKey and status.boxKeySignature.
func PublishBoxKey(priv ed25519.PrivateKey) (key, sig string) {
	id := Of(priv)
	pub := BoxKeyOf(priv).PublicKey().Bytes()
	return hex.EncodeToString(pub), hex.EncodeToString(sign(priv, "box-key", id[:], pub))
}

// VerifyBoxKey checks a published box key against the identity that must
// have signed it.
func VerifyBoxKey(id ID, keyHex, sigHex string) (*ecdh.PublicKey, error) {
	pub, err := hex.DecodeString(keyHex)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrNoBoxKey, err)
	}
	sig, err := hex.DecodeString(sigHex)
	if err != nil || !verify(id, "box-key", sig, id[:], pub) {
		return nil, fmt.Errorf("%w: the box key of %s is not signed by it", ErrNoBoxKey, id.Short())
	}
	k, err := ecdh.X25519().NewPublicKey(pub)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrNoBoxKey, err)
	}
	return k, nil
}

// sealKey derives the one-time AEAD of a message. With a prekey, the
// secret is both agreements, ephemeral with box key and ephemeral with
// prekey, and the derivation is bound to the prekey too.
func sealKey(shared, eph []byte, from, to ID, box *ecdh.PublicKey, pk *ecdh.PublicKey) (cipher.AEAD, error) {
	info := message("seal", from[:], to[:], box.Bytes())
	if pk != nil {
		p := prekeyIDOf(pk)
		info = message("seal-prekey", from[:], to[:], box.Bytes(), pk.Bytes(), p[:])
	}
	k, err := hkdf.Key(sha256.New, shared, eph, string(info), 32)
	if err != nil {
		return nil, err
	}
	b, err := aes.NewCipher(k)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(b)
}

// seal encrypts plain from priv's identity to the identity to, whose box
// key is box, and also to its prekey pk when there is one; aad is
// authenticated but not encrypted.
func seal(priv ed25519.PrivateKey, to ID, box *ecdh.PublicKey, pk *Prekey, aad, plain []byte) ([]byte, error) {
	if box == nil {
		return nil, fmt.Errorf("%w: %s", ErrNoBoxKey, to.Short())
	}
	eph, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	shared, err := eph.ECDH(box)
	if err != nil {
		return nil, err
	}
	var pub *ecdh.PublicKey
	if pk != nil {
		s2, err := eph.ECDH(pk.Public)
		if err != nil {
			return nil, err
		}
		shared, pub = append(shared, s2...), pk.Public
	}
	epub := eph.PublicKey().Bytes()
	aead, err := sealKey(shared, epub, Of(priv), to, box, pub)
	if err != nil {
		return nil, err
	}
	return aead.Seal(epub, make([]byte, aead.NonceSize()), plain, aad), nil
}

// open decrypts what from sealed to priv's identity, and to the prekey p
// of pks when p is not zero.
func open(priv ed25519.PrivateKey, pks *PrekeyStore, p PrekeyID, from ID, aad, sealed []byte) ([]byte, error) {
	const n = 32
	if len(sealed) < n {
		return nil, ErrNotSealedForUs
	}
	epub, err := ecdh.X25519().NewPublicKey(sealed[:n])
	if err != nil {
		return nil, ErrNotSealedForUs
	}
	bk := BoxKeyOf(priv)
	shared, err := bk.ECDH(epub)
	if err != nil {
		return nil, ErrNotSealedForUs
	}
	var pub *ecdh.PublicKey
	if !p.IsZero() {
		k, err := pks.private(p)
		if err != nil {
			return nil, err
		}
		s2, err := k.ECDH(epub)
		if err != nil {
			return nil, ErrNotSealedForUs
		}
		shared, pub = append(shared, s2...), k.PublicKey()
	}
	aead, err := sealKey(shared, sealed[:n], from, Of(priv), bk.PublicKey(), pub)
	if err != nil {
		return nil, err
	}
	plain, err := aead.Open(nil, make([]byte, aead.NonceSize()), sealed[n:], aad)
	if err != nil {
		return nil, ErrNotSealedForUs
	}
	return plain, nil
}
