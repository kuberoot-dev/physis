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

// Data named by content: a candidate on another substrate than the holder
// carries a move step from the holder's identity to its own, priced from
// the link and timed so the data arrives when the work starts; on the
// holder itself there is nothing to move.
func TestContentAddressedDataPlansAMove(t *testing.T) {
	zones := map[string]*grid.Series{"DE": twoPhaseGrid("DE", 400, 400), "FR": twoPhaseGrid("FR", 20, 20)}
	holder := &Substrate{Name: "cpu-de", Zone: "DE", Jurisdiction: "EU", Identity: "physis:holder", Model: device.Builtin(device.CPU)}
	dest := &Substrate{Name: "cpu-fr", Zone: "FR", Jurisdiction: "EU", Identity: "physis:dest", Model: device.Builtin(device.CPU)}
	e := env(zones, holder, dest)
	e.Links = []Link{{Name: "de-fr", From: "DE", To: "FR", JPerByte: 1e-6, BytesPerSecond: 1e8, Jurisdictions: []string{"EU"}}}
	knownQuality(e.Learn, shape)
	data := &Data{Digest: "sha256:00", Bytes: 1e9, Holder: "physis:holder", HolderSubstrate: "cpu-de", Zone: "DE"}
	r := &Request{ID: "a", Shape: shape, Quality: 0.99, Deadline: t0.Add(time.Hour), Policy: MinCarbon, Data: data, Zones: []string{"FR"}}
	d, _ := Plan(e, r)
	c := d.Chosen
	if c == nil || c.Substrate != "cpu-fr" || c.Move == nil {
		t.Fatalf("expected a move to FR: %+v", c)
	}
	m := c.Move
	if m.From != "physis:holder" || m.To != "physis:dest" || m.FromSubstrate != "cpu-de" || m.ToSubstrate != "cpu-fr" || m.Link != "de-fr" || m.Digest != data.Digest {
		t.Fatalf("move step: %+v", m)
	}
	if m.Bytes != 1e9 || math.Abs(m.Joules-1e3) > 1e-6 || math.Abs(m.Seconds-10) > 1e-9 || m.ModelSeconds != m.Seconds {
		t.Fatalf("move not priced from the link: %+v", m)
	}
	if c.MoveJoules != m.Joules || c.MoveSeconds != m.Seconds || c.Link != m.Link {
		t.Fatalf("candidate and its move step disagree: %+v", c)
	}
	if m.Start.Before(t0) || m.Start.Add(10*time.Second).After(c.Start) {
		t.Fatalf("move starts %v, work %v: the data would arrive late", m.Start, c.Start)
	}
	// On the holder there is nothing to move.
	r.Zones = []string{"DE"}
	if d, _ = Plan(e, r); d.Chosen == nil || d.Chosen.Substrate != "cpu-de" || d.Chosen.Move != nil || d.Chosen.MoveJoules != 0 {
		t.Fatalf("data on the holder moved: %+v", d.Chosen)
	}
	// Measured moves correct the link's time, not its model.
	r.Zones = []string{"FR"}
	e.Learn.Measure(LinkKey("de-fr"), "seconds", 20, 10)
	if d, _ = Plan(e, r); d.Chosen == nil || d.Chosen.Move == nil || math.Abs(d.Chosen.Move.Seconds-20) > 1e-9 || d.Chosen.Move.ModelSeconds != 10 {
		t.Fatalf("learned link time not applied: %+v", d.Chosen)
	}
	// Data named by zone and size is priced as before, with no step.
	r.Data, r.DataZone, r.DataBytes = nil, "DE", 1e9
	if d, _ = Plan(e, r); d.Chosen == nil || d.Chosen.Move != nil || d.Chosen.MoveJoules == 0 {
		t.Fatalf("named data: %+v", d.Chosen)
	}
}

// The planner does not order a move the holder would refuse: a receiver
// outside the data's jurisdictions, or a path through one, is dropped with
// JurisdictionNotAllowed; a receiver without an identity cannot be sent to.
func TestMoveRefusedByJurisdiction(t *testing.T) {
	zones := map[string]*grid.Series{"DE": twoPhaseGrid("DE", 400, 400), "FR": twoPhaseGrid("FR", 20, 20), "GB": twoPhaseGrid("GB", 10, 10)}
	holder := &Substrate{Name: "cpu-de", Zone: "DE", Jurisdiction: "EU", Identity: "physis:holder", Model: device.Builtin(device.CPU)}
	gb := &Substrate{Name: "cpu-gb", Zone: "GB", Jurisdiction: "UK", Identity: "physis:gb", Model: device.Builtin(device.CPU)}
	fr := &Substrate{Name: "cpu-fr", Zone: "FR", Jurisdiction: "EU", Identity: "physis:fr", Model: device.Builtin(device.CPU)}
	e := env(zones, holder, gb, fr)
	e.Links = []Link{
		{Name: "de-gb", From: "DE", To: "GB", JPerByte: 1e-6, BytesPerSecond: 1e8, Jurisdictions: []string{"EU", "UK"}},
		{Name: "de-fr", From: "DE", To: "FR", JPerByte: 1e-6, BytesPerSecond: 1e8, Jurisdictions: []string{"EU", "CH"}},
	}
	knownQuality(e.Learn, shape)
	data := &Data{Digest: "sha256:00", Bytes: 1e3, Holder: "physis:holder", HolderSubstrate: "cpu-de", Zone: "DE", Jurisdictions: []string{"EU", "CH"}}
	r := &Request{ID: "a", Shape: shape, Quality: 0.99, Deadline: t0.Add(time.Hour), Policy: MinCarbon, Data: data}
	d, _ := Plan(e, r)
	// GB has the cleanest grid, but the data may not go to the UK.
	if d.Chosen == nil || d.Chosen.Substrate != "cpu-fr" || d.Chosen.Move == nil {
		t.Fatalf("expected the move to FR, not to the UK: %+v", d.Chosen)
	}
	if !slices.Contains(d.ReasonCodes, reason.JurisdictionNotAllowed) {
		t.Fatalf("codes %v", d.ReasonCodes)
	}
	for _, c := range d.Pareto {
		if c.Substrate == "cpu-gb" {
			t.Fatalf("a UK candidate survived: %+v", c)
		}
	}
	// The data allows only EU: the FR path through CH is refused too, and
	// only the holder itself remains.
	data.Jurisdictions = []string{"EU"}
	if d, _ = Plan(e, r); d.Chosen == nil || d.Chosen.Substrate != "cpu-de" || d.Chosen.Move != nil {
		t.Fatalf("a path through CH was planned: %+v", d.Chosen)
	}
	// Without data jurisdictions, the request's apply to the move.
	data.Jurisdictions, r.Jurisdictions = nil, []string{"EU"}
	if d, _ = Plan(e, r); d.Chosen == nil || d.Chosen.Substrate != "cpu-de" {
		t.Fatalf("request jurisdictions not applied to the move: %+v", d.Chosen)
	}
	// A receiver without an identity cannot receive.
	r.Jurisdictions, data.Jurisdictions = nil, []string{"EU", "CH"}
	fr.Identity = ""
	r.Zones = []string{"FR"}
	if d, _ = Plan(e, r); d.Chosen != nil || !slices.Contains(d.ReasonCodes, reason.NoLink) {
		t.Fatalf("planned a move to a substrate with no identity: %+v %v", d.Chosen, d.ReasonCodes)
	}
}
