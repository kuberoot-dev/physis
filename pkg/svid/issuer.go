package svid

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"time"

	"github.com/spiffe/go-spiffe/v2/bundle/x509bundle"
	"github.com/spiffe/go-spiffe/v2/spiffeid"
	"github.com/spiffe/go-spiffe/v2/svid/x509svid"

	"github.com/kuberoot-dev/physis/pkg/identity"
)

// The CA issues SVIDs over the identity channel: TLS 1.3 in which the
// caller proves its physis identity with its key (package identity). That
// proof is what the CA relies on; the request names only what the caller
// wants and carries a certificate request signed by the SVID's new key.
// The caller in turn pins the CA's physis identity, so the bundle it
// receives comes from the CA it meant, with no trust on first use.

// Path of the issuing endpoint.
const issuePath = "/physis/v1/svid"

// Request asks for an SVID. For a substrate or an agent the SPIFFE ID is
// the caller's own, so the request cannot name anyone else's; for a
// workload or a mandate it names the object.
type Request struct {
	Kind      string `json:"kind"`
	Namespace string `json:"namespace,omitempty"`
	Name      string `json:"name,omitempty"`
	// CSR is a PKCS#10 request (DER) signed by the SVID's private key, so
	// the CA knows the caller holds it.
	CSR []byte `json:"csr"`
}

// Response is an issued SVID and the trust bundle it verifies against.
type Response struct {
	SPIFFEID string    `json:"spiffeID"`
	Chain    [][]byte  `json:"chain"`
	Bundle   [][]byte  `json:"bundle"`
	Expires  time.Time `json:"expires"`
}

// ErrNotEntitled is returned when the caller may not hold the SVID asked.
var ErrNotEntitled = errors.New("svid: not entitled")

// Authorizer decides whether a caller, authenticated by its physis
// identity, may hold an SVID: a substrate's when a live substrate holds
// the identity; an agent's when a valid mandate delegates to it; a
// workload's when the caller's substrate is running the problem; a
// mandate's when the caller is the mandate's principal or a delegate.
type Authorizer interface {
	Authorize(ctx context.Context, caller identity.ID, kind, namespace, name string) error
}

// AuthorizerFunc adapts a function.
type AuthorizerFunc func(ctx context.Context, caller identity.ID, kind, namespace, name string) error

func (f AuthorizerFunc) Authorize(ctx context.Context, caller identity.ID, kind, namespace, name string) error {
	return f(ctx, caller, kind, namespace, name)
}

// Issuer serves the CA on the identity channel.
type Issuer struct {
	CA *CA
	// Key is the CA service's own physis identity, which callers pin.
	Key  ed25519.PrivateKey
	Auth Authorizer
	// TTL of an SVID (default 1 h).
	TTL  time.Duration
	Now  func() time.Time
	Logf func(format string, args ...any)
}

func (is *Issuer) now() time.Time {
	if is.Now != nil {
		return is.Now()
	}
	return time.Now()
}

func (is *Issuer) logf(format string, args ...any) {
	if is.Logf != nil {
		is.Logf(format, args...)
	}
}

// spiffeIDFor is the SPIFFE ID a request asks for.
func spiffeIDFor(td spiffeid.TrustDomain, caller identity.ID, r *Request) (spiffeid.ID, error) {
	switch r.Kind {
	case KindSubstrate:
		return SubstrateID(td, caller)
	case KindAgent:
		return AgentID(td, caller)
	case KindWorkload:
		return WorkloadID(td, r.Namespace, r.Name)
	case KindMandate:
		return MandateID(td, r.Namespace, r.Name)
	}
	return spiffeid.ID{}, fmt.Errorf("svid: unknown kind %q", r.Kind)
}

// Issue decides and signs one request of an authenticated caller.
func (is *Issuer) Issue(ctx context.Context, caller identity.ID, r *Request) (*Response, error) {
	sid, err := spiffeIDFor(is.CA.TrustDomain, caller, r)
	if err != nil {
		return nil, err
	}
	csr, err := x509.ParseCertificateRequest(r.CSR)
	if err != nil {
		return nil, fmt.Errorf("svid: certificate request: %w", err)
	}
	if err := csr.CheckSignature(); err != nil {
		return nil, fmt.Errorf("svid: certificate request not signed by its key: %w", err)
	}
	if _, ok := csr.PublicKey.(ed25519.PublicKey); ok {
		// An SVID over an Ed25519 key would read as a self-signed identity
		// certificate of that key; SVID keys are ECDSA.
		return nil, errors.New("svid: SVID keys must not be Ed25519")
	}
	if err := is.Auth.Authorize(ctx, caller, r.Kind, r.Namespace, r.Name); err != nil {
		return nil, fmt.Errorf("%w: %s for %s: %v", ErrNotEntitled, sid, caller.Short(), err)
	}
	ttl := is.TTL
	if ttl <= 0 {
		ttl = time.Hour
	}
	chain, err := is.CA.Issue(sid, csr.PublicKey, ttl, is.now())
	if err != nil {
		return nil, err
	}
	resp := &Response{SPIFFEID: sid.String(), Expires: chain[0].NotAfter, Bundle: [][]byte{is.CA.Cert.Raw}}
	for _, c := range chain {
		resp.Chain = append(resp.Chain, c.Raw)
	}
	is.logf("svid: issued %s to %s until %s", sid, caller.Short(), resp.Expires.Format(time.RFC3339))
	return resp, nil
}

// Handler serves POST /physis/v1/svid to callers on the identity channel.
func (is *Issuer) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+issuePath, func(w http.ResponseWriter, r *http.Request) {
		caller, err := identity.PeerOf(r.TLS)
		if err != nil {
			http.Error(w, err.Error(), http.StatusUnauthorized)
			return
		}
		var req Request
		if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		resp, err := is.Issue(r.Context(), caller, &req)
		if err != nil {
			is.logf("svid: refused %s: %v", caller.Short(), err)
			code := http.StatusBadRequest
			if errors.Is(err, ErrNotEntitled) {
				code = http.StatusForbidden
			}
			http.Error(w, err.Error(), code)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(resp)
	})
	return mux
}

// Listener is a running issuer.
type Listener struct {
	srv *http.Server
	ln  net.Listener
}

// Addr is the bound address.
func (l *Listener) Addr() string { return l.ln.Addr().String() }

// Close stops the issuer.
func (l *Listener) Close() error { return l.srv.Close() }

// Start serves the issuer on addr.
func (is *Issuer) Start(addr string) (*Listener, error) {
	cfg, err := identity.ServerTLS(is.Key)
	if err != nil {
		return nil, err
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, err
	}
	srv := &http.Server{Handler: is.Handler(), ReadHeaderTimeout: 10 * time.Second, ErrorLog: log.New(io.Discard, "", 0)}
	go srv.Serve(tls.NewListener(ln, cfg))
	return &Listener{srv: srv, ln: ln}, nil
}

// Fetch asks the CA at addr, whose physis identity is ca, for an SVID with
// a fresh key, as the identity priv. It checks the answer with go-spiffe:
// the chain verifies against the bundle the CA sent, and names the SPIFFE
// ID asked for.
func Fetch(ctx context.Context, priv ed25519.PrivateKey, addr string, ca identity.ID, td spiffeid.TrustDomain, kind, namespace, name string) (*x509svid.SVID, *x509bundle.Bundle, error) {
	want, err := spiffeIDFor(td, identity.Of(priv), &Request{Kind: kind, Namespace: namespace, Name: name})
	if err != nil {
		return nil, nil, err
	}
	key, err := NewKey()
	if err != nil {
		return nil, nil, err
	}
	csr, err := x509.CreateCertificateRequest(nil, &x509.CertificateRequest{URIs: nil}, key)
	if err != nil {
		return nil, nil, err
	}
	body, _ := json.Marshal(&Request{Kind: kind, Namespace: namespace, Name: name, CSR: csr})
	cfg, err := identity.ClientTLS(priv, ca)
	if err != nil {
		return nil, nil, err
	}
	hc := &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{TLSClientConfig: cfg, DisableKeepAlives: true}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://"+addr+issuePath, bytes.NewReader(body))
	if err != nil {
		return nil, nil, err
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		err := fmt.Errorf("svid: CA refused: %s", bytes.TrimSpace(b))
		if resp.StatusCode == http.StatusForbidden {
			err = fmt.Errorf("%w: %s", ErrNotEntitled, bytes.TrimSpace(b))
		}
		return nil, nil, err
	}
	var r Response
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, nil, err
	}
	var auth []*x509.Certificate
	for _, d := range r.Bundle {
		c, err := x509.ParseCertificate(d)
		if err != nil {
			return nil, nil, err
		}
		auth = append(auth, c)
	}
	bundle := x509bundle.FromX509Authorities(td, auth)
	sid, chains, err := x509svid.ParseAndVerify(r.Chain, bundle)
	if err != nil {
		return nil, nil, err
	}
	if sid != want {
		return nil, nil, fmt.Errorf("svid: CA issued %s, asked for %s", sid, want)
	}
	return &x509svid.SVID{ID: sid, Certificates: chains[0][:len(r.Chain)], PrivateKey: key}, bundle, nil
}
