// Command physis-ca is the SPIFFE certificate authority of a physis trust
// domain. It issues short-lived X.509-SVIDs (package svid) to physis
// identities over the identity channel: an agent proves its identity key
// in the TLS 1.3 handshake, and the CA decides from the API what that
// identity may hold:
//
//	spiffe://<td>/substrate/<addr>     the identity of a live Substrate
//	spiffe://<td>/agent/<addr>         a key some valid mandate delegates to
//	spiffe://<td>/workload/<ns>/<name> the substrate running that Problem
//	spiffe://<td>/mandate/<ns>/<name>  the mandate's principal or a delegate
//
// It publishes the trust bundle, its own physis identity and its endpoint
// in the ConfigMap -bundle-configmap, so meshes can trust the domain and
// agents can pin the CA. The CA key and certificate live in -ca-dir.
package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"flag"
	"log"
	"os"
	"path/filepath"
	"time"

	"github.com/spiffe/go-spiffe/v2/spiffeid"

	"github.com/kuberoot-dev/physis/pkg/identity"
	"github.com/kuberoot-dev/physis/pkg/kube"
	"github.com/kuberoot-dev/physis/pkg/svid"
)

var (
	kubeconfig  = flag.String("kubeconfig", "", "kubeconfig (empty: in-cluster)")
	trustDomain = flag.String("trust-domain", "physis.local", "SPIFFE trust domain")
	caDir       = flag.String("ca-dir", "/ca", "directory of the CA key and certificate (created when empty)")
	caValidity  = flag.Duration("ca-validity", 365*24*time.Hour, "validity of a new CA certificate")
	stateDir    = flag.String("state", "/state", "directory of the issuer's own physis identity key")
	listen      = flag.String("listen", ":7450", "address of the issuing endpoint (identity channel)")
	advertise   = flag.String("advertise", os.Getenv("PHYSIS_ADVERTISE"), "host:port published as the issuer's endpoint")
	ttl         = flag.Duration("ttl", time.Hour, "lifetime of an issued SVID")
	staleAfter  = flag.Duration("stale-after", 60*time.Second, "a substrate silent this long gets no SVID")
	namespace   = flag.String("namespace", envOr("POD_NAMESPACE", "physis-system"), "namespace of the principals and of the bundle ConfigMap")
	bundleCM    = flag.String("bundle-configmap", "physis-trust-bundle", "ConfigMap the trust bundle is published in")
	keySecret   = flag.String("key-secret", "", "Secret of -namespace keeping the CA key and certificate and the issuer's identity key, so that they outlive the pod (empty: only -ca-dir and -state)")
)

func envOr(k, d string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return d
}

// identityKey loads or makes the issuer's own Ed25519 identity.
func identityKey() ed25519.PrivateKey {
	p := filepath.Join(*stateDir, "ca-identity.key")
	if b, err := os.ReadFile(p); err == nil && len(b) == ed25519.PrivateKeySize {
		return ed25519.PrivateKey(b)
	}
	_, k, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		log.Fatal(err)
	}
	if err := os.MkdirAll(*stateDir, 0o700); err != nil {
		log.Fatal(err)
	}
	if err := os.WriteFile(p, k, 0o600); err != nil {
		log.Fatal(err)
	}
	return k
}

func main() {
	flag.Parse()
	td, err := spiffeid.TrustDomainFromString(*trustDomain)
	if err != nil {
		log.Fatal(err)
	}
	c, err := kube.New(*kubeconfig)
	if err != nil {
		log.Fatal(err)
	}
	kept := false
	if *keySecret != "" {
		if kept, err = restoreKept(context.Background(), c, *namespace, *keySecret); err != nil {
			log.Fatal(err)
		}
	}
	ca, err := svid.LoadOrCreateCA(*caDir, td, *caValidity)
	if err != nil {
		log.Fatal(err)
	}
	key := identityKey()
	if *keySecret != "" && !kept {
		if err := saveKept(context.Background(), c, *namespace, *keySecret); err != nil {
			// Another start won: exit, and come back with its CA.
			log.Fatalf("keeping the CA in secret %s/%s: %v", *namespace, *keySecret, err)
		}
		log.Printf("CA and issuer identity kept in secret %s/%s", *namespace, *keySecret)
	}
	is := &svid.Issuer{CA: ca, Key: key, TTL: *ttl, Logf: log.Printf,
		Auth: &authorizer{c: c, ns: *namespace, staleAfter: *staleAfter}}
	ln, err := is.Start(*listen)
	if err != nil {
		log.Fatal(err)
	}
	addr := *advertise
	if addr == "" {
		addr = ln.Addr()
	}
	log.Printf("trust domain %s: CA %s, issuer %s on %s", td, ca.Cert.Subject.CommonName, identity.Of(key), addr)
	ctx := context.Background()
	for {
		if err := publish(ctx, c, *namespace, *bundleCM, ca, identity.Of(key), addr); err != nil {
			log.Printf("publish bundle: %v", err)
		}
		time.Sleep(time.Minute)
	}
}
