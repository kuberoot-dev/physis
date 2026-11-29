package locate

import (
	"fmt"
	"sort"
	"time"

	"github.com/kuberoot-dev/physis/pkg/identity"
)

// Status of an attestation.
const (
	// Attested: the feasible region lies inside the declared zone.
	Attested = "Attested"
	// Refuted: the feasible region lies outside the declared zone; the
	// substrate is not where it says.
	Refuted = "Refuted"
	// Inconclusive: the region reaches outside the zone; closer anchors or
	// faster paths would be needed to decide.
	Inconclusive = "Inconclusive"
	// Inconsistent: the discs have no common point, so some anchor's
	// position or measurement is wrong.
	Inconsistent = "Inconsistent"
	// Insufficient: too few valid, fresh measurements, or no outline for
	// the zone.
	Insufficient = "Insufficient"
)

// Policy is how measurements are judged.
type Policy struct {
	// MaxAge is how long a measurement counts (default 1 h); an
	// attestation expires MaxAge after its oldest measurement.
	MaxAge time.Duration
	// MinAnchors is the number of distinct anchors required (default 1).
	MinAnchors int
	// StepKm is the resolution of the geometry (default 5 km).
	StepKm float64
	// Skew is how far in the future a measurement may be dated (default
	// 1 min), for clocks that disagree.
	Skew time.Duration
}

func (p Policy) withDefaults() Policy {
	if p.MaxAge <= 0 {
		p.MaxAge = time.Hour
	}
	if p.MinAnchors < 1 {
		p.MinAnchors = 1
	}
	if p.StepKm <= 0 {
		p.StepKm = 5
	}
	if p.Skew <= 0 {
		p.Skew = time.Minute
	}
	return p
}

// Verdict is the outcome of checking a substrate's declared zone.
type Verdict struct {
	Status       string `json:"status"`
	Zone         string `json:"zone"`
	Jurisdiction string `json:"jurisdiction,omitempty"`
	// Anchors are the names of the anchors whose measurements were used.
	Anchors []string `json:"anchors,omitempty"`
	// Confidence is the share of the anchors used without which the zone
	// would still be attested: 1 means no single anchor decides, so one
	// anchor that lies or colludes could not have made the attestation
	// alone; 0 means one anchor carries it. Zero unless Attested.
	Confidence float64 `json:"confidence"`
	// MarginKm is the least distance from the feasible region to the
	// zone's outline, when Attested.
	MarginKm float64 `json:"marginKm,omitempty"`
	// AttestedAt is the time of the oldest measurement used; the verdict
	// holds until Expires.
	AttestedAt time.Time `json:"attestedAt,omitzero"`
	Expires    time.Time `json:"expires,omitzero"`
	Discs      []Disc    `json:"discs,omitempty"`
	// Reasons say why measurements were not used, and what decided.
	Reasons []string `json:"reasons,omitempty"`
}

// Fresh says whether the verdict is Attested and not expired at now.
func (v *Verdict) Fresh(now time.Time) bool {
	return v.Status == Attested && now.Before(v.Expires)
}

// Check decides whether the target's declared zone is attested by the
// measurements. Anchors must be verified declarations (Anchor.Verify);
// measurements from other identities, of other targets, that do not
// verify, or that are not fresh are not used, and of several from one
// anchor the newest is used.
func Check(target identity.ID, zone string, ms []*Measurement, anchors []*Anchor, zones Zones, now time.Time, pol Policy) Verdict {
	pol = pol.withDefaults()
	v := Verdict{Zone: zone}
	z, ok := zones[zone]
	if !ok {
		v.Status = Insufficient
		v.Reasons = append(v.Reasons, fmt.Sprintf("no outline for zone %q", zone))
		return v
	}
	v.Jurisdiction = z.Jurisdiction
	byID := map[identity.ID]*Anchor{}
	for _, a := range anchors {
		if id, err := identity.Parse(a.Identity); err == nil {
			byID[id] = a
		}
	}
	newest := map[identity.ID]*Measurement{}
	for _, m := range ms {
		a := byID[m.Anchor]
		switch {
		case a == nil:
			v.Reasons = append(v.Reasons, fmt.Sprintf("measurement by %s: not a trusted anchor", m.Anchor.Short()))
		case m.Target != target:
			v.Reasons = append(v.Reasons, fmt.Sprintf("measurement by %s: of %s, not of %s", a.Name, m.Target.Short(), target.Short()))
		case m.Verify() != nil:
			v.Reasons = append(v.Reasons, fmt.Sprintf("measurement by %s: %v", a.Name, m.Verify()))
		case m.At.Before(now.Add(-pol.MaxAge)):
			v.Reasons = append(v.Reasons, fmt.Sprintf("measurement by %s: taken %s, older than %v", a.Name, m.At.Format(time.RFC3339), pol.MaxAge))
		case m.At.After(now.Add(pol.Skew)):
			v.Reasons = append(v.Reasons, fmt.Sprintf("measurement by %s: dated in the future, %s", a.Name, m.At.Format(time.RFC3339)))
		default:
			if o := newest[m.Anchor]; o == nil || m.At.After(o.At) {
				newest[m.Anchor] = m
			}
		}
	}
	if len(newest) < pol.MinAnchors {
		v.Status = Insufficient
		v.Reasons = append(v.Reasons, fmt.Sprintf("%d valid fresh measurements from distinct anchors, %d required", len(newest), pol.MinAnchors))
		return v
	}
	type used struct {
		a *Anchor
		m *Measurement
	}
	var us []used
	for id, m := range newest {
		us = append(us, used{byID[id], m})
	}
	sort.Slice(us, func(i, j int) bool { return us[i].a.Name < us[j].a.Name })
	region := make(Region, len(us))
	for i, u := range us {
		region[i] = u.m.Disc(u.a)
		v.Anchors = append(v.Anchors, u.a.Name)
		if v.AttestedAt.IsZero() || u.m.At.Before(v.AttestedAt) {
			v.AttestedAt = u.m.At
		}
	}
	v.Discs = region
	rel, margin := region.Relate(z, pol.StepKm)
	switch rel {
	case Empty:
		v.Status = Inconsistent
		v.Reasons = append(v.Reasons, "the discs of the anchors have no common point: an anchor's position or measurement is wrong")
		return v
	case Outside:
		v.Status = Refuted
		v.Reasons = append(v.Reasons, fmt.Sprintf("every point the measurements allow is outside %s", zone))
		return v
	case Straddles:
		v.Status = Inconclusive
		v.Reasons = append(v.Reasons, fmt.Sprintf("the measurements allow points outside %s", zone))
		return v
	}
	v.Status, v.MarginKm, v.Expires = Attested, margin, v.AttestedAt.Add(pol.MaxAge)
	// Leave one out: does any single anchor decide?
	if len(region) > 1 {
		kept := 0
		for i := range region {
			rest := append(append(Region{}, region[:i]...), region[i+1:]...)
			if r, _ := rest.Relate(z, pol.StepKm); r == Inside {
				kept++
			}
		}
		v.Confidence = float64(kept) / float64(len(region))
	}
	v.Reasons = append(v.Reasons, fmt.Sprintf("the region allowed by %d anchors is inside %s, %.0f km from its outline", len(region), zone, margin))
	return v
}
