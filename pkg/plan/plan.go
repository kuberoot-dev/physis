// Package plan is the physis scheduler. Given a problem stated as an outcome
// (quality, deadline, budget) rather than as resources, it enumerates every
// way to obtain it -- algorithm x effort x physics x place x start time --
// predicts each one's time, energy, carbon and money from device models,
// learned quality distributions and grid forecasts, drops what violates a
// constraint, and picks by policy. It also returns the Pareto front, so a
// human or an agent can see what the choice traded away.
package plan

import (
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"time"

	"github.com/kuberoot-dev/physis/pkg/device"
	"github.com/kuberoot-dev/physis/pkg/grid"
	"github.com/kuberoot-dev/physis/pkg/learn"
	"github.com/kuberoot-dev/physis/pkg/reason"
)

// Policy is what the requester optimises.
type Policy string

const (
	MinCarbon Policy = "min-carbon"
	MinCost   Policy = "min-cost"
	MinEnergy Policy = "min-energy"
	Fastest   Policy = "fastest"
)

// Budget caps a run; zero means no cap.
type Budget struct {
	Joules float64 `json:"joules,omitempty"`
	EUR    float64 `json:"eur,omitempty"`
	GCO2   float64 `json:"gco2,omitempty"`
}

// Request is a problem stated as an outcome.
type Request struct {
	ID    string `json:"id"`
	Shape Shape  `json:"shape"`
	// Quality is the target: cut / reference cut, or classification
	// accuracy / exact accuracy.
	Quality float64 `json:"quality"`
	// Confidence is the required lower bound on P(quality >= target).
	Confidence float64   `json:"confidence"`
	Deadline   time.Time `json:"deadline"`
	Deferrable bool      `json:"deferrable"`
	Policy     Policy    `json:"policy"`
	Budget     Budget    `json:"budget"`
	Zones      []string  `json:"zones,omitempty"` // allowed zones; empty = any
	// Jurisdictions under which the operator of a substrate may fall;
	// empty = any. Sovereignty is a constraint, not a preference (P11).
	Jurisdictions []string `json:"jurisdictions,omitempty"`
	DataZone      string   `json:"dataZone,omitempty"`
	DataBytes     float64  `json:"dataBytes,omitempty"`
	// Data is the input dataset named by its content and held by an
	// identity. When set it replaces DataZone and DataBytes: the data is
	// in the holder's zone, and every candidate on another substrate
	// carries a move step from the holder.
	Data *Data `json:"data,omitempty"`
	// Return, when set, moves the result back after the work, as a
	// priced step of the plan.
	Return *Return       `json:"return,omitempty"`
	Pin    *PinAlgorithm `json:"pin,omitempty"` // fix algorithm/physics (baselines, tests)
	// RequireAttested admits only substrates whose declared zone and
	// jurisdiction are attested by delay measurements (package locate).
	RequireAttested bool `json:"requireAttested,omitempty"`
}

// Data is a content-addressed dataset and the substrate that holds it.
type Data struct {
	Digest string  `json:"digest"`
	Bytes  float64 `json:"bytes"`
	// Holder is the identity address of the substrate holding the data,
	// HolderSubstrate its name and Zone its zone.
	Holder          string `json:"holder"`
	HolderSubstrate string `json:"holderSubstrate"`
	Zone            string `json:"zone"`
	// Jurisdictions the data may be sent to, as the holder's policy states
	// them; empty means the request's jurisdictions. The receiver's operator
	// and every jurisdiction of the path must be among them, which is the
	// rule the holder applies when it serves the data (identity.AllowSend).
	Jurisdictions []string `json:"jurisdictions,omitempty"`
	// Holders are every substrate holding the data (replicas), the one
	// above among them; empty means that one alone.
	Holders []Holder `json:"holders,omitempty"`
	// Resumable says a move of the data can stop and continue where it
	// stopped (a ranged fetch from a direct endpoint), so over a scheduled
	// link it may be split across windows; otherwise it needs one window
	// for all of it.
	Resumable bool `json:"resumable,omitempty"`
}

// Move is the step of a plan that brings the data to the substrate: the
// destination fetches it from the holder by identity, checks its digest,
// and only then computes.
type Move struct {
	// From and To are identity addresses; the substrates are named for
	// people and logs.
	From          string `json:"from"`
	FromSubstrate string `json:"fromSubstrate"`
	To            string `json:"to"`
	ToSubstrate   string `json:"toSubstrate"`
	Digest        string `json:"digest"`
	// Link is the declared link used, empty when none is declared.
	Link    string  `json:"link,omitempty"`
	Bytes   float64 `json:"bytes"`
	Joules  float64 `json:"joules"`
	Seconds float64 `json:"seconds"`
	// ModelSeconds is the link's raw prediction, before any learned
	// correction: the feedback loop compares measured moves with it.
	ModelSeconds float64 `json:"modelSeconds,omitempty"`
	// Start is the earliest time the move begins. It is chosen so that the
	// data arrives when the work is planned to start, and is never before
	// the time of planning.
	Start time.Time `json:"start"`
	// Fallbacks are the other holders the destination may fetch from,
	// cheapest first, when the move from From fails.
	Fallbacks []Source `json:"fallbacks,omitempty"`
	// Windows are the link's contact windows the move uses when the link
	// is scheduled, each from when the move may run in it to its end; the
	// move runs only inside them. Empty for an unscheduled link.
	Windows []Segment `json:"windows,omitempty"`
	// WaitSeconds is how long the data waits for windows on top of the
	// moving time; Note says which windows, for people.
	WaitSeconds float64 `json:"waitSeconds,omitempty"`
	Note        string  `json:"note,omitempty"`
}

// LinkKey names a link in the learned corrections; empty for an undeclared
// path, which has no speed to correct.
func LinkKey(link string) string {
	if link == "" {
		return ""
	}
	return "link:" + link
}

// PinAlgorithm restricts the search.
type PinAlgorithm struct {
	Physics []device.Physics
	NoDefer bool
}

// Substrate is one schedulable device.
type Substrate struct {
	Name         string        `json:"name"`
	Zone         string        `json:"zone"`
	Operator     string        `json:"operator,omitempty"`
	Jurisdiction string        `json:"jurisdiction,omitempty"`
	Model        *device.Model `json:"-"`
	// BusyUntil is the earliest the substrate can start new work when it
	// does not publish reservations.
	BusyUntil time.Time `json:"busyUntil"`
	// Reserved are intervals already promised to other work. With Slots
	// parallel slots a start is possible while fewer than Slots of them
	// overlap the run. Deferred work reserves only its own interval, not
	// everything from now until it ends.
	Reserved []Interval `json:"-"`
	Slots    int        `json:"-"`
	// Identity is the substrate's identity address (package identity), the
	// destination of a move; empty when it has none.
	Identity string `json:"identity,omitempty"`
	// Attested says the substrate's declared zone and jurisdiction are
	// attested now (package locate); NotAttested says why not, for the
	// reason given when a request requires it.
	Attested    bool   `json:"attested,omitempty"`
	NotAttested string `json:"-"`
}

// Link is a network path between two zones (or within one, From == To).
type Link struct {
	Name           string   `json:"name"`
	From, To       string   `json:"-"`
	JPerByte       float64  `json:"jPerByte"`
	LatencySeconds float64  `json:"latencySeconds"`
	BytesPerSecond float64  `json:"bytesPerSecond"`
	Jurisdictions  []string `json:"pathJurisdictions"`
	// Windows are the link's contact plan (window.go): when it carries
	// data. Empty means always, outside a disruption.
	Windows   []Window    `json:"windows,omitempty"`
	Disrupted *Disruption `json:"disrupted,omitempty"`
}

// route finds the link for moving data from one zone to another; links are
// symmetric. ok is false when links are declared and none connects the pair.
func (env *Env) route(from, to string) (Link, bool) {
	if len(env.Links) == 0 {
		if from == to || from == "" {
			return Link{JPerByte: env.IntraZoneJPerByte}, true
		}
		return Link{JPerByte: env.InterZoneJPerByte}, true
	}
	if from == "" {
		from = to
	}
	if l, ok := FindLink(env.Links, from, to); ok {
		return l, true
	}
	if from == to {
		return Link{JPerByte: env.IntraZoneJPerByte}, true
	}
	return Link{}, false
}

// FindLink finds the declared link between two zones; links are symmetric.
func FindLink(links []Link, from, to string) (Link, bool) {
	for _, l := range links {
		if (l.From == from && l.To == to) || (l.From == to && l.To == from) {
			return l, true
		}
	}
	return Link{}, false
}

// Forbidden returns a jurisdiction the link's path crosses that is not in
// allowed, or "" when the path stays within allowed (or allowed is empty).
func (l Link) Forbidden(allowed []string) string {
	if len(allowed) == 0 {
		return ""
	}
	for _, j := range l.Jurisdictions {
		if !contains(allowed, j) {
			return j
		}
	}
	return ""
}

// Interval is a reservation [From, To).
type Interval struct{ From, To time.Time }

// fit returns the first start >= t at which a run of length d overlaps fewer
// than slots reservations.
func fit(res []Interval, slots int, t time.Time, d time.Duration) time.Time {
	if slots < 1 {
		slots = 1
	}
	for i := 0; i < 1000; i++ {
		end := t.Add(d)
		n := 0
		var next time.Time
		for _, r := range res {
			if r.From.Before(end) && r.To.After(t) {
				n++
				if next.IsZero() || r.To.Before(next) {
					next = r.To
				}
			}
		}
		if n < slots {
			return t
		}
		t = next
	}
	return t
}

// Env is everything the scheduler consults.
type Env struct {
	Substrates []*Substrate
	Grid       *grid.Provider
	Learn      *learn.Store
	// Now is the decision time; forecasts are as known at Now.
	Now time.Time
	// Slot is the granularity of start times for deferrable work.
	Slot time.Duration
	// PUE multiplies device energy by facility overhead.
	PUE float64
	// TransferJPerByte between zones and within one.
	InterZoneJPerByte, IntraZoneJPerByte float64
	// Links describe the network between zones as objects with a price
	// (P11, section 4.4 of the design). When any are given, data moves only
	// along a link: a pair of zones with no link cannot exchange data, and a
	// link whose path crosses a jurisdiction the request does not allow is
	// not used. Without links the two constants above apply.
	Links []Link
	// UseActuals makes the scheduler see actual grid values instead of
	// forecasts: the oracle that bounds what forecasting costs.
	UseActuals bool
}

// Candidate is one way to run a request, with its predictions.
type Candidate struct {
	Substrate string         `json:"substrate"`
	Zone      string         `json:"zone"`
	Physics   device.Physics `json:"physics"`
	Algorithm string         `json:"algorithm"`
	Effort    string         `json:"effort"`
	Start     time.Time      `json:"start"`
	Seconds   float64        `json:"seconds"`
	Joules    float64        `json:"joules"`
	GCO2      float64        `json:"gco2"`
	EUR       float64        `json:"eur"`
	PQuality  float64        `json:"pQuality"`
	QualityN  int            `json:"qualitySamples"`
	// CarbonIntensity used, gCO2e/kWh.
	CI float64 `json:"ci"`
	// ModelSeconds and ModelJoules are the device model's raw prediction:
	// no learned correction, no facility overhead, no data movement. The
	// feedback loop compares receipts with these, not with the corrected
	// figures, or it would learn a correction of its own correction.
	ModelSeconds float64 `json:"modelSeconds"`
	ModelJoules  float64 `json:"modelJoules"`
	// Data movement: the link used, its energy and the time before the
	// data is where the work runs.
	Link        string  `json:"link,omitempty"`
	MoveJoules  float64 `json:"moveJoules,omitempty"`
	MoveSeconds float64 `json:"moveSeconds,omitempty"`
	// Move is the data movement step, present when the request names its
	// data by content and the substrate is not the holder.
	Move *Move `json:"move,omitempty"`
	// Return is the step that moves the result back, when the request
	// asks for it and the receiver is another substrate. Its energy is in
	// Joules, and the work must finish early enough for it to arrive by
	// the deadline.
	Return *Move `json:"return,omitempty"`
}

// Finish is when the run is predicted to end.
func (c Candidate) Finish() time.Time {
	return c.Start.Add(time.Duration(c.Seconds * float64(time.Second)))
}

// Decision is the outcome of planning.
type Decision struct {
	Chosen *Candidate  `json:"chosen,omitempty"`
	Pareto []Candidate `json:"pareto,omitempty"`
	Count  int         `json:"candidates"`
	// Physics lists every physics with at least one feasible candidate.
	Physics []device.Physics `json:"feasiblePhysics,omitempty"`
	Reasons []string         `json:"reasons,omitempty"` // why candidates were rejected (sample)
	// ReasonCodes are the distinct codes of every rejection (package
	// reason), not a sample: an agent can tell "over budget" from "too
	// late" without parsing Reasons.
	ReasonCodes []string `json:"reasonCodes,omitempty"`
}

// zoneAllowed reports whether a zone is in the request's allow-list.
func zoneAllowed(r *Request, z string) bool {
	if len(r.Zones) == 0 {
		return true
	}
	for _, a := range r.Zones {
		if a == z {
			return true
		}
	}
	return false
}

func pinned(r *Request, p device.Physics) bool {
	if r.Pin == nil || len(r.Pin.Physics) == 0 {
		return true
	}
	for _, x := range r.Pin.Physics {
		if x == p {
			return true
		}
	}
	return false
}

// Plan enumerates, predicts, filters and chooses.
func Plan(env *Env, r *Request) (*Decision, error) {
	if env.Slot <= 0 {
		env.Slot = 15 * time.Minute
	}
	if env.PUE <= 0 {
		env.PUE = 1
	}
	conf := r.Confidence
	if conf <= 0 {
		conf = 0.9
	}
	d := &Decision{}
	reject := func(code, format string, a ...any) {
		d.ReasonCodes = reason.Add(d.ReasonCodes, code)
		if len(d.Reasons) < 20 {
			d.Reasons = append(d.Reasons, fmt.Sprintf(format, a...))
		}
	}
	var cands []Candidate
	for _, s := range env.Substrates {
		if !zoneAllowed(r, s.Zone) {
			reject(reason.ZoneNotAllowed, "%s: zone %s not allowed", s.Name, s.Zone)
			continue
		}
		if len(r.Jurisdictions) > 0 && !contains(r.Jurisdictions, s.Jurisdiction) {
			reject(reason.JurisdictionNotAllowed, "%s: operator jurisdiction %q not allowed", s.Name, s.Jurisdiction)
			continue
		}
		if r.RequireAttested && !s.Attested {
			why := s.NotAttested
			if why == "" {
				why = "no attestation"
			}
			reject(reason.LocationNotAttested, "%s: location not attested: %s", s.Name, why)
			continue
		}
		if !pinned(r, s.Model.Physics) {
			continue
		}
		series, err := env.Grid.Zone(s.Zone)
		if err != nil {
			reject(reason.GridUnavailable, "%s: %v", s.Name, err)
			continue
		}
		for _, a := range Catalog {
			if !CanRun(s.Model, a, r.Shape) {
				continue
			}
			for _, e := range a.Efforts {
				ops, ok := EstimateOps(a, e, r.Shape)
				if !ok {
					continue
				}
				key := learn.Key{Class: string(r.Shape.Class), Algo: a.Name, Effort: e.Name, Physics: string(s.Model.Physics), SizeBucket: learn.Bucket(r.Shape.Size())}
				pq, n := env.Learn.ProbAtLeast(key, r.Quality, 1.0)
				if pq < conf {
					reject(reason.QualityUnreachable, "%s %s/%s: P(q>=%.3f) lower bound %.2f from %d runs < %.2f", s.Name, a.Name, e.Name, r.Quality, pq, n, conf)
					continue
				}
				cost := s.Model.Predict(ops)
				secs := cost.Seconds * env.Learn.Correct(s.Name, "seconds")
				joules := cost.Joules * env.Learn.Correct(s.Name, "joules") * env.PUE
				// Moving data costs energy in the networks between the zones;
				// it is charged at the mean intensity of source and
				// destination, not at the destination's alone.
				mv, ok := env.move(r, s, reject)
				if !ok {
					continue
				}
				back, ok := env.ret(r, s, mv, reject)
				if !ok {
					continue
				}
				var backSrc *grid.Series
				if back.step && back.holder.Zone != s.Zone && back.joules > 0 {
					backSrc, _ = env.Grid.Zone(back.holder.Zone)
				}
				backDur := time.Duration(back.seconds * float64(time.Second))
				moveJ, moveS, link := mv.joules, mv.seconds, mv.link
				var src *grid.Series
				if mv.from != "" && mv.from != s.Zone && moveJ > 0 {
					src, _ = env.Grid.Zone(mv.from)
				}
				dur := time.Duration(secs * float64(time.Second))
				// The work cannot start before its data has arrived. Over a
				// scheduled link the data moves only inside its windows, at
				// the first ones that carry it.
				earliest := env.Now.Add(time.Duration(moveS * float64(time.Second)))
				var win *windowed
				if mv.moves && link.Scheduled() {
					w, ok := schedule(link, env.Now, r.Deadline, moveS, link.LatencySeconds, mv.resumable)
					if !ok {
						reject(reason.NoContact, "%s: %s", s.Name, w.note)
						continue
					}
					win, earliest = &w, w.arrival
				}
				if s.BusyUntil.After(earliest) {
					earliest = s.BusyUntil
				}
				starts := []time.Time{earliest}
				if r.Deferrable && (r.Pin == nil || !r.Pin.NoDefer) {
					first := earliest.Truncate(env.Slot)
					for t := first.Add(env.Slot); !t.Add(dur).After(r.Deadline); t = t.Add(env.Slot) {
						starts = append(starts, t)
					}
				}
				for _, st := range starts {
					if len(s.Reserved) > 0 {
						st = fit(s.Reserved, s.Slots, st, dur)
					}
					avail := s.Model.AvailableAt(float64(st.Unix()), secs)
					st = time.Unix(int64(math.Ceil(avail)), 0).UTC()
					// A result going back over a scheduled link waits for its
					// window too; the deadline is for its arrival.
					var backWin *windowed
					finish := st.Add(dur + backDur)
					if back.step && back.link.Scheduled() {
						w, ok := schedule(back.link, st.Add(dur), r.Deadline, back.seconds, back.link.LatencySeconds, false)
						if !ok {
							reject(reason.NoContact, "%s %s/%s: the result cannot go back: %s", s.Name, a.Name, e.Name, w.note)
							continue
						}
						backWin, finish = &w, w.arrival
					}
					if finish.After(r.Deadline) {
						if win != nil && !env.Now.Add(time.Duration(moveS*float64(time.Second))+dur+backDur).After(r.Deadline) {
							// In time but for the wait: the window opens too late.
							reject(reason.NoContact, "%s %s/%s: %s, then the work finishes after the deadline", s.Name, a.Name, e.Name, win.note)
							continue
						}
						reject(reason.DeadlineTooShort, "%s %s/%s: finishes after deadline", s.Name, a.Name, e.Name)
						continue
					}
					ciAt := func(z *grid.Series) float64 {
						if env.UseActuals {
							return z.CarbonActual(st, dur)
						}
						return z.CarbonForecast(env.Now, st, dur)
					}
					ci := ciAt(series)
					moveCI := ci
					if src != nil {
						moveCI = (ci + ciAt(src)) / 2
					}
					backCI := ci
					if backSrc != nil {
						at := backSrc.CarbonForecast(env.Now, st.Add(dur), backDur)
						if env.UseActuals {
							at = backSrc.CarbonActual(st.Add(dur), backDur)
						}
						backCI = (ci + at) / 2
					}
					kwh := (joules + moveJ + back.joules) / 3.6e6
					gco2 := joules/3.6e6*ci + moveJ/3.6e6*moveCI + back.joules/3.6e6*backCI
					price := series.PriceAt(st, dur)
					// Unknown price stays NaN: it cannot be minimised, and a
					// zone without a published price must not look free.
					eur := math.NaN()
					if finite(price) {
						eur = kwh / 1000 * price
					}
					c := Candidate{Substrate: s.Name, Zone: s.Zone, Physics: s.Model.Physics, Algorithm: a.Name, Effort: e.Name,
						Start: st, Seconds: secs, Joules: joules + moveJ + back.joules, GCO2: gco2, EUR: eur, PQuality: pq, QualityN: n, CI: ci,
						ModelSeconds: cost.Seconds, ModelJoules: cost.Joules, MoveJoules: moveJ, MoveSeconds: moveS, Link: link.Name}
					if mv.step {
						ms := st.Add(-time.Duration(moveS * float64(time.Second)))
						if ms.Before(env.Now) {
							ms = env.Now
						}
						c.Move = &Move{From: mv.holder.Identity, FromSubstrate: mv.holder.Substrate, To: s.Identity, ToSubstrate: s.Name,
							Digest: r.Data.Digest, Link: link.Name, Bytes: r.Data.Bytes, Joules: moveJ, Seconds: moveS, ModelSeconds: mv.modelSeconds, Start: ms,
							Fallbacks: mv.fallbacks}
						if win != nil {
							c.Move.Start, c.Move.Windows, c.Move.Note = win.used[0].From, segments(win.used), win.note
							c.Move.WaitSeconds = math.Max(0, win.arrival.Sub(env.Now).Seconds()-moveS)
						}
					}
					if back.step {
						c.Return = &Move{From: s.Identity, FromSubstrate: s.Name, To: back.holder.Identity, ToSubstrate: back.holder.Substrate,
							Link: back.link.Name, Bytes: r.Return.Bytes, Joules: back.joules, Seconds: back.seconds, ModelSeconds: back.modelSeconds, Start: st.Add(dur)}
						if backWin != nil {
							c.Return.Start, c.Return.Windows, c.Return.Note = backWin.used[0].From, segments(backWin.used), backWin.note
							c.Return.WaitSeconds = math.Max(0, backWin.arrival.Sub(st.Add(dur)).Seconds()-back.seconds)
						}
					}
					if !withinBudget(r.Budget, c) {
						reject(reason.BudgetExceeded, "%s %s/%s: over budget", s.Name, a.Name, e.Name)
						continue
					}
					cands = append(cands, c)
				}
			}
		}
	}
	d.Count = len(cands)
	seen := map[device.Physics]bool{}
	for _, c := range cands {
		if !seen[c.Physics] {
			seen[c.Physics] = true
			d.Physics = append(d.Physics, c.Physics)
		}
	}
	if len(cands) == 0 {
		return d, nil
	}
	best := choose(r.Policy, cands)
	d.Chosen = &best
	d.Pareto = pareto(cands)
	return d, nil
}

// movement is the price of bringing a request's data to a substrate.
type movement struct {
	link            Link
	from            string // zone the data comes from
	joules, seconds float64
	modelSeconds    float64
	step            bool // a content-addressed move the destination executes
	holder          Holder
	fallbacks       []Source
	moves           bool // data crosses the link at all
	resumable       bool // the move may be split across contact windows
}

func withinBudget(b Budget, c Candidate) bool {
	if b.Joules > 0 && c.Joules > b.Joules {
		return false
	}
	if b.EUR > 0 && (math.IsNaN(c.EUR) || c.EUR > b.EUR) {
		return false
	}
	if b.GCO2 > 0 && c.GCO2 > b.GCO2 {
		return false
	}
	return true
}

// objective returns the quantity a policy minimises.
func objective(p Policy, c Candidate) float64 {
	switch p {
	case MinCarbon:
		return c.GCO2
	case MinCost:
		if math.IsNaN(c.EUR) {
			return math.Inf(1)
		}
		return c.EUR
	case MinEnergy:
		return c.Joules
	default:
		return float64(c.Finish().UnixNano())
	}
}

// choose picks the minimum of the objective. Values within 0.1% of each other
// count as equal, and equals go to the earlier finish, then to lower energy:
// waiting an hour to save a rounding error is not a saving.
func choose(p Policy, cs []Candidate) Candidate {
	better := func(c, b Candidate) bool {
		x, y := objective(p, c), objective(p, b)
		if p != Fastest && math.Abs(x-y) > math.Abs(y)*1e-3 {
			return x < y
		}
		if p == Fastest && x != y {
			return x < y
		}
		if !c.Finish().Equal(b.Finish()) {
			return c.Finish().Before(b.Finish())
		}
		return c.Joules < b.Joules
	}
	best := cs[0]
	for _, c := range cs[1:] {
		if better(c, best) {
			best = c
		}
	}
	return best
}

// pareto keeps candidates not dominated on (carbon, money, energy, finish).
// Where either price is unknown, money is not comparable and the other three
// axes decide.
func pareto(cs []Candidate) []Candidate {
	var out []Candidate
	for i, a := range cs {
		dominated := false
		for j, b := range cs {
			if i != j && Dominates(b, a) {
				dominated = true
				break
			}
		}
		if !dominated {
			out = append(out, a)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].GCO2 < out[j].GCO2 })
	if len(out) > 12 {
		out = out[:12]
	}
	return out
}

// Dominates reports whether b is at least as good as a on every comparable
// axis and strictly better on one.
func Dominates(b, a Candidate) bool {
	money := !math.IsNaN(a.EUR) && !math.IsNaN(b.EUR)
	if b.GCO2 > a.GCO2 || b.Joules > a.Joules || b.Finish().After(a.Finish()) || (money && b.EUR > a.EUR) {
		return false
	}
	return b.GCO2 < a.GCO2 || b.Joules < a.Joules || b.Finish().Before(a.Finish()) || (money && b.EUR < a.EUR)
}

func (c Candidate) MarshalJSON() ([]byte, error) {
	type alias Candidate
	var eur *float64
	if !math.IsNaN(c.EUR) {
		v := c.EUR
		eur = &v
	}
	return json.Marshal(struct {
		alias
		EUR *float64 `json:"eur"`
	}{alias(c), eur})
}

// UnmarshalJSON reads null back as NaN.
func (c *Candidate) UnmarshalJSON(b []byte) error {
	type alias Candidate
	aux := struct {
		*alias
		EUR *float64 `json:"eur"`
	}{alias: (*alias)(c)}
	if err := json.Unmarshal(b, &aux); err != nil {
		return err
	}
	c.EUR = math.NaN()
	if aux.EUR != nil {
		c.EUR = *aux.EUR
	}
	return nil
}

func contains(xs []string, x string) bool {
	for _, y := range xs {
		if y == x {
			return true
		}
	}
	return false
}
