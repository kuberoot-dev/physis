package locate

import (
	"math"
	"strings"
	"testing"
)

var (
	paris      = Point{48.857, 2.352}
	lyon       = Point{45.764, 4.836}
	bordeaux   = Point{44.838, -0.579}
	strasbourg = Point{48.573, 7.752}
	orleans    = Point{47.903, 1.909}
	london     = Point{51.507, -0.128}
	manchester = Point{53.48, -2.242}
	berlin     = Point{52.52, 13.405}
	frankfurt  = Point{50.11, 8.682}
	warsaw     = Point{52.23, 21.012}
	brussels   = Point{50.85, 4.35}
	geneva     = Point{46.204, 6.143}
)

func TestDistance(t *testing.T) {
	// Paris-London is about 344 km, Paris-Berlin about 878 km.
	for _, c := range []struct {
		a, b Point
		km   float64
	}{{paris, london, 344}, {paris, berlin, 878}, {paris, paris, 0}} {
		if d := Distance(c.a, c.b); math.Abs(d-c.km) > 3 {
			t.Errorf("%v-%v: %.1f km, want about %.0f", c.a, c.b, d, c.km)
		}
	}
	p := Destination(paris, 37, 250)
	if d := Distance(paris, p); math.Abs(d-250) > 1e-6 {
		t.Fatalf("destination at %.6f km", d)
	}
	// One millisecond of round trip is 100 km of distance.
	if d := MaxDistanceKm(1); math.Abs(d-99.93) > 0.01 {
		t.Fatalf("1 ms bounds %v km", d)
	}
}

func TestBuiltinZones(t *testing.T) {
	z := BuiltinZones()
	for name, in := range map[string][]Point{
		"FR": {paris, lyon, bordeaux, strasbourg, orleans},
		"GB": {london, manchester},
		"DE": {berlin, frankfurt},
		"PL": {warsaw},
	} {
		zone, ok := z[name]
		if !ok {
			t.Fatalf("no zone %s", name)
		}
		for _, p := range in {
			if !zone.Contains(p) {
				t.Errorf("%v not in %s", p, name)
			}
		}
		for other, z2 := range z {
			if other == name {
				continue
			}
			for _, p := range in {
				if z2.Contains(p) {
					t.Errorf("%v of %s is also in %s", p, name, other)
				}
			}
		}
	}
	for _, p := range []Point{brussels, geneva} {
		if z["FR"].Contains(p) || z["DE"].Contains(p) {
			t.Errorf("%v is inside FR or DE", p)
		}
	}
	if z["FR"].Jurisdiction != "EU" || z["GB"].Jurisdiction != "UK" {
		t.Fatalf("jurisdictions: %+v %+v", z["FR"].Jurisdiction, z["GB"].Jurisdiction)
	}
}

func TestParseZonesRejectsMalformed(t *testing.T) {
	for _, s := range []string{
		`{"type":"Feature"}`,
		`{"type":"FeatureCollection","features":[{"properties":{"zone":"X"},"geometry":{"type":"Polygon","coordinates":[[[0,0],[1,0],[1,1]]]}}]}`,
		`{"type":"FeatureCollection","features":[{"properties":{"zone":"X","jurisdiction":"J"},"geometry":{"type":"Point","coordinates":[0,0]}}]}`,
		`{"type":"FeatureCollection","features":[{"properties":{"zone":"X","jurisdiction":"J"},"geometry":{"type":"Polygon","coordinates":[[[0,0],[1,0]]]}}]}`,
		`{"type":"FeatureCollection","features":[{"properties":{"zone":"X","jurisdiction":"J"},"geometry":{"type":"Polygon","coordinates":[[[0,0],[1,0],[1,1]],[[0.1,0.1],[0.2,0.1],[0.2,0.2]]]}}]}`,
		`{"type":"FeatureCollection","features":[{"properties":{"zone":"X","jurisdiction":"J"},"geometry":{"type":"Polygon","coordinates":[[[0,95],[1,0],[1,1]]]}}]}`,
	} {
		if _, err := ParseZones(strings.NewReader(s)); err == nil {
			t.Errorf("accepted %s", s)
		}
	}
	z, err := ParseZones(strings.NewReader(`{"type":"FeatureCollection","features":[{"properties":{"zone":"X","jurisdiction":"J"},"geometry":{"type":"MultiPolygon","coordinates":[[[[0,0],[1,0],[1,1],[0,0]]],[[[5,5],[6,5],[6,6]]]]}}]}`))
	if err != nil || len(z["X"].Polygons) != 2 || !z["X"].Contains(Point{Lat: 5.2, Lon: 5.8}) || z["X"].Contains(Point{3, 3}) {
		t.Fatalf("multipolygon: %+v %v", z, err)
	}
}

// Disc intersection against a polygon: inside, outside, straddling, empty,
// and a neighbour poking into a region whose boundary is all inside.
func TestRegionRelate(t *testing.T) {
	z := BuiltinZones()
	fr := z["FR"]
	step := 5.0
	// A 100 km disc around Orléans is in France, with a margin.
	rel, margin := Region{{orleans, 100}}.Relate(fr, step)
	if rel != Inside || margin < 50 || margin > 250 {
		t.Fatalf("Orléans 100 km: %v, margin %.0f", rel, margin)
	}
	// 300 km around Paris reaches Belgium and the Channel.
	if rel, _ := (Region{{paris, 300}}).Relate(fr, step); rel != Straddles {
		t.Fatalf("Paris 300 km: %v", rel)
	}
	// Two discs that each straddle can intersect inside: Paris 300 km and
	// Bordeaux 330 km meet south-west of Paris.
	if rel, _ := (Region{{paris, 300}, {bordeaux, 330}}).Relate(fr, step); rel != Inside {
		t.Fatalf("Paris ∩ Bordeaux: %v", rel)
	}
	// Around London, nothing is in France.
	if rel, _ := (Region{{london, 60}}).Relate(fr, step); rel != Outside {
		t.Fatalf("London 60 km: %v", rel)
	}
	// Discs that do not meet: inconsistent measurements.
	if rel, _ := (Region{{paris, 50}, {lyon, 50}}).Relate(fr, step); rel != Empty {
		t.Fatalf("disjoint discs: %v", rel)
	}
	// A disc inside another: the inner one is the region.
	if rel, _ := (Region{{orleans, 40}, {orleans, 400}}).Relate(fr, step); rel != Inside {
		t.Fatalf("nested: %v", rel)
	}
	// The boundary of the region is in the zone but the zone has a hole in
	// it (another zone's territory inside the region): not inside.
	ring := Zone{Name: "R", Polygons: []Polygon{{{0, 0}, {0, 10}, {10, 10}, {10, 0}}}}
	region := Region{{Point{5, 5}, 300}}
	if rel, _ := region.Relate(ring, step); rel != Inside {
		t.Fatalf("square: %v", rel)
	}
	// A notch cut into the square from its edge up to the region's centre.
	notched := Zone{Name: "N", Polygons: []Polygon{{{0, 0}, {0, 10}, {10, 10}, {10, 5.05}, {5, 5.05}, {5, 4.95}, {10, 4.95}, {10, 0}}}}
	if rel, _ := region.Relate(notched, step); rel != Straddles {
		t.Fatalf("notch into the region: %v", rel)
	}
	// No constraint at all is not inside anything.
	if rel, _ := (Region{}).Relate(fr, step); rel != Straddles {
		t.Fatalf("empty region list: %v", rel)
	}
}
