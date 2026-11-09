package netid

import (
	"crypto/ed25519"
	"crypto/sha512"
	"encoding/base64"
	"errors"

	"filippo.io/edwards25519"

	"github.com/kuberoot-dev/physis/pkg/identity"
)

// Key is a WireGuard (Curve25519) key.
type Key [32]byte

// String is the base64 form WireGuard tools use.
func (k Key) String() string { return base64.StdEncoding.EncodeToString(k[:]) }

// The tunnel key of a node is derived from its Ed25519 identity rather than
// generated next to it, so a peer computes the WireGuard public key from the
// identity alone: the key in the tunnel is the identity, not something an
// announcement asserts about it. The private half is what Ed25519 itself
// uses as the secret scalar (the clamped first half of SHA-512 of the seed);
// the public half is the same point written in Montgomery form. Using one
// key pair for Ed25519 signatures and X25519 key agreement is the
// construction studied by Thormarker (2021, "On using the same key pair for
// Ed25519 and an X25519 based KEM"), which finds it secure; signatures here
// are domain-separated (package identity) and WireGuard's Noise handshake
// never signs, so the two uses do not produce messages of each other's form.

// WireGuardPrivate returns the X25519 private key of an Ed25519 key.
func WireGuardPrivate(priv ed25519.PrivateKey) Key {
	h := sha512.Sum512(priv.Seed())
	var k Key
	copy(k[:], h[:32])
	k[0] &= 248
	k[31] &= 127
	k[31] |= 64
	return k
}

// ErrWeakKey is returned for an identity whose point is of small order: its
// Montgomery form would make every shared secret predictable.
var ErrWeakKey = errors.New("netid: identity key is of small order")

// WireGuardPublic returns the X25519 public key of an identity.
func WireGuardPublic(id identity.ID) (Key, error) {
	var k Key
	p, err := new(edwards25519.Point).SetBytes(id[:])
	if err != nil {
		return k, err
	}
	if new(edwards25519.Point).MultByCofactor(p).Equal(edwards25519.NewIdentityPoint()) == 1 {
		return k, ErrWeakKey
	}
	copy(k[:], p.BytesMontgomery())
	return k, nil
}
