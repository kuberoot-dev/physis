package main

import (
	"context"
	"crypto/ed25519"
	"flag"
	"log"
	"time"

	"github.com/kuberoot-dev/physis/pkg/identity"
	"github.com/kuberoot-dev/physis/pkg/locate"
)

// Location attestation (docs/network.md). All off by default.
//
// -locatable makes the identity endpoint answer anchors' location
// challenges. -anchor makes this agent an anchor: every -anchor-interval it
// measures the substrates that publish a direct endpoint and keeps its
// latest signed measurement of each in their Attestation objects; its
// position is what an operator declared for its identity in the ConfigMap
// "anchors". -require-attested makes the identity endpoint send data (by
// the direct channel, the relay and bundles) only to receivers whose
// declared zone and jurisdiction are attested.
var (
	locatable       = flag.Bool("locatable", false, "answer location challenges on the identity endpoint (-listen), so anchors can attest this substrate's zone")
	anchorOn        = flag.Bool("anchor", false, "act as a location anchor: measure the round trip to every substrate with a direct endpoint and record it in its Attestation")
	anchorInterval  = flag.Duration("anchor-interval", 10*time.Minute, "how often an anchor measures")
	anchorProbes    = flag.Int("anchor-probes", 10, "challenges per measurement; the fastest counts")
	requireAttested = flag.Bool("require-attested", false, "send data only to substrates whose declared zone and jurisdiction are attested by delay measurements")
	zonesFile       = flag.String("zones", "", "GeoJSON file of zone outlines added to the built-in ones")
	attestMaxAge    = flag.Duration("attestation-max-age", time.Hour, "how long a location measurement counts")
	attestMinAnch   = flag.Int("attestation-min-anchors", 2, "distinct anchors a location attestation needs")
)

// locator reads anchors, principals and attestations from the agent's
// namespace.
func (a *agent) locator() *locate.Source {
	if a.loc != nil {
		return a.loc
	}
	zones, err := locate.LoadZones(*zonesFile)
	if err != nil {
		log.Printf("zones: %v (built-in zones only)", err)
		zones = locate.BuiltinZones()
	}
	a.loc = &locate.Source{C: a.c, Namespace: a.mailbox().Namespace, Zones: zones,
		Policy: locate.Policy{MaxAge: *attestMaxAge, MinAnchors: *attestMinAnch}}
	return a.loc
}

// locateOptions applies -locatable and -require-attested to an identity
// endpoint.
func (a *agent) locateOptions(srv *identity.Server) {
	srv.AnswerLocate = *locatable
	if *requireAttested {
		srv.Attested = a.locator().Require
	}
}

// startAnchor starts the measuring loop of -anchor.
func (a *agent) startAnchor(priv ed25519.PrivateKey) {
	if !*anchorOn {
		return
	}
	an := &locate.Anchoring{Source: a.locator(), Key: priv, Probes: *anchorProbes, Logf: log.Printf,
		Client: &identity.Client{Key: priv, Resolver: &identity.Resolver{Dir: a.directory()}}}
	log.Printf("anchor %s measures every %v", identity.Of(priv), *anchorInterval)
	go func() {
		for {
			if !a.partitioned() {
				if n, err := an.Round(context.Background()); err != nil {
					log.Printf("anchor: %v", err)
				} else {
					log.Printf("anchor: recorded %d measurements", n)
				}
			}
			time.Sleep(*anchorInterval)
		}
	}()
}
