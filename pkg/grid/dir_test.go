package grid

import (
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"
)

var now = time.Date(2026, 12, 30, 9, 7, 0, 0, time.UTC)

func TestLoadPresent(t *testing.T) {
	zones := []string{"DE", "FR", "PL", "GB"}
	dir := t.TempDir()
	if _, err := LoadPresent(dir, zones, now); err == nil {
		t.Fatal("an empty directory has data")
	}
	p := Example(now)
	if err := WriteDir(dir, SourceExample, &Provider{Zones: map[string]*Series{"FR": p.Zones["FR"], "GB": p.Zones["GB"]}}); err != nil {
		t.Fatal(err)
	}
	got, err := LoadPresent(dir, zones, now)
	if err != nil {
		t.Fatal(err)
	}
	if n := got.Names(); len(n) != 2 || n[0] != "FR" || n[1] != "GB" || got.Source != SourceExample {
		t.Errorf("zones %v from %q", n, got.Source)
	}
	if left, _ := filepath.Glob(filepath.Join(dir, "*.csv.*")); len(left) != 0 {
		t.Errorf("temporary files are left: %v", left)
	}
	if _, err := LoadPresent(dir, zones, now.AddDate(0, 0, 4)); err == nil {
		t.Error("series that have ended still count")
	}
	if err := os.WriteFile(filepath.Join(dir, "FR.csv"), []byte("broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := LoadPresent(dir, zones, now); err != nil || len(got.Zones) != 1 {
		t.Errorf("one broken zone: %v, %v", got, err)
	}
}

func TestExample(t *testing.T) {
	p := Example(now)
	if len(p.Zones) != len(DefaultZones) {
		t.Fatalf("zones: %v", p.Names())
	}
	for _, z := range DefaultZones {
		s := p.Zones[z.Zone]
		if s.Start.After(now) || !s.End().After(now.Add(48*time.Hour)) {
			t.Errorf("%s covers %s to %s", z.Zone, s.Start, s.End())
		}
		for i := range s.CI {
			if s.CI[i] <= 0 || s.CIForecast[i] <= 0 {
				t.Fatalf("%s: intensity %v, forecast %v", z.Zone, s.CI[i], s.CIForecast[i])
			}
			if day := 96; i >= day && s.CIForecast[i] != s.CI[i-day] {
				t.Fatalf("%s: the forecast is not the day before", z.Zone)
			}
		}
	}
	if !math.IsNaN(p.Zones["GB"].PriceAt(now, time.Hour)) {
		t.Error("GB has a price, which the live data does not have")
	}
}
