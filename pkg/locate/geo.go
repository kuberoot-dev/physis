// Package locate attests where a substrate is from how fast it answers.
// It is constraint-based geolocation (ref:gueye2006) turned from an
// estimate into a check: anchors whose positions are known and declared
// by a trusted operator challenge a substrate over the identity channel,
// the substrate must answer with its identity key, and each round-trip
// time t bounds the distance between anchor and substrate by the speed of
// light in fibre, d <= c_fiber * t / 2 with c_fiber = 2/3 c (about 200 km
// per millisecond). The substrate lies in the intersection of the discs;
// when that region lies inside the polygon of the zone the substrate
// declares, its zone, and so its jurisdiction, is attested.
//
// What this proves is an upper bound on distance and nothing more. Delay
// can be added but not removed, so a substrate (or a proxy relaying for
// it) can appear farther than it is, never closer: a lie makes the discs
// larger, which can only turn an attestation into a refusal. Anchors are
// trusted: an anchor that lies about its position or its measurement, or
// colludes with the substrate, defeats the check, which is why every
// anchor is declared and signed by an operator and the confidence of an
// attestation says whether it survives the loss of any one anchor.
package locate

import (
	"math"
)

const (
	// EarthRadiusKm is the mean radius of the Earth.
	EarthRadiusKm = 6371.0088
	// FiberKmPerMs is the speed of light in optical fibre, 2/3 of c, in
	// kilometres per millisecond: 299792.458 km/s * 2/3.
	FiberKmPerMs = 299792.458 * 2 / 3 / 1000
)

// Point is a position in degrees.
type Point struct {
	Lat float64 `json:"lat"`
	Lon float64 `json:"lon"`
}

func rad(d float64) float64 { return d * math.Pi / 180 }
func deg(r float64) float64 { return r * 180 / math.Pi }

// Distance is the great-circle distance in kilometres (haversine).
func Distance(a, b Point) float64 {
	dlat, dlon := rad(b.Lat-a.Lat), rad(b.Lon-a.Lon)
	h := math.Sin(dlat/2)*math.Sin(dlat/2) + math.Cos(rad(a.Lat))*math.Cos(rad(b.Lat))*math.Sin(dlon/2)*math.Sin(dlon/2)
	return 2 * EarthRadiusKm * math.Asin(math.Min(1, math.Sqrt(h)))
}

// Destination is the point km away from p along the initial bearing
// (degrees from north).
func Destination(p Point, bearing, km float64) Point {
	d := km / EarthRadiusKm
	φ1, λ1, θ := rad(p.Lat), rad(p.Lon), rad(bearing)
	φ2 := math.Asin(math.Sin(φ1)*math.Cos(d) + math.Cos(φ1)*math.Sin(d)*math.Cos(θ))
	λ2 := λ1 + math.Atan2(math.Sin(θ)*math.Sin(d)*math.Cos(φ1), math.Cos(d)-math.Sin(φ1)*math.Sin(φ2))
	return Point{deg(φ2), math.Remainder(deg(λ2), 360)}
}

// MaxDistanceKm is the bound a round trip puts on distance.
func MaxDistanceKm(rttMs float64) float64 { return FiberKmPerMs * rttMs / 2 }

// Disc is the set of points within RadiusKm of Center.
type Disc struct {
	Center   Point   `json:"center"`
	RadiusKm float64 `json:"radiusKm"`
}

// Region is the intersection of discs: where a substrate can be.
type Region []Disc

// Contains says whether p is in every disc, each grown by slack km.
func (r Region) Contains(p Point, slack float64) bool {
	for _, d := range r {
		if Distance(d.Center, p) > d.RadiusKm+slack {
			return false
		}
	}
	return true
}

// boundary samples the boundary of the region: the points of each disc's
// circle, spaced at most step km apart, that lie in every other disc.
func (r Region) boundary(step float64) []Point {
	var out []Point
	for i, d := range r {
		n := int(math.Ceil(2 * math.Pi * d.RadiusKm / step))
		n = min(max(n, 360), 20000)
		for k := range n {
			p := Destination(d.Center, 360*float64(k)/float64(n), d.RadiusKm)
			in := true
			for j, o := range r {
				if j != i && Distance(o.Center, p) > o.RadiusKm+1e-6 {
					in = false
					break
				}
			}
			if in {
				out = append(out, p)
			}
		}
	}
	return out
}

// Polygon is a closed ring of points (the last joins the first), in
// degrees; it must not cross the antimeridian.
type Polygon []Point

// contains is the even-odd rule on (lon, lat).
func (pg Polygon) contains(p Point) bool {
	in := false
	for i, j := 0, len(pg)-1; i < len(pg); j, i = i, i+1 {
		a, b := pg[i], pg[j]
		if (a.Lat > p.Lat) != (b.Lat > p.Lat) && p.Lon < (b.Lon-a.Lon)*(p.Lat-a.Lat)/(b.Lat-a.Lat)+a.Lon {
			in = !in
		}
	}
	return in
}

// Zone is a zone of the API (a grid zone: a country or a region of one)
// with its outline and the jurisdiction its territory is under. Its
// polygons must not overlap: islands, exclaves.
type Zone struct {
	Name         string    `json:"zone"`
	Jurisdiction string    `json:"jurisdiction"`
	Polygons     []Polygon `json:"-"`
}

// Contains says whether p is in the zone.
func (z Zone) Contains(p Point) bool {
	for _, pg := range z.Polygons {
		if pg.contains(p) {
			return true
		}
	}
	return false
}

// edges samples the zone's outline at most step km apart.
func (z Zone) edges(step float64) []Point {
	var out []Point
	for _, pg := range z.Polygons {
		for i := range pg {
			a, b := pg[i], pg[(i+1)%len(pg)]
			n := max(1, int(math.Ceil(Distance(a, b)/step)))
			for k := range n {
				f := float64(k) / float64(n)
				out = append(out, Point{a.Lat + f*(b.Lat-a.Lat), a.Lon + f*(b.Lon-a.Lon)})
			}
		}
	}
	return out
}

// distanceToOutline is the distance in km from p to the nearest edge of
// the zone, in a local flat projection around p (good to well under a
// percent at the scale of a country).
func (z Zone) distanceToOutline(p Point) float64 {
	kx, ky := 111.195*math.Cos(rad(p.Lat)), 111.195
	best := math.Inf(1)
	for _, pg := range z.Polygons {
		for i := range pg {
			a, b := pg[i], pg[(i+1)%len(pg)]
			ax, ay := (a.Lon-p.Lon)*kx, (a.Lat-p.Lat)*ky
			bx, by := (b.Lon-p.Lon)*kx, (b.Lat-p.Lat)*ky
			dx, dy := bx-ax, by-ay
			t := 0.0
			if l := dx*dx + dy*dy; l > 0 {
				t = math.Max(0, math.Min(1, -(ax*dx+ay*dy)/l))
			}
			best = math.Min(best, math.Hypot(ax+t*dx, ay+t*dy))
		}
	}
	return best
}

// Relation is how a region lies with respect to a zone.
type Relation int

const (
	// Empty: the discs have no common point; some anchor's position or
	// measurement is wrong.
	Empty Relation = iota
	// Inside: every point of the region is in the zone.
	Inside
	// Outside: no point of the region is in the zone.
	Outside
	// Straddles: the region has points in the zone and outside it.
	Straddles
)

func (r Relation) String() string {
	return [...]string{"empty", "inside", "outside", "straddles"}[r]
}

// Relate decides how the region lies with respect to the zone, to a
// resolution of step km, and returns, when it is Inside, the margin: the
// least distance from the region's boundary to the zone's outline.
//
// The region is convex (an intersection of discs smaller than a
// hemisphere), and the zone's polygons are simple and disjoint. The
// region is inside the zone exactly when its boundary is in the zone and
// the zone's outline does not enter it (a hole, or a neighbour poking in,
// would). Both are checked on samples step km apart, and the outline's
// samples are tested against the region grown by twice step, so that a
// part of the outline between two samples cannot slip through: the test
// errs only towards Straddles, never towards Inside.
func (r Region) Relate(z Zone, step float64) (Relation, float64) {
	if len(r) == 0 {
		return Straddles, 0 // no constraint: anywhere on Earth
	}
	b := r.boundary(step)
	if len(b) == 0 {
		// One disc may lie inside all others, then its whole circle is
		// boundary; none at all means no common point (to the resolution
		// of the sampling: a sliver thinner than step is taken as empty).
		return Empty, 0
	}
	in, out := 0, 0
	for _, p := range b {
		if z.Contains(p) {
			in++
		} else {
			out++
		}
	}
	enters, touches := false, false
	for _, q := range z.edges(step) {
		if r.Contains(q, 0) {
			enters = true
		}
		if r.Contains(q, 2*step) {
			touches = true
		}
	}
	switch {
	case out == 0 && !touches:
		margin := math.Inf(1)
		for _, p := range b {
			margin = math.Min(margin, z.distanceToOutline(p))
		}
		return Inside, margin
	case in == 0 && !enters:
		return Outside, 0
	}
	return Straddles, 0
}
