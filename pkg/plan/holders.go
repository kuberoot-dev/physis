package plan

import (
	"fmt"
	"sort"

	"github.com/kuberoot-dev/physis/pkg/reason"
)

// Holder is one substrate holding a content-addressed dataset.
type Holder struct {
	Identity  string `json:"identity"`
	Substrate string `json:"substrate"`
	Zone      string `json:"zone"`
	// Refused are the receivers this holder refused for this dataset: no
	// move from it to them is planned again.
	Refused []string `json:"refused,omitempty"`
}

// Source is a holder a move may fall back to, with what the move from it
// would cost.
type Source struct {
	From          string  `json:"from"`
	FromSubstrate string  `json:"fromSubstrate"`
	Link          string  `json:"link,omitempty"`
	Joules        float64 `json:"joules"`
	Seconds       float64 `json:"seconds"`
}

// Return asks for the result to be moved back after the work, to an
// identity, or to the holder the data came from.
type Return struct {
	// To, ToSubstrate and Zone name the receiver; with Holder set they
	// are ignored and the receiver is the holder of each candidate's data.
	To          string `json:"to,omitempty"`
	ToSubstrate string `json:"toSubstrate,omitempty"`
	Zone        string `json:"zone,omitempty"`
	Holder      bool   `json:"holder,omitempty"`
	// Bytes is the predicted size of the result.
	Bytes float64 `json:"bytes"`
}

// holders are the substrates holding the data: Holders, or the single
// holder of the older form.
func (d *Data) holders() []Holder {
	if len(d.Holders) > 0 {
		return d.Holders
	}
	return []Holder{{Identity: d.Holder, Substrate: d.HolderSubstrate, Zone: d.Zone}}
}

// price prices moving bytes from zone from to s: the link, its energy and
// its time with the learned correction. It returns a reason code and a
// message when the data cannot go that way.
func (env *Env) price(r *Request, dataJur []string, from string, bytes float64, s *Substrate) (movement, string, string) {
	l, ok := env.route(from, s.Zone)
	if !ok {
		return movement{}, reason.NoLink, fmt.Sprintf("%s: no link from %s to %s", s.Name, from, s.Zone)
	}
	for _, allowed := range [][]string{r.Jurisdictions, dataJur} {
		if bad := l.Forbidden(allowed); bad != "" {
			return movement{}, reason.JurisdictionNotAllowed, fmt.Sprintf("%s: the path %s crosses jurisdiction %s", s.Name, l.Name, bad)
		}
	}
	m := movement{link: l, from: from, joules: bytes * l.JPerByte, moves: true, resumable: r.Data == nil || r.Data.Resumable}
	if l.BytesPerSecond > 0 {
		m.modelSeconds = bytes/l.BytesPerSecond + l.LatencySeconds
		m.seconds = m.modelSeconds
		if k := LinkKey(l.Name); k != "" && env.Learn != nil {
			m.seconds *= env.Learn.Correct(k, "seconds")
		}
	}
	return m, "", ""
}

// move prices bringing the request's data to s, or reports (through
// reject) why it cannot be brought. Data named by content moves from one
// of its holders under the holder's rule: the receiver's jurisdiction and
// every jurisdiction of the path must be allowed for the data, and the
// path must stay within the request's jurisdictions too. Of the holders
// that can send, the move comes from the cheapest by the request's policy
// (time for fastest, energy otherwise, the other as a tie-break), and the
// rest are kept, in that order, as fallbacks. Data on a substrate that
// holds it does not move.
func (env *Env) move(r *Request, s *Substrate, reject func(code, format string, a ...any)) (movement, bool) {
	d := r.Data
	if d == nil {
		if r.DataBytes <= 0 {
			return movement{}, true
		}
		m, code, msg := env.price(r, nil, r.DataZone, r.DataBytes, s)
		if code != "" {
			reject(code, "%s", msg)
			return movement{}, false
		}
		return m, true
	}
	hs := d.holders()
	for _, h := range hs {
		if h.Substrate == s.Name {
			return movement{holder: h, from: s.Zone}, true
		}
	}
	dataJur := d.Jurisdictions
	if len(dataJur) == 0 {
		dataJur = r.Jurisdictions
	}
	if len(dataJur) > 0 && !contains(dataJur, s.Jurisdiction) {
		reject(reason.JurisdictionNotAllowed, "%s: the data may not be sent to jurisdiction %q", s.Name, s.Jurisdiction)
		return movement{}, false
	}
	if s.Identity == "" {
		reject(reason.NoLink, "%s: no identity to receive the data", s.Name)
		return movement{}, false
	}
	var opts []movement
	var codes, msgs []string
	for _, h := range hs {
		if contains(h.Refused, s.Name) {
			codes, msgs = append(codes, reason.MoveRefused), append(msgs, fmt.Sprintf("%s: the holder %s refused it", s.Name, h.Substrate))
			continue
		}
		m, code, msg := env.price(r, dataJur, h.Zone, d.Bytes, s)
		if code != "" {
			codes, msgs = append(codes, code), append(msgs, msg)
			continue
		}
		m.holder, m.step = h, true
		opts = append(opts, m)
	}
	if len(opts) == 0 {
		for i := range codes {
			reject(codes[i], "%s", msgs[i])
		}
		return movement{}, false
	}
	key := func(m movement) (float64, float64) {
		if r.Policy == Fastest {
			return m.seconds, m.joules
		}
		return m.joules, m.seconds
	}
	sort.SliceStable(opts, func(i, j int) bool {
		a1, a2 := key(opts[i])
		b1, b2 := key(opts[j])
		if a1 != b1 {
			return a1 < b1
		}
		return a2 < b2
	})
	best := opts[0]
	for _, o := range opts[1:] {
		best.fallbacks = append(best.fallbacks, Source{From: o.holder.Identity, FromSubstrate: o.holder.Substrate, Link: o.link.Name, Joules: o.joules, Seconds: o.seconds})
	}
	return best, true
}

// ret prices moving the result of work on s back to its receiver; ok is
// false (with a reason through reject) when it cannot go back. A zero
// movement means nothing moves: no return asked, or the receiver is s.
func (env *Env) ret(r *Request, s *Substrate, mv movement, reject func(code, format string, a ...any)) (movement, bool) {
	rt := r.Return
	if rt == nil {
		return movement{}, true
	}
	to, sub, zone := rt.To, rt.ToSubstrate, rt.Zone
	if rt.Holder {
		if r.Data == nil {
			reject(reason.InvalidRequest, "%s: the result is to go back to the holder of data the problem does not name", s.Name)
			return movement{}, false
		}
		to, sub, zone = mv.holder.Identity, mv.holder.Substrate, mv.holder.Zone
	}
	if sub == s.Name {
		return movement{}, true
	}
	if s.Identity == "" {
		reject(reason.NoLink, "%s: no identity to send the result back", s.Name)
		return movement{}, false
	}
	m, code, msg := env.price(r, nil, s.Zone, rt.Bytes, &Substrate{Name: s.Name, Zone: zone})
	if code != "" {
		reject(code, "%s (result back to %s)", msg, sub)
		return movement{}, false
	}
	m.step, m.holder = true, Holder{Identity: to, Substrate: sub, Zone: zone}
	return m, true
}
