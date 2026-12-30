package main

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"testing"

	"github.com/kuberoot-dev/physis/pkg/reason"
)

func testEngine(t *testing.T) *engine {
	t.Helper()
	fleet, err := os.ReadFile("../../../hack/fleet.tsv")
	if err != nil {
		t.Fatal(err)
	}
	learned, err := os.ReadFile("../../../results/learn.json")
	if err != nil {
		t.Fatal(err)
	}
	e, err := newEngine(string(fleet), string(learned))
	if err != nil {
		t.Fatal(err)
	}
	return e
}

// problemWith is the labs' Problem with further fields.
func problemWith(fields string) string {
	return `{"apiVersion": "physis.kuberoot.dev/v1alpha1", "kind": "Problem", "metadata": {"name": "x"},
	  "spec": {"class": "maxcut", "instance": {"random": {"n": 800, "p": 0.1, "seed": 1}}, "deadlineSeconds": 86400, ` + fields + `}}`
}

func mandateWith(fields string) string {
	return `{"apiVersion": "physis.kuberoot.dev/v1alpha1", "kind": "Mandate", "metadata": {"name": "x"}, "spec": {"principal": "anna", "namespace": "lab", ` + fields + `}}`
}

// The labs ask questions about these plans, so the answers have to stay true.
func TestPoliciesDiffer(t *testing.T) {
	e := testEngine(t)
	for policy, want := range map[string]string{"min-carbon": "FR 12", "min-cost": "DE 12", "min-energy": "DE 17", "fastest": "DE 17"} {
		a, err := e.planYAML(problemWith(`"quality": 0.95, "deferrable": true, "physics": ["cpu"], "policy": "` + policy + `"`))
		if err != nil || a.Chosen == nil {
			t.Fatalf("%s: no plan: %v", policy, err)
		}
		if got := fmt.Sprintf("%s %d", a.Chosen.Zone, a.Chosen.Start.Hour()); got != want {
			t.Errorf("%s: planned in %s, want %s", policy, got, want)
		}
	}
}

func TestRefusalNamesItsCause(t *testing.T) {
	e := testEngine(t)
	fields := `"quality": 0.99, "policy": "min-energy", "jurisdictions": ["UK"], "budget": {"joules": 5}`
	a, err := e.planYAML(problemWith(fields + `, "physics": ["cpu"]`))
	if err != nil {
		t.Fatal(err)
	}
	if a.Chosen != nil || !slices.Contains(a.ReasonCodes, reason.BudgetExceeded) {
		t.Fatalf("on a CPU: chosen %+v, codes %v", a.Chosen, a.ReasonCodes)
	}
	if a, err = e.planYAML(problemWith(fields)); err != nil || a.Chosen == nil || a.Chosen.Zone != "GB" {
		t.Fatalf("on any physics: %+v, %v", a, err)
	}
}

func TestEveryForgeryShows(t *testing.T) {
	e := testEngine(t)
	for kind := range kinds {
		c, err := e.forgedChain(kind)
		if err != nil {
			t.Fatal(err)
		}
		var texts []string
		var bad, badKeyless int
		for _, r := range c.Receipts {
			b, err := json.Marshal(r)
			if err != nil {
				t.Fatal(err)
			}
			texts = append(texts, string(b))
			for _, k := range []string{c.Key, ""} {
				v, err := verify(&request{Receipt: string(b), Key: k})
				if err != nil {
					t.Fatal(err)
				}
				switch {
				case v.Error == "":
				case k == "":
					badKeyless++
				default:
					bad++
				}
			}
		}
		v, err := verify(&request{Chain: texts, Key: c.Key})
		if err != nil {
			t.Fatal(err)
		}
		if v.Error == "" {
			t.Errorf("%s: the chain verifies", c.Kind)
		}
		// What tells the three apart, one receipt at a time.
		want := map[string][2]int{"edited": {1, 1}, "foreign": {3, 0}, "removed": {0, 0}}[c.Kind]
		if got := [2]int{bad, badKeyless}; got != want {
			t.Errorf("%s: %v receipts fail with the published key and with their own, want %v", c.Kind, got, want)
		}
	}
}

func TestMandateBoundsTheDay(t *testing.T) {
	e := testEngine(t)
	phase := func(d *agentDay, name string) string {
		i := slices.IndexFunc(d.Jobs, func(o outcome) bool { return o.Name == name })
		return d.Jobs[i].Phase
	}
	free, err := e.agentDay(mandateWith(`"autonomy": "directed"`))
	if err != nil {
		t.Fatal(err)
	}
	if free.Joules < 100 || phase(free, "abroad") != "Succeeded" || phase(free, "thorough") != "Succeeded" {
		t.Fatalf("a mandate without limits limits: %v J", free.Joules)
	}
	bound, err := e.agentDay(mandateWith(`"autonomy": "augmented", "approveAboveJoules": 10, "joulesPerDay": 50, "zones": ["FR", "DE"]`))
	if err != nil {
		t.Fatal(err)
	}
	if bound.Joules > 50 || phase(bound, "routes") != "Succeeded" || phase(bound, "check") != "Succeeded" ||
		phase(bound, "abroad") != "Rejected" || phase(bound, "thorough") != "AwaitingApproval" || phase(bound, "loop-60") != "Rejected" {
		t.Errorf("the lab's mandate does not do what the lab asks for: %v J", bound.Joules)
	}
}

func TestProblemsAreRead(t *testing.T) {
	e := testEngine(t)
	for _, text := range []string{"", "a: [", problemWith(`"quality": 0.95, "policy": "cheap"`), problemWith(`"quality": 0.95, "policy": "fastest", "color": "red"`)} {
		if a, err := e.planYAML(text); err == nil {
			t.Errorf("%q: accepted: %+v", text, a)
		}
	}
}
