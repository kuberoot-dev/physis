// Package svid gives physis identities a form existing service meshes
// understand: SPIFFE IDs and X.509-SVIDs.
//
// A physis identity is self-certifying: the address carries the whole
// Ed25519 key, and a peer proves it by signing the TLS handshake with it.
// Meshes (Envoy, Istio, Linkerd, SPIRE-based setups) do not check that;
// they check that a certificate chains to a trust bundle and carries a
// SPIFFE ID in its URI SAN. This package maps one to the other:
//
//	substrate  physis:<addr>        spiffe://<td>/substrate/<addr>
//	agent key  physis:<addr>        spiffe://<td>/agent/<addr>      (a delegate that submits work)
//	workload   namespace/problem    spiffe://<td>/workload/<namespace>/<problem>
//	mandate    namespace/mandate    spiffe://<td>/mandate/<namespace>/<mandate>
//
// A trust domain's CA (CA, cmd/physis-ca) issues short-lived X.509-SVIDs
// for them over the identity channel: the caller proves its physis
// identity in the TLS handshake, and the CA issues only what that identity
// is entitled to (Authorizer). The SVID's key is a fresh ECDSA P-256 key
// made by the holder; the identity key never leaves the agent. An agent
// keeps its SVIDs fresh, writes them to files as spiffe-helper does, serves
// them on the SPIFFE Workload API, and accepts peers that present SVIDs of
// its trust domain on its identity endpoint (Mapper).
package svid

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spiffe/go-spiffe/v2/bundle/x509bundle"
	"github.com/spiffe/go-spiffe/v2/spiffeid"
	"github.com/spiffe/go-spiffe/v2/svid/x509svid"

	"github.com/kuberoot-dev/physis/pkg/identity"
)

// Kinds of SPIFFE IDs physis issues: the first segment of the path.
const (
	KindSubstrate = "substrate"
	KindAgent     = "agent"
	KindWorkload  = "workload"
	KindMandate   = "mandate"
)

func addr(id identity.ID) string { return strings.TrimPrefix(id.String(), identity.Scheme) }

// SubstrateID is the SPIFFE ID of a substrate's identity.
func SubstrateID(td spiffeid.TrustDomain, id identity.ID) (spiffeid.ID, error) {
	return spiffeid.FromSegments(td, KindSubstrate, addr(id))
}

// AgentID is the SPIFFE ID of an agent's key that submits work under a
// mandate.
func AgentID(td spiffeid.TrustDomain, id identity.ID) (spiffeid.ID, error) {
	return spiffeid.FromSegments(td, KindAgent, addr(id))
}

// WorkloadID is the SPIFFE ID of a problem.
func WorkloadID(td spiffeid.TrustDomain, namespace, problem string) (spiffeid.ID, error) {
	return spiffeid.FromSegments(td, KindWorkload, namespace, problem)
}

// MandateID is the SPIFFE ID of a mandate.
func MandateID(td spiffeid.TrustDomain, namespace, mandate string) (spiffeid.ID, error) {
	return spiffeid.FromSegments(td, KindMandate, namespace, mandate)
}

// IdentityOf maps a SPIFFE ID of a substrate or an agent key back to the
// physis identity; other kinds name no key.
func IdentityOf(sid spiffeid.ID) (identity.ID, error) {
	seg := strings.Split(strings.TrimPrefix(sid.Path(), "/"), "/")
	if len(seg) != 2 || (seg[0] != KindSubstrate && seg[0] != KindAgent) {
		return identity.ID{}, fmt.Errorf("svid: %s names no physis identity", sid)
	}
	return identity.Parse(identity.Scheme + seg[1])
}

// CA is a trust domain's certificate authority.
type CA struct {
	TrustDomain spiffeid.TrustDomain
	Key         crypto.Signer
	Cert        *x509.Certificate
}

func serial() (*big.Int, error) { return rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127)) }

// NewCA makes a CA for the trust domain with a fresh ECDSA P-256 key and
// a self-signed certificate valid for validity. Its certificate carries
// the trust domain's SPIFFE ID, as the X.509-SVID specification allows for
// signing certificates.
func NewCA(td spiffeid.TrustDomain, validity time.Duration, now time.Time) (*CA, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	sn, err := serial()
	if err != nil {
		return nil, err
	}
	u, _ := url.Parse(td.IDString())
	tmpl := &x509.Certificate{
		SerialNumber:          sn,
		Subject:               pkix.Name{Organization: []string{"physis"}, CommonName: "physis trust domain " + td.Name()},
		URIs:                  []*url.URL{u},
		NotBefore:             now.Add(-time.Minute),
		NotAfter:              now.Add(validity),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, key.Public(), key)
	if err != nil {
		return nil, err
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, err
	}
	return &CA{TrustDomain: td, Key: key, Cert: cert}, nil
}

// LoadOrCreateCA keeps a CA in dir (ca.key, ca.crt), making one when there
// is none.
func LoadOrCreateCA(dir string, td spiffeid.TrustDomain, validity time.Duration) (*CA, error) {
	kp, cp := filepath.Join(dir, "ca.key"), filepath.Join(dir, "ca.crt")
	kb, kerr := os.ReadFile(kp)
	cb, cerr := os.ReadFile(cp)
	if kerr == nil && cerr == nil {
		kd, _ := pem.Decode(kb)
		cd, _ := pem.Decode(cb)
		if kd == nil || cd == nil {
			return nil, errors.New("svid: malformed CA files")
		}
		k, err := x509.ParsePKCS8PrivateKey(kd.Bytes)
		if err != nil {
			return nil, err
		}
		c, err := x509.ParseCertificate(cd.Bytes)
		if err != nil {
			return nil, err
		}
		signer, ok := k.(crypto.Signer)
		if !ok {
			return nil, errors.New("svid: CA key cannot sign")
		}
		if len(c.URIs) != 1 || c.URIs[0].String() != td.IDString() {
			return nil, fmt.Errorf("svid: the CA in %s is not of trust domain %s", dir, td)
		}
		return &CA{TrustDomain: td, Key: signer, Cert: c}, nil
	}
	ca, err := NewCA(td, validity, time.Now())
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	kd, err := x509.MarshalPKCS8PrivateKey(ca.Key)
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(kp, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: kd}), 0o600); err != nil {
		return nil, err
	}
	return ca, os.WriteFile(cp, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ca.Cert.Raw}), 0o644)
}

// Bundle is the trust bundle of the CA's trust domain.
func (ca *CA) Bundle() *x509bundle.Bundle {
	return x509bundle.FromX509Authorities(ca.TrustDomain, []*x509.Certificate{ca.Cert})
}

// BundlePEM is the bundle as PEM certificates, the form spiffe-helper
// writes and meshes read.
func (ca *CA) BundlePEM() []byte {
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ca.Cert.Raw})
}

// Issue signs an X.509-SVID for sid over the holder's public key, valid
// for ttl from now and never beyond the CA's own certificate. It has
// exactly one URI SAN, is not a CA, and may serve both ends of mutual TLS.
func (ca *CA) Issue(sid spiffeid.ID, pub crypto.PublicKey, ttl time.Duration, now time.Time) ([]*x509.Certificate, error) {
	if !sid.MemberOf(ca.TrustDomain) {
		return nil, fmt.Errorf("svid: %s is not in trust domain %s", sid, ca.TrustDomain)
	}
	sn, err := serial()
	if err != nil {
		return nil, err
	}
	notAfter := now.Add(ttl)
	if notAfter.After(ca.Cert.NotAfter) {
		notAfter = ca.Cert.NotAfter
	}
	u := sid.URL()
	tmpl := &x509.Certificate{
		SerialNumber:          sn,
		Subject:               pkix.Name{Organization: []string{"physis"}},
		URIs:                  []*url.URL{u},
		NotBefore:             now.Add(-30 * time.Second),
		NotAfter:              notAfter,
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageKeyAgreement,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca.Cert, pub, ca.Key)
	if err != nil {
		return nil, err
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, err
	}
	return []*x509.Certificate{leaf}, nil
}

// NewKey makes the private key of an SVID.
func NewKey() (*ecdsa.PrivateKey, error) { return ecdsa.GenerateKey(elliptic.P256(), rand.Reader) }

// Mapper accepts peers that present an X.509-SVID of a substrate or an
// agent key of the bundle's trust domain, verified with go-spiffe against
// the bundle, and maps it back to the physis identity named in it. Plug it
// into identity.Server.Peers and identity.Client.Peers.
//
// Accepting an SVID means trusting the trust domain's CA to have checked
// that its holder is the identity it names, as cmd/physis-ca does over the
// identity channel; a self-signed identity certificate needs no such
// trust. Both are accepted side by side.
func Mapper(bundles x509bundle.Source) identity.PeerMapper {
	return func(raw [][]byte) (identity.ID, error) {
		sid, _, err := x509svid.ParseAndVerify(raw, bundles)
		if err != nil {
			return identity.ID{}, fmt.Errorf("svid: %w", err)
		}
		return IdentityOf(sid)
	}
}
