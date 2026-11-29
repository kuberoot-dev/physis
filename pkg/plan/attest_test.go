package plan

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kuberoot-dev/physis/pkg/device"
	"github.com/kuberoot-dev/physis/pkg/grid"
	"github.com/kuberoot-dev/physis/pkg/reason"
)

// A request that requires an attested location plans only on substrates
// whose zone is attested; the others are dropped with LocationNotAttested
// and the reason why. Without the requirement nothing changes.
func TestRequireAttestedLocation(t *testing.T) {
	zones := map[string]*grid.Series{"FR": twoPhaseGrid("FR", 300, 300), "GB": twoPhaseGrid("GB", 10, 10)}
	fr := &Substrate{Name: "cpu-fr", Zone: "FR", Jurisdiction: "EU", Model: device.Builtin(device.CPU), Attested: true}
	gb := &Substrate{Name: "cpu-gb", Zone: "FR", Jurisdiction: "EU", Model: device.Builtin(device.CPU), NotAttested: "Refuted (every point the measurements allow is outside FR)"}
	e := env(zones, fr, gb)
	knownQuality(e.Learn, shape)
	r := &Request{ID: "a", Shape: shape, Quality: 0.99, Deadline: t0.Add(time.Hour), Policy: MinCarbon}
	// gb declares FR; the planner takes the declaration (and FR's grid).
	if d, _ := Plan(e, r); d.Chosen == nil {
		t.Fatal("nothing planned")
	}
	r.RequireAttested = true
	d, _ := Plan(e, r)
	if d.Chosen == nil || d.Chosen.Substrate != "cpu-fr" {
		t.Fatalf("chosen %+v", d.Chosen)
	}
	if !slices.Contains(d.ReasonCodes, reason.LocationNotAttested) || !strings.Contains(strings.Join(d.Reasons, " "), "Refuted") {
		t.Fatalf("codes %v reasons %v", d.ReasonCodes, d.Reasons)
	}
	fr.Attested = false
	if d, _ = Plan(e, r); d.Chosen != nil || !slices.Equal(d.ReasonCodes, []string{reason.LocationNotAttested}) {
		t.Fatalf("planned without any attested substrate: %+v %v", d.Chosen, d.ReasonCodes)
	}
}
