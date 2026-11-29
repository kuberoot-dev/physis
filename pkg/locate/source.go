package locate

import (
	"context"
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"

	v1 "github.com/kuberoot-dev/physis/api/v1alpha1"
	"github.com/kuberoot-dev/physis/pkg/identity"
	"github.com/kuberoot-dev/physis/pkg/kube"
)

// Where the trust comes from in a cluster. The ConfigMap "principals" of
// the system namespace maps people to their public keys (as for mandates);
// the ConfigMap "anchors" maps anchor names to their declarations (JSON of
// Anchor), each signed by one of those people. The measurements are in the
// Attestation objects. Whoever relies on an attestation reads all three
// and decides itself; the status of an Attestation is never trusted.

// ToRecord is the API form of a measurement.
func ToRecord(m *Measurement) v1.MeasurementRecord {
	return v1.MeasurementRecord{Anchor: m.Anchor.String(), Target: m.Target.String(), Nonce: hex.EncodeToString(m.Nonce[:]),
		Answer: m.Answer, RTTNanoseconds: int64(m.RTT), Probes: m.Probes, At: m.At.UTC(), Signature: m.Signature}
}

// FromRecord reads a measurement from its API form.
func FromRecord(r v1.MeasurementRecord) (*Measurement, error) {
	m := &Measurement{Answer: r.Answer, RTT: time.Duration(r.RTTNanoseconds), Probes: r.Probes, At: r.At, Signature: r.Signature}
	var err1, err2, err3 error
	m.Anchor, err1 = identity.Parse(r.Anchor)
	m.Target, err2 = identity.Parse(r.Target)
	err3 = m.Nonce.UnmarshalText([]byte(r.Nonce))
	if err := errors.Join(err1, err2, err3); err != nil {
		return nil, fmt.Errorf("locate: measurement record: %w", err)
	}
	return m, nil
}

// Source reads anchors, principals and measurements from the API and
// judges attestations. It caches what it read for CacheFor (default 10 s),
// since a sending agent asks once per range of a transfer.
type Source struct {
	C *kube.Client
	// Namespace holds the ConfigMaps principals and anchors.
	Namespace string
	Zones     Zones
	Policy    Policy
	CacheFor  time.Duration
	// Now is the clock (default time.Now).
	Now func() time.Time

	mu      sync.Mutex
	read    time.Time
	anchors []*Anchor
	atts    map[string]*kube.Attestation
}

func (s *Source) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

var configMaps = schema.GroupVersionResource{Version: "v1", Resource: "configmaps"}

func (s *Source) configMap(ctx context.Context, name string) (map[string]string, error) {
	cm, err := s.C.D.Resource(configMaps).Namespace(s.Namespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	data, _ := cm.Object["data"].(map[string]any)
	for k, v := range data {
		if str, ok := v.(string); ok {
			out[k] = str
		}
	}
	return out, nil
}

// Anchors reads and verifies the anchor declarations; declarations that do
// not verify are left out, and why is in the reasons.
func (s *Source) Anchors(ctx context.Context) ([]*Anchor, []string, error) {
	trusted, err := s.configMap(ctx, "principals")
	if err != nil {
		return nil, nil, fmt.Errorf("locate: principals: %w", err)
	}
	decls, err := s.configMap(ctx, "anchors")
	if err != nil {
		return nil, nil, fmt.Errorf("locate: anchors: %w", err)
	}
	names := make([]string, 0, len(decls))
	for n := range decls {
		names = append(names, n)
	}
	sort.Strings(names)
	var out []*Anchor
	var reasons []string
	now := s.now()
	for _, n := range names {
		a := &Anchor{}
		if err := json.Unmarshal([]byte(decls[n]), a); err != nil {
			reasons = append(reasons, fmt.Sprintf("anchor %s: %v", n, err))
			continue
		}
		if err := a.Verify(trusted, now); err != nil {
			reasons = append(reasons, err.Error())
			continue
		}
		out = append(out, a)
	}
	return out, reasons, nil
}

func (s *Source) load(ctx context.Context) ([]*Anchor, map[string]*kube.Attestation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cache := s.CacheFor
	if cache == 0 {
		cache = 10 * time.Second
	}
	if !s.read.IsZero() && s.now().Sub(s.read) < cache {
		return s.anchors, s.atts, nil
	}
	anchors, _, err := s.Anchors(ctx)
	if err != nil {
		return nil, nil, err
	}
	atts, err := s.C.ListAttestations(ctx)
	if err != nil {
		return nil, nil, err
	}
	s.read, s.anchors, s.atts = s.now(), anchors, atts
	return anchors, atts, nil
}

// Judge checks the declared zone of an identity against the measurements
// in an Attestation and the verified anchors.
func (s *Source) Judge(id identity.ID, zone string, att *kube.Attestation, anchors []*Anchor) Verdict {
	var ms []*Measurement
	var bad []string
	if att != nil {
		for _, r := range att.Spec.Measurements {
			m, err := FromRecord(r)
			if err != nil {
				bad = append(bad, err.Error())
				continue
			}
			ms = append(ms, m)
		}
	}
	zones := s.Zones
	if zones == nil {
		zones = BuiltinZones()
	}
	v := Check(id, zone, ms, anchors, zones, s.now(), s.Policy)
	if att == nil {
		v.Reasons = append([]string{"no Attestation"}, v.Reasons...)
	}
	v.Reasons = append(bad, v.Reasons...)
	return v
}

// Verdict judges the record of an identity, as the resolver gives it.
func (s *Source) Verdict(ctx context.Context, rec identity.Record) (Verdict, error) {
	anchors, atts, err := s.load(ctx)
	if err != nil {
		return Verdict{}, err
	}
	return s.Judge(rec.ID, rec.Zone, atts[rec.Substrate], anchors), nil
}

// Proves says whether the verdict attests the zone and jurisdiction a
// substrate declares, now. The jurisdiction attested is that of the zone's
// territory: an operator under another jurisdiction than the territory it
// runs in is not attested.
func (v *Verdict) Proves(zone, jurisdiction string, now time.Time) error {
	switch {
	case v.Status != Attested:
		return fmt.Errorf("zone %s not attested: %s (%s)", zone, v.Status, strings.Join(v.Reasons, "; "))
	case !now.Before(v.Expires):
		return fmt.Errorf("zone %s: the attestation expired at %s", zone, v.Expires.Format(time.RFC3339))
	case v.Zone != zone:
		return fmt.Errorf("attested zone %s, declared %s", v.Zone, zone)
	case jurisdiction != "" && v.Jurisdiction != jurisdiction:
		return fmt.Errorf("zone %s is attested, its territory is under %s, the substrate declares %s", zone, v.Jurisdiction, jurisdiction)
	}
	return nil
}

// Require is the sending policy's check (identity.Server.Attested): the
// receiver's declared zone and jurisdiction must be attested now.
func (s *Source) Require(ctx context.Context, rec identity.Record) error {
	v, err := s.Verdict(ctx, rec)
	if err != nil {
		return fmt.Errorf("location of %s unknown: %w", rec.Substrate, err)
	}
	if err := v.Proves(rec.Zone, rec.Jurisdiction, s.now()); err != nil {
		return fmt.Errorf("substrate %s: %w", rec.Substrate, err)
	}
	return nil
}

// Anchoring is an anchor's side: it measures substrates and keeps its
// latest measurement of each in their Attestations.
type Anchoring struct {
	Source *Source
	Client *identity.Client
	Key    ed25519.PrivateKey
	// Probes per measurement (default 5); the fastest counts.
	Probes int
	// Timeout bounds the measurement of one substrate (default 10 s), so
	// that an endpoint this anchor cannot reach does not hold up the
	// round; StaleAfter leaves out substrates silent for longer (default
	// 2 min); Parallel substrates are measured at once (default 8).
	// Measuring several at once can only add delay to a round trip, which
	// makes a disc larger, never smaller.
	Timeout, StaleAfter time.Duration
	Parallel            int
	Logf                func(format string, args ...any)
}

func (a *Anchoring) logf(format string, args ...any) {
	if a.Logf != nil {
		a.Logf(format, args...)
	}
}

// Round measures every other live substrate that publishes a direct
// endpoint and records the measurements; it returns how many it recorded.
// A substrate that cannot be measured (no endpoint, does not answer
// challenges in Timeout, answers wrongly) is logged and skipped.
func (a *Anchoring) Round(ctx context.Context) (int, error) {
	subs, err := a.Source.C.ListSubstrates(ctx)
	if err != nil {
		return 0, err
	}
	me := identity.Of(a.Key)
	anchors, _, err := a.Source.Anchors(ctx)
	if err != nil {
		a.logf("locate: %v (measuring anyway; the verdicts will be Insufficient)", err)
	}
	declared := false
	for _, an := range anchors {
		declared = declared || an.Identity == me.String()
	}
	if !declared {
		a.logf("locate: this identity %s is not a declared anchor; its measurements count for nobody", me.Short())
	}
	timeout, stale, parallel := a.Timeout, a.StaleAfter, a.Parallel
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	if stale <= 0 {
		stale = 2 * time.Minute
	}
	if parallel <= 0 {
		parallel = 8
	}
	now := a.Source.now()
	var (
		mu  sync.Mutex
		wg  sync.WaitGroup
		n   int
		sem = make(chan struct{}, parallel)
	)
	for _, sub := range subs {
		rec, ok := identity.RecordOf(sub.Meta.Name, sub.Spec, sub.Status)
		if !ok || rec.ID == me || now.Sub(sub.Status.Heartbeat) > stale {
			continue
		}
		if _, direct := rec.Endpoint(v1.TransportHTTPS); !direct {
			continue
		}
		wg.Add(1)
		sem <- struct{}{}
		go func(sub *kube.Substrate, rec identity.Record) {
			defer func() { <-sem; wg.Done() }()
			if a.measure(ctx, sub, rec, anchors, timeout) {
				mu.Lock()
				n++
				mu.Unlock()
			}
		}(sub, rec)
	}
	wg.Wait()
	return n, nil
}

// measure probes one substrate within timeout and records the measurement
// in its Attestation.
func (a *Anchoring) measure(ctx context.Context, sub *kube.Substrate, rec identity.Record, anchors []*Anchor, timeout time.Duration) bool {
	me := identity.Of(a.Key)
	pctx, cancel := context.WithTimeout(ctx, timeout)
	p, err := a.Client.Locate(pctx, rec.ID, max(a.Probes, 1))
	cancel()
	if err != nil {
		a.logf("locate: %s: %v", sub.Meta.Name, err)
		return false
	}
	m := FromProbe(a.Key, p)
	maxAge := a.Source.Policy.withDefaults().MaxAge
	_, err = a.Source.C.ModifyAttestation(ctx, sub.Meta.Name, func(att *kube.Attestation) {
		if att.Spec.Identity != rec.ID.String() {
			att.Spec.Measurements = nil // a new key is measured anew
		}
		att.Spec.Substrate, att.Spec.Identity = sub.Meta.Name, rec.ID.String()
		keep := []v1.MeasurementRecord{ToRecord(m)}
		for _, r := range att.Spec.Measurements {
			if r.Anchor != me.String() && a.Source.now().Sub(r.At) < 2*maxAge {
				keep = append(keep, r)
			}
		}
		att.Spec.Measurements = keep
		v := a.Source.Judge(rec.ID, rec.Zone, att, anchors)
		att.Status = v1.AttestationStatus{Status: v.Status, Zone: v.Zone, Jurisdiction: v.Jurisdiction, Anchors: v.Anchors,
			Confidence: v.Confidence, MarginKm: v.MarginKm, AttestedAt: v.AttestedAt, Expires: v.Expires, Reasons: v.Reasons,
			CheckedBy: me.String(), CheckedAt: a.Source.now().UTC()}
	})
	if err != nil {
		a.logf("locate: recording %s: %v", sub.Meta.Name, err)
		return false
	}
	a.logf("locate: %s answered in %v (within %.0f km)", sub.Meta.Name, p.RTT, MaxDistanceKm(float64(p.RTT)/float64(time.Millisecond)))
	return true
}
