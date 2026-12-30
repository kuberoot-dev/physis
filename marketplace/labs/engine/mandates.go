package main

import (
	"crypto/ed25519"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"

	"sigs.k8s.io/yaml"

	v1 "github.com/kuberoot-dev/physis/api/v1alpha1"
	"github.com/kuberoot-dev/physis/pkg/mandate"
	"github.com/kuberoot-dev/physis/pkg/plan"
	"github.com/kuberoot-dev/physis/pkg/reason"
)

// job is one problem the agent submits in the course of its day.
type job struct {
	Name string `json:"name"`
	Text string `json:"text"`
	spec v1.ProblemSpec
}

// jobs are the agent's day. The last one repeats: an agent in a loop.
func jobs() []job {
	large := v1.InstanceRef{Random: &v1.RandomGraph{N: 800, P: 0.1, Seed: 1}}
	spec := func(quality float64, zones, physics []string) v1.ProblemSpec {
		return v1.ProblemSpec{Class: string(plan.MaxCut), Instance: large, Quality: quality, DeadlineSeconds: 3600,
			Policy: string(plan.MinCarbon), Zones: zones, Physics: physics}
	}
	cpu := []string{"cpu"}
	all := []job{
		{Name: "routes", Text: "Tomorrow's routes, on whatever serves best", spec: spec(0.95, nil, nil)},
		{Name: "check", Text: "The same routes on a real CPU, to compare", spec: spec(0.95, nil, cpu)},
		{Name: "abroad", Text: "A run the agent wants in PL", spec: spec(0.95, []string{"PL"}, nil)},
		{Name: "thorough", Text: "A better cut on the CPU, with ten times more sweeps", spec: spec(0.985, nil, cpu)},
	}
	for i := range 60 {
		all = append(all, job{Name: fmt.Sprintf("loop-%d", i+1), Text: "The agent repeats the CPU run in a loop", spec: spec(0.95, nil, cpu)})
	}
	return all
}

// outcome is what the scheduler does with one job under the mandate.
type outcome struct {
	job
	Phase     string   `json:"phase"`
	Codes     []string `json:"codes"`
	Message   string   `json:"message"`
	Substrate string   `json:"substrate"`
	Zone      string   `json:"zone"`
	Joules    float64  `json:"joules"`
	EUR       float64  `json:"eur"`
	GCO2      float64  `json:"gco2"`
}

type agentDay struct {
	Jobs   []outcome `json:"jobs"`
	Joules float64   `json:"joules"` // what ran used
}

// agentDay signs the mandate as anna and lets the agent work under it. It
// follows cmd/physis-scheduler: the mandate's zones bound the plan, and the
// chosen plan has to be admitted into what is left of the day's budget.
func (e *engine) agentDay(text string) (*agentDay, error) {
	var o struct {
		APIVersion string          `json:"apiVersion"`
		Kind       string          `json:"kind"`
		Metadata   map[string]any  `json:"metadata"`
		Spec       mandate.Mandate `json:"spec"`
	}
	if err := yaml.UnmarshalStrict([]byte(text), &o); err != nil {
		return nil, err
	}
	if o.Kind != "Mandate" || o.APIVersion != v1.Group+"/v1alpha1" {
		return nil, fmt.Errorf("want a Mandate of %s/v1alpha1", v1.Group)
	}
	m := &o.Spec
	switch m.Autonomy {
	case mandate.Manual, mandate.Augmented, mandate.Directed:
	default:
		return nil, fmt.Errorf("spec.autonomy is one of %s, %s and %s", mandate.Manual, mandate.Augmented, mandate.Directed)
	}
	m.NotBefore, m.NotAfter = now.AddDate(0, 0, -1), now.AddDate(0, 0, 1)
	anna := key("anna")
	m.Sign(anna)
	if err := m.Verify(map[string]string{"anna": hex.EncodeToString(anna.Public().(ed25519.PublicKey))}); err != nil {
		return nil, err
	}

	out := &agentDay{}
	var spent mandate.Spent
	for _, j := range jobs() {
		r, err := e.admit(m, j, spent)
		if err != nil {
			return nil, err
		}
		if r.Phase == v1.PhaseSucceeded {
			spent.Joules += r.Joules
			spent.EUR += r.EUR
			spent.GCO2 += r.GCO2
		}
		out.Jobs = append(out.Jobs, *r)
	}
	out.Joules = spent.Joules
	return out, nil
}

func (e *engine) admit(m *mandate.Mandate, j job, spent mandate.Spent) (*outcome, error) {
	r := &outcome{job: j, Phase: v1.PhaseRejected}
	zones := intersect(j.spec.Zones, m.Zones)
	if len(zones) == 0 && len(m.Zones) > 0 {
		r.Codes, r.Message = []string{reason.ZoneNotAllowed}, "the problem's zones and the mandate's zones do not overlap"
		return r, nil
	}
	d, err := e.plan(&j.spec, zones)
	if err != nil {
		return nil, err
	}
	if d.Chosen == nil {
		r.Codes, r.Message = d.ReasonCodes, "no plan fits: "+strings.Join(d.ReasonCodes, ", ")
		return r, nil
	}
	c := d.Chosen
	r.Substrate, r.Zone, r.Joules, r.GCO2 = c.Substrate, c.Zone, c.Joules, c.GCO2
	v := m.Admit(now, c.Zone, c.Joules, c.EUR, c.GCO2, spent)
	if c.EUR == c.EUR { // a zone without a price has NaN
		r.EUR = c.EUR
	}
	r.Message = v.Reason
	switch {
	case !v.Allowed:
		r.Codes = []string{reason.MandateDenied}
	case v.NeedsApproval:
		r.Phase = v1.PhaseAwaitingApproval
	default:
		r.Phase = v1.PhaseSucceeded
	}
	return r, nil
}

// intersect is what both lists allow; an empty list allows every zone.
func intersect(a, b []string) []string {
	if len(a) == 0 {
		return b
	}
	return slices.DeleteFunc(slices.Clone(a), func(z string) bool { return len(b) > 0 && !slices.Contains(b, z) })
}
