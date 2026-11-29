package plan

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Contact windows. A link that is up only at known times (a satellite
// pass, a scheduled leased line, a remote site online a few hours a day)
// carries a contact plan, as in delay-tolerant networking (ref:rfc4838
// names scheduled contacts; contact plans are what Contact Graph Routing
// routes on): the windows in which it carries data, and possibly a
// disruption, a stretch during which it carries nothing whatever the plan
// says. A link with no windows is always up, outside a disruption, which
// is what every link was before.
//
// Windows are in UTC. A recurring window repeats every Period, starting
// Offset after the Unix epoch, and lasts Duration; a cron window starts at
// every minute a five-field cron expression matches and lasts Duration; an
// explicit window is [Start, End). Overlapping windows merge.

// Window is one entry of a link's contact plan. Exactly one form is set:
// Start and End, Period (with Offset and Duration), or Cron (with Duration).
type Window struct {
	Start    time.Time     `json:"start,omitzero"`
	End      time.Time     `json:"end,omitzero"`
	Period   time.Duration `json:"period,omitempty"`
	Offset   time.Duration `json:"offset,omitempty"`
	Duration time.Duration `json:"duration,omitempty"`
	Cron     string        `json:"cron,omitempty"`
}

// Disruption is a stretch in which the link carries nothing; a zero Until
// means until further notice.
type Disruption struct {
	Since  time.Time `json:"since"`
	Until  time.Time `json:"until,omitzero"`
	Reason string    `json:"reason,omitempty"`
}

// Validate says whether the window is well formed. A malformed window
// opens nothing: a contact plan that cannot be read is not an open link.
func (w Window) Validate() error {
	forms := 0
	if !w.Start.IsZero() || !w.End.IsZero() {
		forms++
		if !w.End.After(w.Start) {
			return fmt.Errorf("window: end %v is not after start %v", w.End, w.Start)
		}
	}
	if w.Period != 0 {
		forms++
		if w.Period < time.Second || w.Duration <= 0 || w.Duration > w.Period || w.Offset < 0 {
			return fmt.Errorf("window: a recurring window needs period >= 1s, 0 < duration <= period and offset >= 0, got %v/%v/%v", w.Period, w.Duration, w.Offset)
		}
	}
	if w.Cron != "" {
		forms++
		if _, err := parseCron(w.Cron); err != nil {
			return err
		}
		if w.Duration <= 0 {
			return fmt.Errorf("window: cron %q needs a duration", w.Cron)
		}
	}
	if forms != 1 {
		return fmt.Errorf("window: exactly one of start/end, period or cron must be set")
	}
	return nil
}

// maxOccurrences bounds the expansion of one window over a horizon, so that
// "* * * * *" over a year cannot exhaust memory; the windows found before
// the bound are kept.
const maxOccurrences = 100000

// occurrences lists the intervals of the window that overlap [from, to).
func (w Window) occurrences(from, to time.Time) []Interval {
	if w.Validate() != nil || !to.After(from) {
		return nil
	}
	var out []Interval
	add := func(s, e time.Time) bool {
		if e.After(from) && s.Before(to) {
			out = append(out, Interval{s, e})
		}
		return len(out) < maxOccurrences
	}
	switch {
	case w.Period != 0:
		epoch := time.Unix(0, 0).UTC().Add(w.Offset)
		k := int64(from.Sub(epoch) / w.Period)
		if from.Before(epoch) {
			k = 0
		}
		for s := epoch.Add(time.Duration(k-1) * w.Period); s.Before(to); s = s.Add(w.Period) {
			if !add(s, s.Add(w.Duration)) {
				break
			}
		}
	case w.Cron != "":
		c, _ := parseCron(w.Cron)
		c.each(from.Add(-w.Duration), to, func(s time.Time) bool { return add(s, s.Add(w.Duration)) })
	default:
		add(w.Start, w.End)
	}
	return out
}

// Scheduled reports whether the link has a contact plan or a disruption;
// a link that has neither is always up.
func (l Link) Scheduled() bool { return len(l.Windows) > 0 || l.Disrupted != nil }

// Contacts lists the merged intervals in which the link is up within
// [from, to), in order, clipped to [from, to).
func (l Link) Contacts(from, to time.Time) []Interval {
	if !to.After(from) {
		return nil
	}
	var all []Interval
	if len(l.Windows) == 0 {
		all = []Interval{{from, to}}
	}
	for _, w := range l.Windows {
		all = append(all, w.occurrences(from, to)...)
	}
	sort.Slice(all, func(i, j int) bool { return all[i].From.Before(all[j].From) })
	var merged []Interval
	for _, iv := range all {
		if iv.From.Before(from) {
			iv.From = from
		}
		if iv.To.After(to) {
			iv.To = to
		}
		if !iv.To.After(iv.From) {
			continue
		}
		if n := len(merged); n > 0 && !iv.From.After(merged[n-1].To) {
			if iv.To.After(merged[n-1].To) {
				merged[n-1].To = iv.To
			}
			continue
		}
		merged = append(merged, iv)
	}
	if d := l.Disrupted; d != nil {
		until := d.Until
		if until.IsZero() {
			until = to
		}
		merged = subtract(merged, Interval{d.Since, until})
	}
	return merged
}

// subtract removes cut from sorted, disjoint intervals.
func subtract(ivs []Interval, cut Interval) []Interval {
	var out []Interval
	for _, iv := range ivs {
		if !cut.From.Before(iv.To) || !cut.To.After(iv.From) {
			out = append(out, iv)
			continue
		}
		if iv.From.Before(cut.From) {
			out = append(out, Interval{iv.From, cut.From})
		}
		if iv.To.After(cut.To) {
			out = append(out, Interval{cut.To, iv.To})
		}
	}
	return out
}

// OpenAt reports whether the link is up at t; when it is not, next is the
// start of its next window before horizon (zero when none opens by then).
func (l Link) OpenAt(t, horizon time.Time) (open bool, until, next time.Time) {
	cs := l.Contacts(t, horizon)
	if len(cs) == 0 {
		return false, time.Time{}, time.Time{}
	}
	if !cs[0].From.After(t) {
		return true, cs[0].To, t
	}
	return false, time.Time{}, cs[0].From
}

// Transfer places a transfer that needs work of moving time and pays
// overhead (the link's latency) once per window it uses, in the contacts
// from start on. A resumable transfer may be split across windows and
// continues where it stopped; one that is not needs a single window with
// room for all of it. It returns the windows used, each from the moment
// the transfer may begin in it to the window's end, and the predicted
// arrival; ok is false when the contacts cannot carry it.
func Transfer(contacts []Interval, start time.Time, work, overhead time.Duration, resumable bool) (used []Interval, arrival time.Time, ok bool) {
	left := work
	for _, c := range contacts {
		from := c.From
		if from.Before(start) {
			from = start
		}
		room := c.To.Sub(from)
		if room <= 0 {
			continue
		}
		need := left + overhead
		if room >= need {
			return append(used, Interval{from, c.To}), from.Add(need), true
		}
		if !resumable || room <= overhead {
			continue
		}
		used = append(used, Interval{from, c.To})
		left -= room - overhead
	}
	return nil, time.Time{}, false
}

// Segment is a window a move uses: the move may run from Start to End.
type Segment struct {
	Start time.Time `json:"start"`
	End   time.Time `json:"end"`
}

func segments(ivs []Interval) []Segment {
	out := make([]Segment, len(ivs))
	for i, iv := range ivs {
		out[i] = Segment{iv.From, iv.To}
	}
	return out
}

// windowed is the effect of a link's contact plan on a move.
type windowed struct {
	used    []Interval
	arrival time.Time
	note    string
}

// schedule places a move over a scheduled link from now on, before
// deadline. ok is false (with a note for the reason) when no window, or no
// set of windows for a resumable move, carries it in time.
func schedule(l Link, now, deadline time.Time, seconds, latency float64, resumable bool) (windowed, bool) {
	work := time.Duration((seconds - latency) * float64(time.Second))
	if work < 0 {
		work = 0
	}
	over := time.Duration(latency * float64(time.Second))
	cs := l.Contacts(now, deadline)
	used, arrival, ok := Transfer(cs, now, work, over, resumable)
	if !ok {
		why := "no window"
		if len(cs) > 0 {
			why = fmt.Sprintf("the windows from %s carry %s of the %s it needs", cs[0].From.Format(time.RFC3339), carried(cs, now, over, resumable), (work + over).Round(time.Millisecond))
		} else if l.Disrupted != nil {
			why = "the link is disrupted"
			if l.Disrupted.Reason != "" {
				why += " (" + l.Disrupted.Reason + ")"
			}
		}
		return windowed{note: fmt.Sprintf("link %s: %s before the deadline %s", l.Name, why, deadline.Format(time.RFC3339))}, false
	}
	w := windowed{used: used, arrival: arrival}
	parts := make([]string, len(used))
	for i, u := range used {
		parts[i] = u.From.Format("15:04:05") + "-" + u.To.Format("15:04:05Z")
	}
	w.note = fmt.Sprintf("link %s is scheduled: the move uses %d window(s) %v and arrives %s", l.Name, len(used), parts, arrival.Format(time.RFC3339))
	return w, true
}

// carried is how much transfer the contacts hold, for the reason text.
func carried(cs []Interval, start time.Time, over time.Duration, resumable bool) time.Duration {
	var best, sum time.Duration
	for _, c := range cs {
		from := c.From
		if from.Before(start) {
			from = start
		}
		room := c.To.Sub(from)
		best = max(best, room)
		if room > over {
			sum += room - over
		}
	}
	if resumable {
		return sum.Round(time.Millisecond)
	}
	return best.Round(time.Millisecond)
}

// cronSpec is a parsed five-field cron expression (minute, hour, day of
// month, month, day of week; UTC). Each field accepts *, numbers, ranges
// a-b, lists and steps (*/n, a-b/n).
type cronSpec struct {
	min, hour, dom, month, dow uint64
	domStar, dowStar           bool
}

func parseCron(s string) (cronSpec, error) {
	f := strings.Fields(s)
	if len(f) != 5 {
		return cronSpec{}, fmt.Errorf("window: cron %q needs five fields", s)
	}
	var c cronSpec
	var err error
	bounds := [5][2]int{{0, 59}, {0, 23}, {1, 31}, {1, 12}, {0, 7}}
	dst := []*uint64{&c.min, &c.hour, &c.dom, &c.month, &c.dow}
	for i := range f {
		if *dst[i], err = cronField(f[i], bounds[i][0], bounds[i][1]); err != nil {
			return cronSpec{}, fmt.Errorf("window: cron %q: %w", s, err)
		}
	}
	if c.dow&(1<<7) != 0 {
		c.dow |= 1 // 7 is Sunday too
	}
	c.domStar, c.dowStar = f[2] == "*", f[4] == "*"
	return c, nil
}

func cronField(f string, lo, hi int) (uint64, error) {
	var bits uint64
	for _, part := range strings.Split(f, ",") {
		step := 1
		rng, st, stepped := strings.Cut(part, "/")
		if stepped {
			n, err := strconv.Atoi(st)
			if err != nil || n < 1 {
				return 0, fmt.Errorf("bad step in %q", part)
			}
			step = n
		}
		a, b := lo, hi
		if rng != "*" {
			if x, y, isRange := strings.Cut(rng, "-"); isRange {
				var err1, err2 error
				a, err1 = strconv.Atoi(x)
				b, err2 = strconv.Atoi(y)
				if err1 != nil || err2 != nil {
					return 0, fmt.Errorf("bad range %q", rng)
				}
			} else {
				n, err := strconv.Atoi(rng)
				if err != nil {
					return 0, fmt.Errorf("bad value %q", rng)
				}
				a, b = n, n
				if stepped {
					b = hi
				}
			}
		}
		if a < lo || b > hi || a > b {
			return 0, fmt.Errorf("%q is outside %d-%d", part, lo, hi)
		}
		for v := a; v <= b; v += step {
			bits |= 1 << v
		}
	}
	return bits, nil
}

// dayMatches applies cron's rule: when both day fields are restricted, a
// day matches if either does.
func (c cronSpec) dayMatches(t time.Time) bool {
	dom := c.dom&(1<<t.Day()) != 0
	dow := c.dow&(1<<int(t.Weekday())) != 0
	switch {
	case c.domStar && c.dowStar:
		return true
	case c.domStar:
		return dow
	case c.dowStar:
		return dom
	}
	return dom || dow
}

// each calls fn with every matching minute in [from, to), in order, until
// fn returns false.
func (c cronSpec) each(from, to time.Time, fn func(time.Time) bool) {
	from = from.UTC()
	day := time.Date(from.Year(), from.Month(), from.Day(), 0, 0, 0, 0, time.UTC)
	hours := bitsOf(c.hour, 24)
	mins := bitsOf(c.min, 60)
	for ; day.Before(to); day = day.AddDate(0, 0, 1) {
		if c.month&(1<<int(day.Month())) == 0 || !c.dayMatches(day) {
			continue
		}
		for _, h := range hours {
			for _, m := range mins {
				t := day.Add(time.Duration(h)*time.Hour + time.Duration(m)*time.Minute)
				if t.Before(from) {
					continue
				}
				if !t.Before(to) || !fn(t) {
					return
				}
			}
		}
	}
}

func bitsOf(b uint64, n int) []int {
	var out []int
	for i := range n {
		if b&(1<<i) != 0 {
			out = append(out, i)
		}
	}
	return out
}
