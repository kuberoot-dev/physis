package netid

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/kuberoot-dev/physis/pkg/identity"
	"github.com/kuberoot-dev/physis/pkg/plan"
)

// Policy is what an identity allows on the network, written next to its
// claim (PolicyAnnotation). It applies to every packet to or from the
// identity's addresses, in both directions, on every node that forwards it.
// An identity without a policy is open, so the feature changes nothing
// until a workload asks for it.
type Policy struct {
	// Jurisdictions the peers must be under, with the path between the two
	// zones crossing only these (identity.AllowSend, the rule the planner
	// and the sending agent apply to data). Empty: any.
	Jurisdictions []string `json:"jurisdictions,omitempty"`
	// Allow, when not empty, is the only identities that may talk with this
	// one.
	Allow []identity.ID `json:"allow,omitempty"`
	// Deny are identities that may not, whatever else allows them.
	Deny []identity.ID `json:"deny,omitempty"`
	// Anonymous admits pods with no proven identity. Off by default: a
	// policy is a statement about identities, and an address with none is
	// not one of them. Host traffic of a node (its kubelet's probes, for
	// one) is never subject to policies.
	Anonymous bool `json:"anonymous,omitempty"`
}

// ParsePolicy reads a policy annotation; unknown fields are an error, so a
// misspelt rule does not silently allow everything.
func ParsePolicy(s string) (Policy, error) {
	var p Policy
	d := json.NewDecoder(strings.NewReader(s))
	d.DisallowUnknownFields()
	if err := d.Decode(&p); err != nil {
		return p, fmt.Errorf("netid: policy: %w", err)
	}
	return p, nil
}

// Decide says whether subject's policy lets it talk with peer. self and
// peerRec are the records of the two identities (substrates holding them);
// ok false means no substrate holds it.
func (p Policy) Decide(subject, peer identity.ID, self identity.Record, selfOK bool, peerRec identity.Record, peerOK bool, links []plan.Link) error {
	if peer == subject {
		return nil
	}
	if slices.Contains(p.Deny, peer) {
		return fmt.Errorf("%w: %s is denied", identity.ErrRefused, peer.Short())
	}
	if len(p.Allow) > 0 && !slices.Contains(p.Allow, peer) {
		return fmt.Errorf("%w: %s is not among the allowed identities", identity.ErrRefused, peer.Short())
	}
	if len(p.Jurisdictions) == 0 {
		return nil
	}
	if !selfOK {
		return fmt.Errorf("%w: %s is held by no substrate, so its own zone and jurisdiction are unknown", identity.ErrRefused, subject.Short())
	}
	if !peerOK {
		return fmt.Errorf("%w: %s is held by no substrate, its jurisdiction is unknown", identity.ErrRefused, peer.Short())
	}
	return identity.AllowSend(p.Jurisdictions, links, self, peerRec)
}

// Subject is one identity's policy compiled against the current bindings:
// the addresses it holds and the addresses it may exchange packets with.
type Subject struct {
	Identity  identity.ID
	Addresses []string
	Peers     []string
	Anonymous bool
	// Refused lists the peer identities refused, with the reason.
	Refused []Refusal
	// Conflict is set when the identity's pods carry different policies:
	// the identity is then closed to everyone but itself.
	Conflict string
}

// Refusal is one peer a policy refuses and why.
type Refusal struct {
	Peer   identity.ID
	Reason string
}

// Records indexes the substrate records by identity. A key claimed by two
// substrates has no record: its jurisdiction is ambiguous (identity.Resolver).
func Records(recs []identity.Record) map[identity.ID]identity.Record {
	r := &identity.Resolver{Dir: identity.DirectoryFunc(func(context.Context) ([]identity.Record, error) { return recs, nil })}
	out := map[identity.ID]identity.Record{}
	for _, rec := range recs {
		if got, err := r.Resolve(context.Background(), rec.ID); err == nil {
			out[rec.ID] = got
		}
	}
	return out
}

// Compile turns the policies found on the bindings into subjects, sorted by
// identity. An identity whose pods disagree on the policy, or carry one that
// does not parse, is closed: an error in a policy must not open anything.
func Compile(bs []Binding, recs map[identity.ID]identity.Record, links []plan.Link) []Subject {
	type found struct {
		raw     string
		hasNone bool
		texts   map[string]bool
	}
	pols := map[identity.ID]*found{}
	for _, b := range bs {
		if !b.Bound {
			continue
		}
		f := pols[b.Identity]
		if f == nil {
			f = &found{texts: map[string]bool{}}
			pols[b.Identity] = f
		}
		if b.Policy == "" {
			f.hasNone = true
		} else {
			f.texts[b.Policy] = true
			f.raw = b.Policy
		}
	}
	addrs := Addresses(bs, false)
	ids := make([]identity.ID, 0, len(addrs))
	for id := range addrs {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i].String() < ids[j].String() })

	var out []Subject
	for _, s := range ids {
		f := pols[s]
		if f == nil || len(f.texts) == 0 {
			continue
		}
		sub := Subject{Identity: s, Addresses: addrs[s]}
		var pol Policy
		var err error
		switch {
		case len(f.texts) > 1 || f.hasNone:
			err = errors.New("pods of this identity carry different policies")
		default:
			pol, err = ParsePolicy(f.raw)
		}
		if err != nil {
			sub.Conflict = err.Error()
			sub.Peers = append([]string(nil), addrs[s]...)
			out = append(out, sub)
			continue
		}
		sub.Anonymous = pol.Anonymous
		self, selfOK := recs[s]
		for _, peer := range ids {
			peerRec, peerOK := recs[peer]
			if err := pol.Decide(s, peer, self, selfOK, peerRec, peerOK, links); err != nil {
				sub.Refused = append(sub.Refused, Refusal{Peer: peer, Reason: err.Error()})
				continue
			}
			sub.Peers = append(sub.Peers, addrs[peer]...)
		}
		sort.Slice(sub.Peers, func(i, j int) bool { return lessIP(sub.Peers[i], sub.Peers[j]) })
		out = append(out, sub)
	}
	return out
}
