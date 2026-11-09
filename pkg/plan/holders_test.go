package plan

import (
	"math"
	"slices"
	"testing"
	"time"

	"github.com/kuberoot-dev/physis/pkg/device"
	"github.com/kuberoot-dev/physis/pkg/grid"
	"github.com/kuberoot-dev/physis/pkg/reason"
)

// With replicas, each candidate moves the data from the holder that is
// cheapest for it under the request's policy, keeps the others as
// fallbacks, and never from a holder whose path the data may not take or
// that refused it.
func TestHolderChoicePerCandidate(t *testing.T) {
	zones := map[string]*grid.Series{"DE": twoPhaseGrid("DE", 400, 400), "FR": twoPhaseGrid("FR", 20, 20),
		"PL": twoPhaseGrid("PL", 500, 500), "CH": twoPhaseGrid("CH", 400, 400)}
	de := &Substrate{Name: "cpu-de", Zone: "DE", Jurisdiction: "EU", Identity: "physis:de", Model: device.Builtin(device.CPU)}
	pl := &Substrate{Name: "cpu-pl", Zone: "PL", Jurisdiction: "EU", Identity: "physis:pl", Model: device.Builtin(device.CPU)}
	ch := &Substrate{Name: "cpu-ch", Zone: "CH", Jurisdiction: "EU", Identity: "physis:ch", Model: device.Builtin(device.CPU)}
	fr := &Substrate{Name: "cpu-fr", Zone: "FR", Jurisdiction: "EU", Identity: "physis:fr", Model: device.Builtin(device.CPU)}
	e := env(zones, de, pl, ch, fr)
	e.Links = []Link{
		// DE is close in energy but slow; PL is fast but costs more per
		// byte; the CH path crosses a jurisdiction the data does not allow.
		{Name: "de-fr", From: "DE", To: "FR", JPerByte: 1e-6, BytesPerSecond: 1e7, Jurisdictions: []string{"EU"}},
		{Name: "pl-fr", From: "PL", To: "FR", JPerByte: 3e-6, BytesPerSecond: 1e9, Jurisdictions: []string{"EU"}},
		{Name: "ch-fr", From: "CH", To: "FR", JPerByte: 1e-9, BytesPerSecond: 1e10, Jurisdictions: []string{"CH"}},
	}
	knownQuality(e.Learn, shape)
	data := &Data{Digest: "sha256:00", Bytes: 1e9, Jurisdictions: []string{"EU"}, Holders: []Holder{
		{Identity: "physis:de", Substrate: "cpu-de", Zone: "DE"},
		{Identity: "physis:pl", Substrate: "cpu-pl", Zone: "PL"},
		{Identity: "physis:ch", Substrate: "cpu-ch", Zone: "CH"},
	}}
	r := &Request{ID: "a", Shape: shape, Quality: 0.99, Deadline: t0.Add(2 * time.Hour), Policy: MinEnergy, Data: data, Zones: []string{"FR"}}
	d, _ := Plan(e, r)
	c := d.Chosen
	if c == nil || c.Move == nil || c.Move.From != "physis:de" || c.Move.Link != "de-fr" {
		t.Fatalf("min-energy should move from DE: %+v", c)
	}
	if fb := c.Move.Fallbacks; len(fb) != 1 || fb[0].From != "physis:pl" || fb[0].Link != "pl-fr" || math.Abs(fb[0].Joules-3e3) > 1e-6 {
		t.Fatalf("fallbacks %+v (the CH path is not allowed)", c.Move.Fallbacks)
	}
	r.Policy = Fastest
	if d, _ = Plan(e, r); d.Chosen == nil || d.Chosen.Move.From != "physis:pl" || math.Abs(d.Chosen.Move.Seconds-1) > 1e-9 {
		t.Fatalf("fastest should move from PL: %+v", d.Chosen.Move)
	}
	// PL refused FR before: the move comes from DE, with no fallback.
	data.Holders[1].Refused = []string{"cpu-fr"}
	if d, _ = Plan(e, r); d.Chosen == nil || d.Chosen.Move.From != "physis:de" || len(d.Chosen.Move.Fallbacks) != 0 {
		t.Fatalf("a refusing holder was planned: %+v", d.Chosen.Move)
	}
	// DE refused too: FR cannot get the data from anyone allowed.
	data.Holders[0].Refused = []string{"cpu-fr"}
	if d, _ = Plan(e, r); d.Chosen != nil || !slices.Contains(d.ReasonCodes, reason.MoveRefused) || !slices.Contains(d.ReasonCodes, reason.JurisdictionNotAllowed) {
		t.Fatalf("planned without an allowed holder: %+v %v", d.Chosen, d.ReasonCodes)
	}
	// Work on any holder moves nothing.
	r.Zones = []string{"PL"}
	if d, _ = Plan(e, r); d.Chosen == nil || d.Chosen.Substrate != "cpu-pl" || d.Chosen.Move != nil {
		t.Fatalf("data on a replica moved: %+v", d.Chosen)
	}
}

// Moving the result back is a step of the plan: priced from the link, it
// adds its energy to the candidate, must arrive by the deadline, and goes
// to the holder the data came from when asked so.
func TestResultReturnIsPriced(t *testing.T) {
	zones := map[string]*grid.Series{"DE": twoPhaseGrid("DE", 400, 400), "FR": twoPhaseGrid("FR", 20, 20)}
	de := &Substrate{Name: "cpu-de", Zone: "DE", Jurisdiction: "EU", Identity: "physis:de", Model: device.Builtin(device.CPU)}
	fr := &Substrate{Name: "cpu-fr", Zone: "FR", Jurisdiction: "EU", Identity: "physis:fr", Model: device.Builtin(device.CPU)}
	e := env(zones, de, fr)
	e.Links = []Link{{Name: "de-fr", From: "DE", To: "FR", JPerByte: 1e-3, BytesPerSecond: 1e3, Jurisdictions: []string{"EU"}}}
	knownQuality(e.Learn, shape)
	data := &Data{Digest: "sha256:00", Bytes: 1e3, Holder: "physis:de", HolderSubstrate: "cpu-de", Zone: "DE"}
	r := &Request{ID: "a", Shape: shape, Quality: 0.99, Deadline: t0.Add(time.Hour), Policy: MinCarbon, Data: data, Zones: []string{"FR"},
		Return: &Return{Holder: true, Bytes: 2e3}}
	d, _ := Plan(e, r)
	c := d.Chosen
	if c == nil || c.Return == nil {
		t.Fatalf("no return step: %+v", c)
	}
	b := c.Return
	if b.From != "physis:fr" || b.To != "physis:de" || b.ToSubstrate != "cpu-de" || b.Link != "de-fr" || math.Abs(b.Joules-2) > 1e-9 || math.Abs(b.Seconds-2) > 1e-9 {
		t.Fatalf("return step: %+v", b)
	}
	if !b.Start.Equal(c.Finish()) {
		t.Fatalf("return starts %v, work ends %v", b.Start, c.Finish())
	}
	without := *r
	without.Return = nil
	d2, _ := Plan(e, &without)
	if math.Abs(c.Joules-d2.Chosen.Joules-b.Joules) > 1e-9 {
		t.Fatalf("with return %.6g J, without %.6g J, the return %.6g J", c.Joules, d2.Chosen.Joules, b.Joules)
	}
	// On the holder itself the result has nowhere to go.
	r.Zones = []string{"DE"}
	if d, _ = Plan(e, r); d.Chosen == nil || d.Chosen.Return != nil {
		t.Fatalf("returned to itself: %+v", d.Chosen)
	}
	// A return that cannot arrive before the deadline drops the candidate.
	r.Zones = []string{"FR"}
	r.Return = &Return{To: "physis:de", ToSubstrate: "cpu-de", Zone: "DE", Bytes: 1e7}
	if d, _ = Plan(e, r); d.Chosen != nil || !slices.Contains(d.ReasonCodes, reason.DeadlineTooShort) {
		t.Fatalf("a return arriving after the deadline was planned: %+v", d.Chosen)
	}
	// Nor can it go where no link leads.
	r.Return = &Return{To: "physis:x", ToSubstrate: "cpu-x", Zone: "US", Bytes: 1}
	if d, _ = Plan(e, r); d.Chosen != nil || !slices.Contains(d.ReasonCodes, reason.NoLink) {
		t.Fatalf("a return with no link was planned: %+v", d.Chosen)
	}
}
