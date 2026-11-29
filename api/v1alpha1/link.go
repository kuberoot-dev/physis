package v1alpha1

import (
	"time"

	"github.com/kuberoot-dev/physis/pkg/plan"
)

// LinkWindow is one contact window of a link, in UTC: an explicit interval
// [start, end), a recurring one every periodSeconds from offsetSeconds
// after the Unix epoch lasting durationSeconds, or one at every minute a
// five-field cron expression matches, lasting durationSeconds. Exactly one
// form is set; a malformed window opens nothing.
type LinkWindow struct {
	Start           *time.Time `json:"start,omitempty"`
	End             *time.Time `json:"end,omitempty"`
	PeriodSeconds   float64    `json:"periodSeconds,omitempty"`
	OffsetSeconds   float64    `json:"offsetSeconds,omitempty"`
	DurationSeconds float64    `json:"durationSeconds,omitempty"`
	Cron            string     `json:"cron,omitempty"`
}

// LinkDisruption is a stretch in which a link carries nothing; without
// until, until further notice.
type LinkDisruption struct {
	Since  time.Time  `json:"since"`
	Until  *time.Time `json:"until,omitempty"`
	Reason string     `json:"reason,omitempty"`
}

func seconds(s float64) time.Duration { return time.Duration(s * float64(time.Second)) }

// Plan is the planner's form of the window.
func (w LinkWindow) Plan() plan.Window {
	p := plan.Window{Period: seconds(w.PeriodSeconds), Offset: seconds(w.OffsetSeconds), Duration: seconds(w.DurationSeconds), Cron: w.Cron}
	if w.Start != nil {
		p.Start = w.Start.UTC()
	}
	if w.End != nil {
		p.End = w.End.UTC()
	}
	return p
}

// PlanLink is the planner's form of a Link object named name.
func (s LinkSpec) PlanLink(name string) plan.Link {
	l := plan.Link{Name: name, From: s.From, To: s.To, JPerByte: s.JPerByte, LatencySeconds: s.LatencySeconds,
		BytesPerSecond: s.BytesPerSecond, Jurisdictions: s.PathJurisdictions}
	for _, w := range s.Windows {
		l.Windows = append(l.Windows, w.Plan())
	}
	if d := s.Disrupted; d != nil {
		l.Disrupted = &plan.Disruption{Since: d.Since.UTC(), Reason: d.Reason}
		if d.Until != nil {
			l.Disrupted.Until = d.Until.UTC()
		}
	}
	return l
}
