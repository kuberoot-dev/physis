// Command engine is what the browser labs compute with: the planner, the
// solvers, the receipts and the mandates of physis, compiled to WebAssembly.
// Natively it answers requests from the standard input, one JSON per line.
//
// The time and the grids of the labs are fixed (grid.Example, which is
// invented data), so that everyone gets the same plans.
package main

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"sigs.k8s.io/yaml"

	v1 "github.com/kuberoot-dev/physis/api/v1alpha1"
	"github.com/kuberoot-dev/physis/pkg/device"
	"github.com/kuberoot-dev/physis/pkg/grid"
	"github.com/kuberoot-dev/physis/pkg/learn"
	"github.com/kuberoot-dev/physis/pkg/plan"
	"github.com/kuberoot-dev/physis/pkg/problem"
)

// now is when every lab takes place.
var now = time.Date(2026, 6, 15, 17, 0, 0, 0, time.UTC)

type engine struct {
	substrates []*plan.Substrate
	learn      *learn.Store
	grid       *grid.Provider
	shapes     map[v1.RandomGraph]plan.Shape
}

// request is what a page asks; Op says which fields count.
type request struct {
	Op string `json:"op"`

	Fleet string `json:"fleet,omitempty"` // load: hack/fleet.tsv
	Learn string `json:"learn,omitempty"` // load: results/learn.json

	Problem string `json:"problem,omitempty"` // plan: a Problem in YAML

	Kind    int      `json:"kind,omitempty"`    // chain: which forgery
	Receipt string   `json:"receipt,omitempty"` // verify: a receipt in JSON
	Chain   []string `json:"chain,omitempty"`   // verify: receipts, oldest first
	Key     string   `json:"key,omitempty"`     // verify: the key to trust

	Mandate string `json:"mandate,omitempty"` // day: a Mandate in YAML
}

func newEngine(fleet, learned string) (*engine, error) {
	e := &engine{grid: grid.Example(now), shapes: map[v1.RandomGraph]plan.Shape{}}
	var err error
	if e.learn, err = learn.Load(strings.NewReader(learned)); err != nil {
		return nil, err
	}
	for line := range strings.Lines(fleet) {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		c := strings.Split(line, "\t")
		if len(c) != 6 {
			return nil, fmt.Errorf("substrate %q: %d columns, want 6", line, len(c))
		}
		slots, err := strconv.Atoi(c[5])
		if err != nil {
			return nil, fmt.Errorf("substrate %q: %w", line, err)
		}
		m := device.Builtin(device.Physics(c[1]))
		if m == nil {
			return nil, fmt.Errorf("substrate %q: unknown physics", line)
		}
		e.substrates = append(e.substrates, &plan.Substrate{Name: c[0], Zone: c[2], Operator: c[3], Jurisdiction: c[4], Slots: slots, Model: m})
	}
	return e, nil
}

func (e *engine) answer(r *request) (any, error) {
	switch r.Op {
	case "grid":
		return e.day(), nil
	case "plan":
		return e.planYAML(r.Problem)
	case "chain":
		return e.forgedChain(r.Kind)
	case "verify":
		return verify(r)
	case "day":
		return e.agentDay(r.Mandate)
	}
	return nil, fmt.Errorf("unknown op %q", r.Op)
}

// hour is the forecast for one hour of one zone.
type hour struct {
	Time time.Time `json:"time"`
	CI   float64   `json:"ci"`
	EUR  *float64  `json:"eur"` // EUR/MWh; null where the zone publishes no price
}

// day is the forecast of each zone for the next 24 hours, as known now.
func (e *engine) day() map[string][]hour {
	out := map[string][]hour{}
	for _, name := range e.grid.Names() {
		s := e.grid.Zones[name]
		for i := range 25 {
			t := now.Add(time.Duration(i) * time.Hour)
			h := hour{Time: t, CI: s.CarbonForecast(now, t, time.Hour)}
			if p := s.PriceAt(t, time.Hour); p == p {
				h.EUR = &p
			}
			out[name] = append(out[name], h)
		}
	}
	return out
}

// planned is the answer to a Problem: what the scheduler would write into its
// status.
type planned struct {
	Spec     v1.ProblemSpec `json:"spec"`
	Deadline time.Time      `json:"deadline"`
	*plan.Decision
}

func (e *engine) planYAML(text string) (*planned, error) {
	var p struct {
		APIVersion string         `json:"apiVersion"`
		Kind       string         `json:"kind"`
		Metadata   map[string]any `json:"metadata"`
		Spec       v1.ProblemSpec `json:"spec"`
	}
	if err := yaml.UnmarshalStrict([]byte(text), &p); err != nil {
		return nil, err
	}
	if p.Kind != "Problem" || p.APIVersion != v1.Group+"/v1alpha1" {
		return nil, fmt.Errorf("want a Problem of %s/v1alpha1", v1.Group)
	}
	d, err := e.plan(&p.Spec, nil)
	if err != nil {
		return nil, err
	}
	return &planned{Spec: p.Spec, Deadline: deadline(&p.Spec), Decision: d}, nil
}

func deadline(s *v1.ProblemSpec) time.Time {
	if s.Deadline != nil {
		return *s.Deadline
	}
	return now.Add(time.Duration(s.DeadlineSeconds) * time.Second)
}

// plan asks the planner with the constants cmd/physis-scheduler gives it.
func (e *engine) plan(s *v1.ProblemSpec, zones []string) (*plan.Decision, error) {
	if s.Class != string(plan.MaxCut) || s.Instance.Random == nil {
		return nil, fmt.Errorf("the labs solve class maxcut on instance.random")
	}
	ref := *s.Instance.Random
	if ref.N < 2 || ref.N > 2000 || ref.P <= 0 || ref.P > 1 {
		return nil, fmt.Errorf("instance.random wants n from 2 to 2000 and p up to 1")
	}
	if s.DeadlineSeconds <= 0 && s.Deadline == nil {
		return nil, fmt.Errorf("spec.deadlineSeconds is missing")
	}
	switch plan.Policy(s.Policy) {
	case plan.MinCarbon, plan.MinCost, plan.MinEnergy, plan.Fastest:
	default:
		return nil, fmt.Errorf("spec.policy is one of %s, %s, %s and %s", plan.MinCarbon, plan.MinCost, plan.MinEnergy, plan.Fastest)
	}
	shape, ok := e.shapes[ref]
	if !ok {
		g := problem.RandomGraph(ref.N, ref.P, ref.Seed)
		shape = plan.Shape{Class: plan.MaxCut, N: g.N, DegreeSum: g.DegreeSum()}
		e.shapes[ref] = shape
	}
	if zones == nil {
		zones = s.Zones
	}
	r := &plan.Request{Shape: shape, Quality: s.Quality, Confidence: s.Confidence, Deadline: deadline(s), Deferrable: s.Deferrable,
		Policy: plan.Policy(s.Policy), Budget: s.Budget, Zones: zones, Jurisdictions: s.Jurisdictions}
	if len(s.Physics) > 0 {
		r.Pin = &plan.PinAlgorithm{}
		for _, p := range s.Physics {
			r.Pin.Physics = append(r.Pin.Physics, device.Physics(p))
		}
	}
	const interZone = 4.77e-6
	return plan.Plan(&plan.Env{Substrates: e.substrates, Grid: e.grid, Learn: e.learn, Now: now, PUE: 1.2,
		InterZoneJPerByte: interZone, IntraZoneJPerByte: interZone / 10}, r)
}

// serve answers one request in JSON; load has to be the first.
func (l *lab) serve(text string) (string, error) {
	var r request
	if err := json.Unmarshal([]byte(text), &r); err != nil {
		return "", err
	}
	if r.Op == "load" {
		e, err := newEngine(r.Fleet, r.Learn)
		if err != nil {
			return "", err
		}
		l.engine = e
		return "{}", nil
	}
	if l.engine == nil {
		return "", fmt.Errorf("%s before load", r.Op)
	}
	a, err := l.answer(&r)
	if err != nil {
		return "", err
	}
	b, err := json.Marshal(a)
	return string(b), err
}

type lab struct{ *engine }
