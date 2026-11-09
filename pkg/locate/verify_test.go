package locate

import (
	"crypto/ed25519"
	"crypto/rand"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kuberoot-dev/physis/pkg/identity"
)

func key(t *testing.T) ed25519.PrivateKey {
	_, k, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// world is a set of anchors declared by one operator, and a clock.
type world struct {
	t        *testing.T
	operator ed25519.PrivateKey
	trusted  map[string]string
	keys     map[string]ed25519.PrivateKey
	anchors  []*Anchor
	now      time.Time
}

func newWorld(t *testing.T, places map[string]Point) *world {
	w := &world{t: t, operator: key(t), keys: map[string]ed25519.PrivateKey{}, now: time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)}
	w.trusted = map[string]string{"ops@example": ""}
	names := make([]string, 0, len(places))
	for n := range places {
		names = append(names, n)
	}
	slices.Sort(names)
	for _, n := range names {
		k := key(t)
		w.keys[n] = k
		a := &Anchor{Name: n, Identity: identity.Of(k).String(), Lat: places[n].Lat, Lon: places[n].Lon, UncertaintyKm: 1,
			NotAfter: w.now.Add(30 * 24 * time.Hour), Principal: "ops@example"}
		a.Sign(w.operator)
		w.anchors = append(w.anchors, a)
	}
	w.trusted["ops@example"] = w.anchors[0].Key
	for _, a := range w.anchors {
		if err := a.Verify(w.trusted, w.now); err != nil {
			t.Fatal(err)
		}
	}
	return w
}

// rtt is the round trip of a path of the given length: light in fibre
// over a route stretch times the great circle, both ways, plus the time
// to sign the answer and cross the stacks.
func rtt(km, stretch float64, processing time.Duration) time.Duration {
	return time.Duration(2*km*stretch/FiberKmPerMs*float64(time.Millisecond)) + processing
}

// measure has every anchor challenge the substrate whose key is at the
// given point; via, when set, is a proxy that relays the challenge to the
// key: the anchor's path goes to the proxy and from there to the key.
func (w *world) measure(target ed25519.PrivateKey, at Point, via *Point) []*Measurement {
	var out []*Measurement
	for _, a := range w.anchors {
		km := Distance(a.Position(), at)
		if via != nil {
			km = Distance(a.Position(), *via) + Distance(*via, at)
		}
		n, _ := identity.NewNonce()
		p := &identity.Probe{Target: identity.Of(target), Nonce: n, Answer: identity.AnswerLocate(target, identity.Of(w.keys[a.Name]), n),
			RTT: rtt(km, 1.2, 200*time.Microsecond), Probes: 5, At: w.now.Add(-time.Minute)}
		out = append(out, FromProbe(w.keys[a.Name], p))
	}
	return out
}

var french = map[string]Point{"paris": paris, "lyon": lyon, "bordeaux": bordeaux, "strasbourg": strasbourg}

// An honest substrate in Orléans that declares FR is attested, with every
// anchor dispensable.
func TestHonestSubstrateIsAttested(t *testing.T) {
	w := newWorld(t, french)
	sub := key(t)
	v := Check(identity.Of(sub), "FR", w.measure(sub, orleans, nil), w.anchors, BuiltinZones(), w.now, Policy{MinAnchors: 3})
	t.Logf("%s, confidence %.2f, margin %.0f km, discs %v", v.Status, v.Confidence, v.MarginKm, v.Discs)
	if v.Status != Attested || v.Jurisdiction != "EU" || len(v.Anchors) != 4 || v.MarginKm <= 0 {
		t.Fatalf("%+v", v)
	}
	if !v.Fresh(w.now) || v.Fresh(v.Expires) || !v.Expires.Equal(w.now.Add(-time.Minute).Add(time.Hour)) {
		t.Fatalf("freshness: at %v expires %v", v.AttestedAt, v.Expires)
	}
	if v.Confidence <= 0 {
		t.Fatalf("confidence %v: one anchor decides", v.Confidence)
	}
	// The same substrate declaring DE is not attested: the region is in FR.
	if v := Check(identity.Of(sub), "DE", w.measure(sub, orleans, nil), w.anchors, BuiltinZones(), w.now, Policy{}); v.Status != Refuted {
		t.Fatalf("Orléans as DE: %+v", v)
	}
}

// A substrate in London that declares FR: with an anchor in London it is
// refuted outright; with French anchors only, the region reaches across
// the Channel and the claim is not attested either; a proxy in Orléans
// answering for it relays to the key in London and only adds delay.
func TestLyingSubstrateIsRefused(t *testing.T) {
	sub := key(t)
	zones := BuiltinZones()
	withLondon := map[string]Point{"paris": paris, "lyon": lyon, "london": london}
	w := newWorld(t, withLondon)
	if v := Check(identity.Of(sub), "FR", w.measure(sub, london, nil), w.anchors, zones, w.now, Policy{}); v.Status != Refuted || v.Confidence != 0 {
		t.Fatalf("London as FR, London anchor: %+v", v)
	}
	w = newWorld(t, french)
	if v := Check(identity.Of(sub), "FR", w.measure(sub, london, nil), w.anchors, zones, w.now, Policy{}); v.Status == Attested {
		t.Fatalf("London as FR, French anchors: %+v", v)
	}
	if v := Check(identity.Of(sub), "FR", w.measure(sub, london, &orleans), w.anchors, zones, w.now, Policy{}); v.Status == Attested {
		t.Fatalf("London behind a proxy in Orléans: %+v", v)
	}
	// It cannot appear closer: even a lie that adds nothing leaves London
	// in every disc.
	for _, m := range w.measure(sub, london, nil) {
		for _, a := range w.anchors {
			if identity.Of(w.keys[a.Name]) == m.Anchor && !(Region{m.Disc(a)}).Contains(london, 0) {
				t.Fatalf("the disc of %s does not hold the true position", a.Name)
			}
		}
	}
}

// Measurements that are forged, replayed from another target, answered
// by another key, by an untrusted anchor, stale, or from the future are
// not used.
func TestForgedAndReplayedMeasurementsRejected(t *testing.T) {
	w := newWorld(t, french)
	sub, other := key(t), key(t)
	zones := BuiltinZones()
	good := w.measure(sub, orleans, nil)

	shrunk := *good[0]
	shrunk.RTT /= 10 // made to look closer after signing
	stolen := w.measure(other, orleans, nil)[0]
	stolen.Target = identity.Of(sub) // another target's measurement
	wrongKey := *good[1]
	n, _ := identity.NewNonce()
	wrongKey.Answer = identity.AnswerLocate(other, wrongKey.Anchor, n) // answered by another key
	replayed := *good[2]
	replayed.Nonce = n // an old answer to a new nonce
	replayed.Signature = nil
	stranger := key(t)
	p := &identity.Probe{Target: identity.Of(sub), Nonce: n, Answer: identity.AnswerLocate(sub, identity.Of(stranger), n), RTT: time.Microsecond, Probes: 1, At: w.now}
	untrusted := FromProbe(stranger, p)
	for name, m := range map[string]*Measurement{"shrunk": &shrunk, "stolen": stolen, "wrong key": &wrongKey, "replayed": &replayed, "untrusted": untrusted} {
		v := Check(identity.Of(sub), "FR", []*Measurement{m}, w.anchors, zones, w.now, Policy{})
		if v.Status != Insufficient || len(v.Reasons) < 2 {
			t.Errorf("%s: %+v", name, v)
		}
	}
	// Re-signing the replayed answer by the anchor does not help: the
	// target never signed that nonce.
	k := w.keys[w.anchors[2].Name]
	for _, a := range w.anchors {
		if identity.Of(w.keys[a.Name]) == replayed.Anchor {
			k = w.keys[a.Name]
		}
	}
	resigned := FromProbe(k, &identity.Probe{Target: replayed.Target, Nonce: n, Answer: replayed.Answer, RTT: replayed.RTT, Probes: 1, At: w.now})
	if err := resigned.Verify(); err != ErrAnswer {
		t.Fatalf("an answer to another nonce verified: %v", err)
	}
	// Freshness: an hour and a minute later the same measurements are
	// stale; dated in the future they are refused too.
	if v := Check(identity.Of(sub), "FR", good, w.anchors, zones, w.now.Add(time.Hour), Policy{}); v.Status != Insufficient || !strings.Contains(strings.Join(v.Reasons, " "), "older than") {
		t.Fatalf("stale: %+v", v)
	}
	if v := Check(identity.Of(sub), "FR", good, w.anchors, zones, w.now.Add(-time.Hour), Policy{}); v.Status != Insufficient {
		t.Fatalf("from the future: %+v", v)
	}
	// An expired or unsigned anchor declaration does not verify.
	a := *w.anchors[0]
	if err := a.Verify(w.trusted, a.NotAfter); err == nil {
		t.Fatal("expired declaration verified")
	}
	a = *w.anchors[0]
	a.Lat += 1
	if err := a.Verify(w.trusted, w.now); err == nil {
		t.Fatal("moved anchor verified")
	}
	a = *w.anchors[0]
	a.Principal = "someone@else"
	if err := a.Verify(w.trusted, w.now); err == nil {
		t.Fatal("untrusted principal verified")
	}
}

// Of several measurements by one anchor the newest counts; discs that do
// not meet are inconsistent; a zone without an outline is insufficient;
// MinAnchors is enforced.
func TestCheckEdges(t *testing.T) {
	w := newWorld(t, map[string]Point{"paris": paris, "lyon": lyon})
	sub := key(t)
	zones := BuiltinZones()
	ms := w.measure(sub, orleans, nil)
	// An older, slower measurement by Paris is ignored.
	n, _ := identity.NewNonce()
	old := FromProbe(w.keys["paris"], &identity.Probe{Target: identity.Of(sub), Nonce: n, Answer: identity.AnswerLocate(sub, identity.Of(w.keys["paris"]), n),
		RTT: 50 * time.Millisecond, Probes: 1, At: w.now.Add(-30 * time.Minute)})
	if v := Check(identity.Of(sub), "FR", append(ms, old), w.anchors, zones, w.now, Policy{}); v.Status != Attested || len(v.Discs) != 2 {
		t.Fatalf("newest per anchor: %+v", v)
	}
	if v := Check(identity.Of(sub), "FR", ms, w.anchors, zones, w.now, Policy{MinAnchors: 3}); v.Status != Insufficient {
		t.Fatalf("min anchors: %+v", v)
	}
	if v := Check(identity.Of(sub), "XX", ms, w.anchors, zones, w.now, Policy{}); v.Status != Insufficient {
		t.Fatalf("unknown zone: %+v", v)
	}
	// An anchor whose declared position is wrong (it is in Warsaw, declared
	// in Lyon) can make the discs miss each other.
	far := FromProbe(w.keys["lyon"], &identity.Probe{Target: identity.Of(sub), Nonce: n, Answer: identity.AnswerLocate(sub, identity.Of(w.keys["lyon"]), n),
		RTT: time.Millisecond, Probes: 1, At: w.now})
	if v := Check(identity.Of(sub), "FR", []*Measurement{ms[1], far}, w.anchors, zones, w.now, Policy{}); v.Status != Inconsistent {
		t.Fatalf("inconsistent: %+v", v)
	}
}
