package plan

import (
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kuberoot-dev/physis/pkg/device"
	"github.com/kuberoot-dev/physis/pkg/grid"
	"github.com/kuberoot-dev/physis/pkg/reason"
)

func at(h, m int) time.Time { return t0.Add(time.Duration(h)*time.Hour + time.Duration(m)*time.Minute) }

func TestWindowForms(t *testing.T) {
	// Every 6 h from 02:00 UTC, for 30 min.
	rec := Window{Period: 6 * time.Hour, Offset: 2 * time.Hour, Duration: 30 * time.Minute}
	got := Link{Windows: []Window{rec}}.Contacts(at(0, 0), at(24, 0))
	want := []Interval{{at(2, 0), at(2, 30)}, {at(8, 0), at(8, 30)}, {at(14, 0), at(14, 30)}, {at(20, 0), at(20, 30)}}
	if !slices.Equal(got, want) {
		t.Fatalf("recurring: %v, want %v", got, want)
	}
	// A window already open at the start is clipped, not lost.
	if got := (Link{Windows: []Window{rec}}).Contacts(at(2, 10), at(3, 0)); !slices.Equal(got, []Interval{{at(2, 10), at(2, 30)}}) {
		t.Fatalf("clipped: %v", got)
	}
	// Cron: 10:15 and 22:15 every day, 20 min; t0 is a Wednesday.
	cron := Window{Cron: "15 10,22 * * *", Duration: 20 * time.Minute}
	if got := (Link{Windows: []Window{cron}}).Contacts(at(0, 0), at(24, 0)); !slices.Equal(got, []Interval{{at(10, 15), at(10, 35)}, {at(22, 15), at(22, 35)}}) {
		t.Fatalf("cron: %v", got)
	}
	// Cron by day of week: Thursdays only (day 4), every 30 minutes from
	// 08:00 to 09:59, 30 min: one merged window 08:00-10:30 on day 2.
	thu := Window{Cron: "*/30 8-9 * * 4", Duration: 30 * time.Minute}
	if got := (Link{Windows: []Window{thu}}).Contacts(at(0, 0), at(48, 0)); !slices.Equal(got, []Interval{{at(32, 0), at(34, 0)}}) {
		t.Fatalf("cron by weekday: %v", got)
	}
	// Explicit windows merge with others where they overlap.
	ex := Window{Start: at(2, 20), End: at(3, 0)}
	if got := (Link{Windows: []Window{rec, ex}}).Contacts(at(0, 0), at(4, 0)); !slices.Equal(got, []Interval{{at(2, 0), at(3, 0)}}) {
		t.Fatalf("merge: %v", got)
	}
	// A disruption cuts the plan; one without an end cuts everything after.
	l := Link{Windows: []Window{rec}, Disrupted: &Disruption{Since: at(8, 10), Until: at(14, 10)}}
	if got := l.Contacts(at(0, 0), at(24, 0)); !slices.Equal(got, []Interval{{at(2, 0), at(2, 30)}, {at(8, 0), at(8, 10)}, {at(14, 10), at(14, 30)}, {at(20, 0), at(20, 30)}}) {
		t.Fatalf("disrupted: %v", got)
	}
	open := Link{Disrupted: &Disruption{Since: at(1, 0)}}
	if got := open.Contacts(at(0, 0), at(24, 0)); !slices.Equal(got, []Interval{{at(0, 0), at(1, 0)}}) {
		t.Fatalf("open-ended disruption: %v", got)
	}
	// A link with no windows is always up.
	if got := (Link{}).Contacts(at(0, 0), at(1, 0)); !slices.Equal(got, []Interval{{at(0, 0), at(1, 0)}}) || (Link{}).Scheduled() {
		t.Fatalf("unscheduled link: %v", got)
	}
	if ok, until, _ := (Link{Windows: []Window{rec}}).OpenAt(at(2, 5), at(24, 0)); !ok || !until.Equal(at(2, 30)) {
		t.Fatalf("OpenAt inside a window: %v %v", ok, until)
	}
	if ok, _, next := (Link{Windows: []Window{rec}}).OpenAt(at(3, 0), at(24, 0)); ok || !next.Equal(at(8, 0)) {
		t.Fatalf("OpenAt between windows: %v next %v", ok, next)
	}
	// Malformed windows open nothing, and a link made only of them is closed.
	for _, w := range []Window{
		{Period: time.Hour, Duration: 2 * time.Hour},
		{Period: time.Hour},
		{Cron: "61 * * * *", Duration: time.Minute},
		{Cron: "* * *", Duration: time.Minute},
		{Cron: "* * * * *"},
		{Start: at(2, 0), End: at(1, 0)},
		{Start: at(1, 0), End: at(2, 0), Period: time.Hour, Duration: time.Minute},
		{},
	} {
		if w.Validate() == nil {
			t.Errorf("%+v validated", w)
		}
		if got := (Link{Windows: []Window{w}}).Contacts(at(0, 0), at(24, 0)); len(got) != 0 {
			t.Errorf("malformed %+v opened %v", w, got)
		}
	}
}

func TestTransfer(t *testing.T) {
	cs := []Interval{{at(1, 0), at(1, 10)}, {at(2, 0), at(2, 30)}}
	// Fits the first window.
	used, arr, ok := Transfer(cs, at(0, 0), 5*time.Minute, time.Second, false)
	if !ok || len(used) != 1 || !arr.Equal(at(1, 5).Add(time.Second)) {
		t.Fatalf("one window: %v %v %v", used, arr, ok)
	}
	// 20 minutes: not in the first window; whole in the second when not
	// resumable, split across both when resumable (10 min, then 10 min and
	// the latency paid again).
	if used, arr, ok = Transfer(cs, at(0, 0), 20*time.Minute, time.Second, false); !ok || len(used) != 1 || !used[0].From.Equal(at(2, 0)) || !arr.Equal(at(2, 20).Add(time.Second)) {
		t.Fatalf("not resumable: %v %v %v", used, arr, ok)
	}
	if used, arr, ok = Transfer(cs, at(0, 0), 20*time.Minute, time.Second, true); !ok || len(used) != 2 || !arr.Equal(at(2, 10).Add(2*time.Second)) {
		t.Fatalf("resumable: %v %v %v", used, arr, ok)
	}
	// 45 minutes do not fit at all.
	if _, _, ok = Transfer(cs, at(0, 0), 45*time.Minute, 0, true); ok {
		t.Fatal("45 minutes fit in 40")
	}
}

// windowEnv: data in DE, the only receiver in FR over a link with a
// contact plan; the link moves 1e9 bytes in 10 s at full speed.
func windowEnv(windows []Window) (*Env, *Request) {
	zones := map[string]*grid.Series{"DE": twoPhaseGrid("DE", 400, 400), "FR": twoPhaseGrid("FR", 20, 20)}
	holder := &Substrate{Name: "cpu-de", Zone: "DE", Jurisdiction: "EU", Identity: "physis:holder", Model: device.Builtin(device.CPU)}
	dest := &Substrate{Name: "cpu-fr", Zone: "FR", Jurisdiction: "EU", Identity: "physis:dest", Model: device.Builtin(device.CPU)}
	e := env(zones, holder, dest)
	e.Links = []Link{{Name: "de-fr", From: "DE", To: "FR", JPerByte: 1e-6, BytesPerSecond: 1e8, Jurisdictions: []string{"EU"}, Windows: windows}}
	knownQuality(e.Learn, shape)
	data := &Data{Digest: "sha256:00", Bytes: 1e9, Holder: "physis:holder", HolderSubstrate: "cpu-de", Zone: "DE", Resumable: true}
	return e, &Request{ID: "a", Shape: shape, Quality: 0.99, Deadline: t0.Add(6 * time.Hour), Policy: Fastest, Data: data, Zones: []string{"FR"}}
}

// The move waits for the next window and runs inside it; the work starts
// when the data has arrived.
func TestPlanAcrossWindows(t *testing.T) {
	e, r := windowEnv([]Window{{Period: 2 * time.Hour, Offset: time.Hour, Duration: 5 * time.Minute}})
	d, _ := Plan(e, r)
	c := d.Chosen
	if c == nil || c.Move == nil {
		t.Fatalf("no move planned: %+v %v", c, d.Reasons)
	}
	m := c.Move
	if len(m.Windows) != 1 || !m.Windows[0].Start.Equal(at(1, 0)) || !m.Windows[0].End.Equal(at(1, 5)) || !m.Start.Equal(at(1, 0)) {
		t.Fatalf("move not in the window at 01:00: %+v", m)
	}
	if c.Start.Before(at(1, 0).Add(10 * time.Second)) {
		t.Fatalf("work starts %v, before the data arrives", c.Start)
	}
	if math.Abs(m.WaitSeconds-3600) > 1 || !strings.Contains(m.Note, "de-fr") {
		t.Fatalf("wait %v, note %q", m.WaitSeconds, m.Note)
	}
	// Without a window the same plan moves at once: backward compatible.
	e, r = windowEnv(nil)
	if d, _ = Plan(e, r); d.Chosen == nil || d.Chosen.Move == nil || d.Chosen.Move.Windows != nil || d.Chosen.Move.WaitSeconds != 0 || d.Chosen.Start.After(t0.Add(time.Minute)) {
		t.Fatalf("no windows: %+v", d.Chosen)
	}
	// Data named by zone and size waits for the window too, with no step.
	e, r = windowEnv([]Window{{Start: at(3, 0), End: at(3, 30)}})
	r.Data, r.DataZone, r.DataBytes = nil, "DE", 1e9
	if d, _ = Plan(e, r); d.Chosen == nil || d.Chosen.Start.Before(at(3, 0)) {
		t.Fatalf("named data did not wait for the window: %+v", d.Chosen)
	}
}

// The next window is too late for the deadline: refused as NoContact, with
// the window in the reason.
func TestDeadlineInfeasibleBecauseNextWindowIsLate(t *testing.T) {
	// The data would arrive exactly at the deadline, leaving no time to compute.
	e, r := windowEnv([]Window{{Start: at(5, 59).Add(50 * time.Second), End: at(7, 0)}})
	d, _ := Plan(e, r)
	if d.Chosen != nil {
		t.Fatalf("planned with the window after the deadline: %+v", d.Chosen)
	}
	if !slices.Contains(d.ReasonCodes, reason.NoContact) {
		t.Fatalf("codes %v, reasons %v", d.ReasonCodes, d.Reasons)
	}
	found := false
	for _, s := range d.Reasons {
		found = found || strings.Contains(s, "link de-fr") && strings.Contains(s, "finishes after the deadline")
	}
	if !found {
		t.Fatalf("no reason names the link: %v", d.Reasons)
	}
	// A window after the deadline is no window.
	e, r = windowEnv([]Window{{Start: at(7, 0), End: at(8, 0)}})
	if d, _ = Plan(e, r); d.Chosen != nil || !slices.Contains(d.ReasonCodes, reason.NoContact) {
		t.Fatalf("window after the deadline: %+v %v", d.Chosen, d.ReasonCodes)
	}
	// A disrupted link: refused the same way, the reason says so.
	e, r = windowEnv(nil)
	e.Links[0].Disrupted = &Disruption{Since: t0.Add(-time.Hour), Reason: "fibre cut"}
	if d, _ = Plan(e, r); d.Chosen != nil || !slices.Contains(d.ReasonCodes, reason.NoContact) || !strings.Contains(strings.Join(d.Reasons, " "), "fibre cut") {
		t.Fatalf("disrupted: %+v %v %v", d.Chosen, d.ReasonCodes, d.Reasons)
	}
}

// A move longer than any one window: split across two when resumable,
// refused when not.
func TestMoveSplitAcrossTwoWindows(t *testing.T) {
	// 1e9 bytes at 1e8 B/s is 10 s; windows of 6 s.
	ws := []Window{{Start: at(1, 0), End: at(1, 0).Add(6 * time.Second)}, {Start: at(2, 0), End: at(2, 0).Add(6 * time.Second)}}
	e, r := windowEnv(ws)
	d, _ := Plan(e, r)
	if d.Chosen == nil || d.Chosen.Move == nil || len(d.Chosen.Move.Windows) != 2 {
		t.Fatalf("not split: %+v %v", d.Chosen, d.Reasons)
	}
	m := d.Chosen.Move
	if !m.Windows[0].Start.Equal(at(1, 0)) || !m.Windows[1].Start.Equal(at(2, 0)) || d.Chosen.Start.Before(at(2, 0).Add(4*time.Second)) {
		t.Fatalf("windows %+v, work at %v", m.Windows, d.Chosen.Start)
	}
	r.Data.Resumable = false
	if d, _ = Plan(e, r); d.Chosen != nil || !slices.Contains(d.ReasonCodes, reason.NoContact) {
		t.Fatalf("a move that cannot resume was split: %+v %v", d.Chosen, d.ReasonCodes)
	}
}

// A result going back over a scheduled link waits for a window too, and
// the deadline is for its arrival.
func TestReturnInsideWindows(t *testing.T) {
	// One window of 15 s: the data (10 s) arrives, but the result (10 s)
	// does not fit after it.
	e, r := windowEnv([]Window{{Start: at(1, 0), End: at(1, 0).Add(15 * time.Second)}})
	r.Return = &Return{Holder: true, Bytes: 1e9}
	d, _ := Plan(e, r)
	if d.Chosen != nil || !slices.Contains(d.ReasonCodes, reason.NoContact) || !strings.Contains(strings.Join(d.Reasons, " "), "cannot go back") {
		t.Fatalf("%+v %v %v", d.Chosen, d.ReasonCodes, d.Reasons)
	}
	// A second window at 03:00 carries the result.
	e.Links[0].Windows = append(e.Links[0].Windows, Window{Start: at(3, 0), End: at(3, 30)})
	d, _ = Plan(e, r)
	if d.Chosen == nil || d.Chosen.Return == nil || len(d.Chosen.Return.Windows) != 1 || !d.Chosen.Return.Start.Equal(at(3, 0)) {
		t.Fatalf("return: %+v %v", d.Chosen, d.Reasons)
	}
}
