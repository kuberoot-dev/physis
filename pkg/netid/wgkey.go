package netid

import (
	"crypto/ed25519"
	"encoding/base64"
	"fmt"

	"github.com/kuberoot-dev/physis/pkg/identity"
)

// Key is a WireGuard (Curve25519) key.
type Key [32]byte

// String is the base64 form WireGuard tools use.
func (k Key) String() string { return base64.StdEncoding.EncodeToString(k[:]) }

// The tunnel key of a node is its identity's box key (identity.BoxKeyOf):
// the X25519 key every identity already derives from its seed and
// publishes signed by the identity key, which the relay seals messages to.
// Ed25519 signs and X25519 agrees on secrets; keeping them two keys, the
// second derived from the first's seed, leaves one secret to keep and no
// key used for both. A node announces its box key with that signature, and
// a peer accepts the key only if the identity signed it.

// WireGuardPrivate returns the tunnel's private key: the identity's box
// key, clamped the way WireGuard stores keys (the public key is the same).
func WireGuardPrivate(priv ed25519.PrivateKey) Key {
	var k Key
	copy(k[:], identity.BoxKeyOf(priv).Bytes())
	k[0] &= 248
	k[31] &= 127
	k[31] |= 64
	return k
}

// WireGuardPublic checks a published box key against the identity that
// must have signed it and returns it as a tunnel key.
func WireGuardPublic(id identity.ID, boxKeyHex, sigHex string) (Key, error) {
	var k Key
	pub, err := identity.VerifyBoxKey(id, boxKeyHex, sigHex)
	if err != nil {
		return k, err
	}
	copy(k[:], pub.Bytes())
	if k == (Key{}) {
		return k, fmt.Errorf("netid: zero tunnel key of %s", id.Short())
	}
	return k, nil
}

// boxKey returns the published form of a node's box key.
func boxKey(priv ed25519.PrivateKey) (string, string) { return identity.PublishBoxKey(priv) }
