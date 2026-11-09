package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"time"

	"github.com/kuberoot-dev/physis/pkg/identity"
	"github.com/kuberoot-dev/physis/pkg/kube"
	"github.com/kuberoot-dev/physis/pkg/locate"
	"github.com/kuberoot-dev/physis/pkg/plan"
)

// Location attestation (docs/network.md). A problem with
// spec.attestedLocation is planned only on substrates whose declared zone
// is attested by delay measurements from anchors the operators declared.
// The scheduler checks the measurements itself, against the anchors and
// principals of -system-namespace; the status of an Attestation is not
// read.
var (
	zonesFile        = flag.String("zones", "", "GeoJSON file of zone outlines added to the built-in ones (docs/network.md, \"Location attestation\")")
	attestMaxAge     = flag.Duration("attestation-max-age", time.Hour, "how long a location measurement counts")
	attestMinAnchors = flag.Int("attestation-min-anchors", 2, "distinct anchors a location attestation needs")
	attestMinConf    = flag.Float64("attestation-min-confidence", 0, "least confidence (share of anchors that can each be dropped) of an attestation")
)

func (s *scheduler) locator() *locate.Source {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.loc == nil {
		zones, err := locate.LoadZones(*zonesFile)
		if err != nil {
			log.Printf("zones: %v (built-in zones only)", err)
			zones = locate.BuiltinZones()
		}
		s.loc = &locate.Source{C: s.c, Namespace: *systemNS, Zones: zones,
			Policy: locate.Policy{MaxAge: *attestMaxAge, MinAnchors: *attestMinAnchors}}
	}
	return s.loc
}

// withAttestations returns copies of the live substrates marked attested
// or not, with the reason.
func (s *scheduler) withAttestations(ctx context.Context, live []*plan.Substrate, subs []*kube.Substrate, now time.Time) []*plan.Substrate {
	src := s.locator()
	src.Now = func() time.Time { return now }
	byName := map[string]*kube.Substrate{}
	for _, sub := range subs {
		byName[sub.Meta.Name] = sub
	}
	out := make([]*plan.Substrate, len(live))
	for i, l := range live {
		c := *l
		out[i] = &c
		sub := byName[l.Name]
		rec, ok := identity.Record{}, false
		if sub != nil {
			rec, ok = identity.RecordOf(sub.Meta.Name, sub.Spec, sub.Status)
		}
		if !ok {
			c.NotAttested = "no identity to measure"
			continue
		}
		v, err := src.Verdict(ctx, rec)
		if err != nil {
			c.NotAttested = err.Error()
			continue
		}
		if err := v.Proves(rec.Zone, rec.Jurisdiction, now); err != nil {
			c.NotAttested = err.Error()
			continue
		}
		if v.Confidence < *attestMinConf {
			c.NotAttested = fmt.Sprintf("attested with confidence %.2f, under the required %.2f", v.Confidence, *attestMinConf)
			continue
		}
		c.Attested = true
	}
	return out
}
