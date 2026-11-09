package locate

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"os"
)

// The outlines of the zones physis uses (FR, DE, PL, GB) ship in
// zones.geojson: coarse polygons drawn by hand from coastline and border
// landmarks, good to a few tens of kilometres. A zone is attested only
// when the whole feasible region lies inside its outline, so with a
// coarse outline a substrate near a border or the coast is attested later
// (it needs closer anchors), not wrongly.
//
// To add a zone, or replace one with a finer outline, write a GeoJSON
// FeatureCollection whose features are Polygon or MultiPolygon geometries
// with the properties "zone" (as in Substrate.spec.zone) and
// "jurisdiction" (as in Substrate.spec.jurisdiction), coordinates
// [longitude, latitude], and pass it with -zones to the scheduler and the
// agents (LoadZones). Holes in polygons are not supported: a zone that
// surrounds another (a country around an enclave) is given as the outer
// ring, and the enclave's own outline then refuses regions that reach
// into it only for the enclave's zone, so mind the difference.

//go:embed zones.geojson
var builtinZones []byte

// Zones maps zone names to zones.
type Zones map[string]Zone

// BuiltinZones are the outlines shipped with physis.
func BuiltinZones() Zones {
	z, err := ParseZones(bytes.NewReader(builtinZones))
	if err != nil {
		panic("locate: built-in zones: " + err.Error())
	}
	return z
}

// LoadZones reads the built-in zones and then the file, whose zones are
// added or replace built-in ones of the same name. An empty path is the
// built-in zones alone.
func LoadZones(path string) (Zones, error) {
	z := BuiltinZones()
	if path == "" {
		return z, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	extra, err := ParseZones(f)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	for k, v := range extra {
		z[k] = v
	}
	return z, nil
}

// ParseZones reads a GeoJSON FeatureCollection of zones.
func ParseZones(r io.Reader) (Zones, error) {
	var fc struct {
		Type     string `json:"type"`
		Features []struct {
			Properties struct {
				Zone         string `json:"zone"`
				Jurisdiction string `json:"jurisdiction"`
			} `json:"properties"`
			Geometry struct {
				Type        string          `json:"type"`
				Coordinates json.RawMessage `json:"coordinates"`
			} `json:"geometry"`
		} `json:"features"`
	}
	if err := json.NewDecoder(r).Decode(&fc); err != nil {
		return nil, err
	}
	if fc.Type != "FeatureCollection" {
		return nil, fmt.Errorf("locate: zones: want a FeatureCollection, got %q", fc.Type)
	}
	out := Zones{}
	for i, f := range fc.Features {
		p := f.Properties
		if p.Zone == "" || p.Jurisdiction == "" {
			return nil, fmt.Errorf("locate: zones: feature %d needs properties zone and jurisdiction", i)
		}
		var polys [][][][2]float64
		switch f.Geometry.Type {
		case "Polygon":
			var pg [][][2]float64
			if err := json.Unmarshal(f.Geometry.Coordinates, &pg); err != nil {
				return nil, fmt.Errorf("locate: zone %s: %w", p.Zone, err)
			}
			polys = [][][][2]float64{pg}
		case "MultiPolygon":
			if err := json.Unmarshal(f.Geometry.Coordinates, &polys); err != nil {
				return nil, fmt.Errorf("locate: zone %s: %w", p.Zone, err)
			}
		default:
			return nil, fmt.Errorf("locate: zone %s: geometry %q is not a Polygon or MultiPolygon", p.Zone, f.Geometry.Type)
		}
		z := out[p.Zone]
		if z.Name != "" && z.Jurisdiction != p.Jurisdiction {
			return nil, fmt.Errorf("locate: zone %s is given two jurisdictions, %s and %s", p.Zone, z.Jurisdiction, p.Jurisdiction)
		}
		z.Name, z.Jurisdiction = p.Zone, p.Jurisdiction
		for _, pg := range polys {
			if len(pg) != 1 {
				return nil, fmt.Errorf("locate: zone %s: polygons with holes are not supported", p.Zone)
			}
			ring := pg[0]
			if len(ring) > 1 && ring[0] == ring[len(ring)-1] {
				ring = ring[:len(ring)-1]
			}
			if len(ring) < 3 {
				return nil, fmt.Errorf("locate: zone %s: a ring needs three points", p.Zone)
			}
			poly := make(Polygon, len(ring))
			for k, c := range ring {
				if c[0] < -180 || c[0] > 180 || c[1] < -90 || c[1] > 90 {
					return nil, fmt.Errorf("locate: zone %s: [%g, %g] is not [lon, lat]", p.Zone, c[0], c[1])
				}
				poly[k] = Point{Lat: c[1], Lon: c[0]}
			}
			z.Polygons = append(z.Polygons, poly)
		}
		out[p.Zone] = z
	}
	return out, nil
}
