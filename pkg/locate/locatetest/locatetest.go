// Package locatetest simulates anchors for tests of what relies on
// location attestation: declared anchors at known points, and the
// measurements they would make of a substrate whose key is somewhere,
// from the speed of light in fibre over a stretched route.
package locatetest

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"sort"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/kuberoot-dev/physis/pkg/identity"
	"github.com/kuberoot-dev/physis/pkg/kube"
	"github.com/kuberoot-dev/physis/pkg/locate"
)

// Places used by tests.
var (
	Paris      = locate.Point{Lat: 48.857, Lon: 2.352}
	Lyon       = locate.Point{Lat: 45.764, Lon: 4.836}
	Bordeaux   = locate.Point{Lat: 44.838, Lon: -0.579}
	Strasbourg = locate.Point{Lat: 48.573, Lon: 7.752}
	Orleans    = locate.Point{Lat: 47.903, Lon: 1.909}
	London     = locate.Point{Lat: 51.507, Lon: -0.128}
)

// French is a set of anchors in France.
var French = map[string]locate.Point{"paris": Paris, "lyon": Lyon, "bordeaux": Bordeaux, "strasbourg": Strasbourg}

// World is a set of anchors declared by one operator.
type World struct {
	Principal string
	Operator  ed25519.PrivateKey
	Keys      map[string]ed25519.PrivateKey
	Anchors   []*locate.Anchor
}

func newKey() ed25519.PrivateKey {
	_, k, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		panic(err)
	}
	return k
}

// New declares an anchor at every place, signed by one operator, valid
// for a month from now.
func New(places map[string]locate.Point, now time.Time) *World {
	w := &World{Principal: "ops@example", Operator: newKey(), Keys: map[string]ed25519.PrivateKey{}}
	names := make([]string, 0, len(places))
	for n := range places {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		k := newKey()
		w.Keys[n] = k
		a := &locate.Anchor{Name: n, Identity: identity.Of(k).String(), Lat: places[n].Lat, Lon: places[n].Lon, UncertaintyKm: 1,
			NotAfter: now.Add(30 * 24 * time.Hour), Principal: w.Principal}
		a.Sign(w.Operator)
		w.Anchors = append(w.Anchors, a)
	}
	return w
}

// Trusted is the principals map that trusts the operator.
func (w *World) Trusted() map[string]string {
	return map[string]string{w.Principal: w.Anchors[0].Key}
}

// RTT is the round trip over a path of km: light in fibre over a route
// 1.2 times the great circle, both ways, plus 0.2 ms to sign and cross
// the stacks.
func RTT(km float64) time.Duration {
	return time.Duration(2*km*1.2/locate.FiberKmPerMs*float64(time.Millisecond)) + 200*time.Microsecond
}

// Measure is what every anchor measures, at time at, of the substrate
// whose key is at the point.
func (w *World) Measure(target ed25519.PrivateKey, where locate.Point, at time.Time) []*locate.Measurement {
	var out []*locate.Measurement
	for _, a := range w.Anchors {
		n, _ := identity.NewNonce()
		k := w.Keys[a.Name]
		p := &identity.Probe{Target: identity.Of(target), Nonce: n, Answer: identity.AnswerLocate(target, identity.Of(k), n),
			RTT: RTT(locate.Distance(a.Position(), where)), Probes: 5, At: at}
		out = append(out, locate.FromProbe(k, p))
	}
	return out
}

var configMaps = schema.GroupVersionResource{Version: "v1", Resource: "configmaps"}

// Install writes the principals and anchors ConfigMaps into ns.
func (w *World) Install(ctx context.Context, c *kube.Client, ns string) error {
	anchors := map[string]any{}
	for _, a := range w.Anchors {
		b, _ := json.Marshal(a)
		anchors[a.Name] = string(b)
	}
	principals := map[string]any{}
	for k, v := range w.Trusted() {
		principals[k] = v
	}
	for name, data := range map[string]map[string]any{"principals": principals, "anchors": anchors} {
		u := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": "ConfigMap",
			"metadata": map[string]any{"name": name, "namespace": ns}, "data": data}}
		if _, err := c.D.Resource(configMaps).Namespace(ns).Create(ctx, u, metav1.CreateOptions{}); err != nil {
			return err
		}
	}
	return nil
}

// Record writes the measurements of the substrate into its Attestation.
func Record(ctx context.Context, c *kube.Client, substrate string, target ed25519.PrivateKey, ms []*locate.Measurement) error {
	_, err := c.ModifyAttestation(ctx, substrate, func(a *kube.Attestation) {
		a.Spec.Substrate, a.Spec.Identity = substrate, identity.Of(target).String()
		a.Spec.Measurements = nil
		for _, m := range ms {
			a.Spec.Measurements = append(a.Spec.Measurements, locate.ToRecord(m))
		}
	})
	return err
}
