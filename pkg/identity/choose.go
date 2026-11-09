package identity

import (
	"context"
	"fmt"
	"slices"
	"strings"

	v1 "github.com/kuberoot-dev/physis/api/v1alpha1"
	"github.com/kuberoot-dev/physis/pkg/plan"
)

// NearLatencySeconds is the one-way latency under which a declared link
// between two zones counts as the inside of one data centre.
const NearLatencySeconds = 0.0005

// Candidate is one transport at one address, in order of preference.
type Candidate struct {
	Transport string
	Address   string
}

// Choice is the ordered list of transports for one transfer and why.
type Choice struct {
	Candidates []Candidate
	Reason     string
}

// Side is what selection knows about one end of a transfer.
type Side struct {
	// Zone of the substrate; empty when unknown.
	Zone string
	// Paths is how many network paths it has; 0 or 1 means one.
	Paths int
	// Transports it can use: for the fetching side, those it can dial on
	// this host; for the serving side, those it publishes.
	Transports []string
}

// Choose orders the transports for a transfer from local to a peer that
// publishes the given endpoints. The rules follow the network section of
// the design: inside one data centre an RPC transport built for it (Homa)
// is first when both ends have it, else TCP; between sites QUIC is first,
// because it recovers from loss per stream rather than per connection and a
// connection survives a change of address; when both ends have several
// paths Multipath TCP is preferred to plain TCP, and leads between sites,
// where losing one path is the likely failure. The remaining transports
// follow as fallbacks, so a transfer fails only when all of them do. The
// reason says which context was recognised and what was skipped.
func Choose(local Side, peer Record, links []plan.Link) Choice {
	byTransport := map[string]v1.Endpoint{}
	for _, e := range peer.Endpoints {
		if _, dup := byTransport[e.Transport]; !dup && e.Transport != v1.TransportRelay {
			byTransport[e.Transport] = e
		}
	}
	// A Multipath TCP listener also accepts plain TCP, so it serves as an
	// https endpoint when the peer publishes no other.
	if _, ok := byTransport[v1.TransportHTTPS]; !ok {
		if e, ok := byTransport[v1.TransportMPTCP]; ok {
			byTransport[v1.TransportHTTPS] = v1.Endpoint{Transport: v1.TransportHTTPS, Address: e.Address}
		}
	}

	near, where := locality(local.Zone, peer.Zone, links)
	peerPaths := 0
	if e, ok := byTransport[v1.TransportMPTCP]; ok {
		peerPaths = e.Paths
	}
	multi := local.Paths > 1 && peerPaths > 1

	var order []string
	switch near {
	case nearby:
		order = []string{v1.TransportHoma}
		if multi {
			order = append(order, v1.TransportMPTCP)
		}
		order = append(order, v1.TransportHTTPS, v1.TransportQUIC)
	case distant:
		if multi {
			order = append(order, v1.TransportMPTCP)
		}
		order = append(order, v1.TransportQUIC, v1.TransportHTTPS)
	default:
		// Not knowing where the peer is, keep the original channel first.
		if multi {
			order = append(order, v1.TransportMPTCP)
		}
		order = append(order, v1.TransportHTTPS, v1.TransportQUIC)
	}

	var ch Choice
	var skipped []string
	for _, t := range order {
		e, offered := byTransport[t]
		switch {
		case !offered:
			if t == v1.TransportHoma || t == v1.TransportQUIC || (t == v1.TransportMPTCP && multi) {
				skipped = append(skipped, t+": the peer does not offer it")
			}
		case !slices.Contains(local.Transports, t):
			skipped = append(skipped, t+": not usable here")
		default:
			ch.Candidates = append(ch.Candidates, Candidate{Transport: t, Address: e.Address})
		}
	}
	if !multi {
		if _, ok := byTransport[v1.TransportMPTCP]; ok {
			skipped = append(skipped, fmt.Sprintf("mptcp: one path (here %d, peer %d)", max(local.Paths, 1), max(peerPaths, 1)))
		}
	}
	if near == distant {
		if _, ok := byTransport[v1.TransportHoma]; ok {
			skipped = append(skipped, "homa: for use inside one data centre only")
		}
	}

	names := make([]string, len(ch.Candidates))
	for i, c := range ch.Candidates {
		names[i] = c.Transport
	}
	var b strings.Builder
	b.WriteString(where)
	if multi {
		fmt.Fprintf(&b, ", %d paths here and %d at the peer", local.Paths, peerPaths)
	}
	if len(names) > 0 {
		b.WriteString(": " + strings.Join(names, ", then "))
	} else {
		b.WriteString(": no direct transport in common")
	}
	if len(skipped) > 0 {
		b.WriteString(" (skipped " + strings.Join(skipped, "; ") + ")")
	}
	ch.Reason = b.String()
	return ch
}

type nearness int

const (
	unknown nearness = iota
	nearby
	distant
)

// locality says whether two zones are one data centre: the same zone, or a
// declared link between them under NearLatencySeconds.
func locality(here, there string, links []plan.Link) (nearness, string) {
	switch {
	case here == "" || there == "":
		return unknown, "locality unknown"
	case here == there:
		return nearby, "same zone " + here
	}
	if l, ok := plan.FindLink(links, here, there); ok && l.LatencySeconds > 0 && l.LatencySeconds <= NearLatencySeconds {
		return nearby, fmt.Sprintf("zones %s and %s joined by link %s at %gs", here, there, l.Name, l.LatencySeconds)
	}
	return distant, fmt.Sprintf("between zones %s and %s", here, there)
}

// choose is Choose for this client and a resolved peer.
func (c *Client) choose(ctx context.Context, peer Record) Choice {
	local := Side{Zone: c.Zone, Paths: c.Paths}
	if local.Zone == "" || local.Paths == 0 {
		// The fetching substrate's own record, when it has one.
		if self, err := c.Resolver.Resolve(ctx, Of(c.Key)); err == nil {
			if local.Zone == "" {
				local.Zone = self.Zone
			}
			for _, e := range self.Endpoints {
				local.Paths = max(local.Paths, e.Paths)
			}
		}
	}
	dial, why := c.dialable()
	local.Transports = dial
	var links []plan.Link
	if c.Links != nil {
		links, _ = c.Links(ctx) // only refines locality; unknown links mean "not near by link"
	}
	ch := Choose(local, peer, links)
	if len(why) > 0 {
		var notes []string
		for _, t := range DefaultTransports() {
			if err, ok := why[t.Name()]; ok {
				if _, offered := peer.Endpoint(t.Name()); offered {
					notes = append(notes, err.Error())
				}
			}
		}
		if len(notes) > 0 {
			ch.Reason += " [" + strings.Join(notes, "; ") + "]"
		}
	}
	return ch
}

// httpTransports speak the HTTP object protocol of serve.go, manifests
// included; the chunked move (FetchInto) uses only these.
var httpTransports = []string{v1.TransportHTTPS, v1.TransportMPTCP, v1.TransportQUIC}

// chooseHTTP is choose limited to the HTTP transports.
func (c *Client) chooseHTTP(ctx context.Context, peer Record) ([]Candidate, string) {
	ch := c.choose(ctx, peer)
	var out []Candidate
	dropped := false
	for _, cand := range ch.Candidates {
		if slices.Contains(httpTransports, cand.Transport) {
			out = append(out, cand)
		} else {
			dropped = true
		}
	}
	if dropped {
		ch.Reason += "; chunked moves use the HTTP transports only"
	}
	return out, ch.Reason
}
