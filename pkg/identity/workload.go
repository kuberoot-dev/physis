package identity

import (
	"crypto/ed25519"
	"encoding/base64"
	"fmt"
)

// A workload binding is the holder of an identity's key saying "pods that
// run as this ServiceAccount in this namespace act as me". The node network
// (package netid) binds the addresses of such pods to the identity, so that
// traffic to and from them can be authorised by identity.
//
// The proof names the namespace and the ServiceAccount, not a pod: pods come
// and go, and anyone allowed to create pods with that ServiceAccount in that
// namespace can already mount the namespace's Secrets, the identity's key
// among them, so a narrower proof would not narrow the trust.

// SignWorkload returns the proof that the holder of priv binds its identity
// to the pods of a ServiceAccount, in the base64 form kept in an annotation.
func SignWorkload(priv ed25519.PrivateKey, namespace, serviceAccount string) string {
	id := Of(priv)
	return base64.StdEncoding.EncodeToString(sign(priv, "workload-binding", id[:], []byte(namespace), []byte(serviceAccount)))
}

// VerifyWorkload checks a proof made by SignWorkload.
func VerifyWorkload(id ID, namespace, serviceAccount, proof string) error {
	sig, err := base64.StdEncoding.DecodeString(proof)
	if err != nil {
		return fmt.Errorf("identity: malformed workload proof: %w", err)
	}
	if !verify(id, "workload-binding", sig, id[:], []byte(namespace), []byte(serviceAccount)) {
		return fmt.Errorf("%w: workload proof of %s for %s/%s", ErrNotProven, id.Short(), namespace, serviceAccount)
	}
	return nil
}

// SignNode and VerifyNode sign and check a node's announcement of itself
// (package netid) under a purpose of their own, so that no other signature
// of the key can be passed off as one.
func SignNode(priv ed25519.PrivateKey, body []byte) []byte {
	return sign(priv, "node-announcement", body)
}

// VerifyNode checks a signature made by SignNode.
func VerifyNode(id ID, body, sig []byte) bool {
	return verify(id, "node-announcement", sig, body)
}
