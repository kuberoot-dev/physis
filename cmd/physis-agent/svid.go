package main

import (
	"context"
	"crypto/ed25519"
	"flag"
	"log"

	"github.com/spiffe/go-spiffe/v2/bundle/x509bundle"
	"github.com/spiffe/go-spiffe/v2/spiffeid"
	"github.com/spiffe/go-spiffe/v2/svid/x509svid"

	"github.com/kuberoot-dev/physis/pkg/identity"
	"github.com/kuberoot-dev/physis/pkg/kube"
	"github.com/kuberoot-dev/physis/pkg/svid"
)

// The SPIFFE form of the agent's identities (docs/network.md, "SPIFFE").
// Off unless -svid-ca is set.
var (
	svidCA      = flag.String("svid-ca", "", "host:port of the trust domain's SVID issuer (physis-ca); empty: no SVIDs")
	svidCAID    = flag.String("svid-ca-id", "", "physis identity (physis:...) of the issuer, pinned in the handshake")
	trustDomain = flag.String("trust-domain", "physis.local", "SPIFFE trust domain of the issuer")
	svidDir     = flag.String("svid-dir", "", "write the substrate's SVID, its key and the trust bundle here as spiffe-helper does (svid.pem, svid_key.pem, svid_bundle.pem), rewritten on every rotation")
	workloadAPI = flag.String("workload-api", "", "serve the SPIFFE Workload API (X.509) on this unix socket: the substrate's SVID and those of the problems it runs")
	listenSVID  = flag.String("listen-svid", "", "also serve the identity endpoint's objects with plain SPIFFE mutual TLS on this address, for mesh clients")
)

// svidState is the agent's SPIFFE state.
type svidState struct {
	svids *svid.Source
	td    spiffeid.TrustDomain
	caID  identity.ID
}

// startSVID obtains and keeps the substrate's SVID, accepts SVID peers on
// the identity endpoint, and serves the SVIDs as asked.
func (a *agent) startSVID(ctx context.Context, priv ed25519.PrivateKey) {
	if *svidCA == "" {
		return
	}
	td, err := spiffeid.TrustDomainFromString(*trustDomain)
	if err != nil {
		log.Fatalf("-trust-domain: %v", err)
	}
	caID, err := identity.Parse(*svidCAID)
	if err != nil {
		log.Fatalf("-svid-ca-id: %v", err)
	}
	a.svid = &svidState{svids: svid.NewSource(), td: td, caID: caID}
	a.peers = svid.Mapper(a.svid.svids)
	go a.svid.svids.Keep(ctx, svid.KindSubstrate, a.fetchSVID(priv, svid.KindSubstrate, "", ""), log.Printf)
	if *svidDir != "" {
		go a.svid.svids.WriteOnChange(ctx, *svidDir, log.Printf)
	}
	if *workloadAPI != "" {
		if _, err := svid.ServeWorkloadAPI(*workloadAPI, a.svid.svids); err != nil {
			log.Fatalf("workload API: %v", err)
		}
		log.Printf("SPIFFE Workload API on %s", *workloadAPI)
	}
	if *listenSVID != "" {
		srv, _ := a.ownServer(priv)
		ln, err := svid.ServeSVID(srv, *listenSVID, a.svid.svids, td)
		if err != nil {
			log.Fatalf("-listen-svid: %v", err)
		}
		log.Printf("identity endpoint with SPIFFE mutual TLS on %s", ln.Addr())
	}
}

func (a *agent) fetchSVID(priv ed25519.PrivateKey, kind, ns, n string) svid.FetchFunc {
	return func(ctx context.Context) (*x509svid.SVID, *x509bundle.Bundle, error) {
		return svid.Fetch(ctx, priv, *svidCA, a.svid.caID, a.svid.td, kind, ns, n)
	}
}

// workloadSVID keeps the SVID of a problem while the agent runs it, and
// returns the function that drops it. The issuer gives it only to the
// substrate that claimed the problem.
func (a *agent) workloadSVID(ctx context.Context, p *kube.Problem) func() {
	if a.svid == nil || a.priv == nil {
		return func() {}
	}
	ctx, cancel := context.WithCancel(ctx)
	key := "workload/" + p.Meta.Namespace + "/" + p.Meta.Name
	go a.svid.svids.Keep(ctx, key, a.fetchSVID(a.priv, svid.KindWorkload, p.Meta.Namespace, p.Meta.Name), log.Printf)
	return cancel
}
