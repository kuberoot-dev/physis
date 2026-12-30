package grid

import (
	"math"
	"time"
)

// exampleZone is the shape of a zone's day in Example.
type exampleZone struct {
	ci, night, solar, daily  float64 // gCO2e/kWh: level, evening rise, midday fall, change between days
	price, evening, daylight float64 // EUR/MWh: level, evening rise, midday fall; a level of 0 is no price
}

// exampleZones are invented numbers. They keep the relations that make a
// plan interesting (a clean zone, a coal zone, a zone with much solar power
// and a cheap noon, a zone without a published price), and none of them is a
// measurement.
var exampleZones = map[string]exampleZone{
	"DE": {ci: 420, night: 60, solar: 230, daily: 50, price: 95, evening: 45, daylight: 75},
	"FR": {ci: 42, night: 8, solar: 10, daily: 6, price: 70, evening: 25, daylight: 30},
	"PL": {ci: 690, night: 40, solar: 150, daily: 40, price: 110, evening: 40, daylight: 50},
	"GB": {ci: 190, night: 45, solar: 50, daily: 60},
}

// Example returns invented grid data for the prototype's zones, from three
// days before now to two days after: something to plan with where the real
// providers cannot be reached. It depends on the time alone, so two calls
// agree. As with the live zones, the forecast is what the same quarter-hour
// was a day earlier.
func Example(now time.Time) *Provider {
	from := now.UTC().Truncate(24 * time.Hour).Add(-72 * time.Hour)
	const step = 15 * time.Minute
	n := int(6 * 24 * time.Hour / step)
	p := &Provider{Zones: map[string]*Series{}, Source: SourceExample}
	for name, z := range exampleZones {
		s := &Series{Zone: name, Start: from, Step: step}
		for i := range n {
			t := from.Add(time.Duration(i) * step)
			s.CI = append(s.CI, z.carbon(t))
			s.CIForecast = append(s.CIForecast, z.carbon(t.Add(-24*time.Hour)))
			s.Price = append(s.Price, z.money(t))
		}
		p.Zones[name] = s
	}
	return p
}

// bump is 1 at the hour peak and falls to 0 width hours away from it.
func bump(t time.Time, peak, width float64) float64 {
	h := float64(t.Hour()) + float64(t.Minute())/60
	d := math.Abs(h-peak) / width
	if d >= 1 {
		return 0
	}
	return (1 + math.Cos(math.Pi*d)) / 2
}

func (z exampleZone) carbon(t time.Time) float64 {
	day := math.Sin(float64(t.Unix()/86400) * 2.4)
	return z.ci + z.night*bump(t, 19, 4) - z.solar*bump(t, 12, 6) + z.daily*day
}

func (z exampleZone) money(t time.Time) float64 {
	if z.price == 0 {
		return math.NaN()
	}
	return z.price + z.evening*bump(t, 19, 3) - z.daylight*bump(t, 12.5, 5)
}
