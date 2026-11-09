package identity

import (
	"crypto/ed25519"
	"crypto/tls"
	"errors"
)

// SignFor signs parts for a purpose with domain separation: the signature
// is over a prefix naming the purpose and every part with its length, so a
// signature made for one purpose (a receipt, a relayed message, a submitted
// problem) is useless for any other. Other packages that sign with an
// identity key use it instead of signing raw bytes.
func SignFor(priv ed25519.PrivateKey, purpose string, parts ...[]byte) []byte {
	return sign(priv, purpose, parts...)
}

// VerifyFor checks a signature made by SignFor.
func VerifyFor(id ID, purpose string, sig []byte, parts ...[]byte) bool {
	return verify(id, purpose, sig, parts...)
}

// ServerTLS is the server side of the identity channel: it presents a
// certificate whose key is the identity key and requires the client to
// prove an identity (PeerOf reads it). Other services that speak the
// identity channel, such as the SVID issuer, use it.
func ServerTLS(priv ed25519.PrivateKey) (*tls.Config, error) { return serverTLS(priv, nil) }

// ClientTLS is the client side of the identity channel, pinned to the
// identity want.
func ClientTLS(priv ed25519.PrivateKey, want ID) (*tls.Config, error) {
	return clientTLS(priv, want, nil)
}

// PeerOf reads the identity a peer proved in a TLS 1.3 handshake of the
// identity channel: the key of its self-signed certificate.
func PeerOf(cs *tls.ConnectionState) (ID, error) {
	if cs == nil || len(cs.PeerCertificates) == 0 {
		return ID{}, errors.New("identity: peer presented no certificate")
	}
	return peerID([][]byte{cs.PeerCertificates[0].Raw})
}
