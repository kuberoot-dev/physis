package identity

import (
	"reflect"
	"strings"
	"testing"

	v1 "github.com/kuberoot-dev/physis/api/v1alpha1"
	"github.com/kuberoot-dev/physis/pkg/plan"
)

func TestChoose(t *testing.T) {
	all := []string{v1.TransportHTTPS, v1.TransportMPTCP, v1.TransportQUIC, v1.TransportHoma}
	noHoma := []string{v1.TransportHTTPS, v1.TransportMPTCP, v1.TransportQUIC}
	eps := func(paths int, ts ...string) []v1.Endpoint {
		var out []v1.Endpoint
		for _, t := range ts {
			e := v1.Endpoint{Transport: t, Address: t + ":1"}
			if t == v1.TransportMPTCP {
				e.Paths = paths
			}
			out = append(out, e)
		}
		return out
	}
	full := eps(1, v1.TransportHTTPS, v1.TransportMPTCP, v1.TransportQUIC, v1.TransportHoma)
	fullMulti := eps(2, v1.TransportHTTPS, v1.TransportMPTCP, v1.TransportQUIC, v1.TransportHoma)
	cases := []struct {
		name   string
		local  Side
		peer   Record
		links  []plan.Link
		want   []string
		reason []string
	}{
		{"same zone, both have homa", Side{Zone: "DE", Transports: all}, Record{Zone: "DE", Endpoints: full},
			nil, []string{"homa", "https", "quic"}, []string{"same zone DE", "mptcp: one path"}},
		{"same zone, no homa here", Side{Zone: "DE", Transports: noHoma}, Record{Zone: "DE", Endpoints: full},
			nil, []string{"https", "quic"}, []string{"homa: not usable here"}},
		{"same zone, peer without homa", Side{Zone: "DE", Transports: all}, Record{Zone: "DE", Endpoints: eps(0, v1.TransportHTTPS, v1.TransportQUIC)},
			nil, []string{"https", "quic"}, []string{"homa: the peer does not offer it"}},
		{"between zones", Side{Zone: "FR", Transports: all}, Record{Zone: "DE", Endpoints: full},
			nil, []string{"quic", "https"}, []string{"between zones FR and DE", "homa: for use inside one data centre only"}},
		{"between zones, several paths", Side{Zone: "FR", Paths: 3, Transports: all}, Record{Zone: "DE", Endpoints: fullMulti},
			nil, []string{"mptcp", "quic", "https"}, []string{"3 paths here and 2 at the peer"}},
		{"same zone, several paths", Side{Zone: "DE", Paths: 2, Transports: all}, Record{Zone: "DE", Endpoints: fullMulti},
			nil, []string{"homa", "mptcp", "https", "quic"}, nil},
		{"several paths here, one at the peer", Side{Zone: "FR", Paths: 2, Transports: all}, Record{Zone: "DE", Endpoints: full},
			nil, []string{"quic", "https"}, []string{"mptcp: one path (here 2, peer 1)"}},
		{"several paths, no mptcp here", Side{Zone: "FR", Paths: 2, Transports: []string{v1.TransportHTTPS, v1.TransportQUIC}}, Record{Zone: "DE", Endpoints: fullMulti},
			nil, []string{"quic", "https"}, []string{"mptcp: not usable here"}},
		{"locality unknown", Side{Transports: all}, Record{Zone: "DE", Endpoints: full},
			nil, []string{"https", "quic"}, []string{"locality unknown"}},
		{"low-latency link counts as one data centre", Side{Zone: "DE-1", Transports: all}, Record{Zone: "DE-2", Endpoints: full},
			[]plan.Link{{Name: "campus", From: "DE-1", To: "DE-2", LatencySeconds: 0.0001}}, []string{"homa", "https", "quic"}, []string{"joined by link campus"}},
		{"slow link does not", Side{Zone: "DE-1", Transports: all}, Record{Zone: "DE-2", Endpoints: full},
			[]plan.Link{{Name: "wan", From: "DE-1", To: "DE-2", LatencySeconds: 0.02}}, []string{"quic", "https"}, nil},
		{"mptcp listener serves tcp too", Side{Zone: "DE", Transports: []string{v1.TransportHTTPS}}, Record{Zone: "DE", Endpoints: eps(1, v1.TransportMPTCP)},
			nil, []string{"https"}, nil},
		{"relay only", Side{Zone: "DE", Transports: all}, Record{Zone: "DE", Endpoints: []v1.Endpoint{{Transport: v1.TransportRelay}}},
			nil, nil, []string{"no direct transport in common"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ch := Choose(tc.local, tc.peer, tc.links)
			var got []string
			for _, c := range ch.Candidates {
				got = append(got, c.Transport)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("order %v, want %v (%s)", got, tc.want, ch.Reason)
			}
			for _, r := range tc.reason {
				if !strings.Contains(ch.Reason, r) {
					t.Fatalf("reason %q lacks %q", ch.Reason, r)
				}
			}
			t.Log(ch.Reason)
		})
	}
	// The https candidate behind an mptcp-only endpoint dials its address.
	ch := Choose(Side{Zone: "DE", Transports: all}, Record{Zone: "DE", Endpoints: []v1.Endpoint{{Transport: v1.TransportMPTCP, Address: "10.0.0.1:7443"}}}, nil)
	if len(ch.Candidates) != 1 || ch.Candidates[0].Address != "10.0.0.1:7443" {
		t.Fatalf("%+v", ch.Candidates)
	}
}

// TestSessionsDemoteFailedTransport: a failure demotes the transport for
// the rest of the fetch, and a single transport is retried, not dropped.
func TestSessionsDemoteFailedTransport(t *testing.T) {
	s := newSessions(&Client{}, ID{})
	cands := []Candidate{{Transport: "quic"}, {Transport: "https"}}
	if c, _ := s.next(cands); c.Transport != "quic" {
		t.Fatal(c)
	}
	if !s.fail(cands[0], cands) {
		t.Fatal("failure of quic should move to https")
	}
	if c, _ := s.next(cands); c.Transport != "https" {
		t.Fatal(c)
	}
	if !s.fail(cands[1], cands) {
		t.Fatal("both failed once: back to the preferred one")
	}
	if c, _ := s.next(cands); c.Transport != "quic" {
		t.Fatal(c)
	}
	one := []Candidate{{Transport: "https"}}
	if s.fail(one[0], one) {
		t.Fatal("a single transport has nothing to fall back to")
	}
	if _, ok := s.next(nil); ok {
		t.Fatal("no candidates")
	}
}
