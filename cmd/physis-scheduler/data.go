package main

import (
	"context"
	"fmt"
	"slices"
	"time"

	v1 "github.com/kuberoot-dev/physis/api/v1alpha1"
	"github.com/kuberoot-dev/physis/pkg/identity"
	"github.com/kuberoot-dev/physis/pkg/kube"
	"github.com/kuberoot-dev/physis/pkg/plan"
	"github.com/kuberoot-dev/physis/pkg/reason"
)

// Content-addressed data (spec.data). The scheduler resolves the holder's
// identity to its substrate, so the planner knows where the data is and
// whose policy it moves under, and orders a move step to every other
// substrate it chooses. The move itself is the destination agent's.

// identityOf is the identity address of a substrate, empty when it has no
// valid key.
func identityOf(sub *kube.Substrate) string {
	if r, ok := identity.RecordOf(sub.Meta.Name, sub.Spec, sub.Status); ok {
		return r.ID.String()
	}
	return ""
}

// refusal is why a problem's data cannot be planned: a reason code and a
// message.
type refusal struct{ code, msg string }

func (r *refusal) Error() string { return r.msg }

// dataFor checks spec.data and resolves its holders among the substrates:
// spec.data.holder, spec.data.holders, and every substrate that announces
// the digest in status.holds. A holder must be a live substrate: a move
// is a fetch from it, and data on a silent holder cannot be computed on
// anywhere. Holders that do not resolve or are silent are left out; the
// problem is refused only when none is left. An announcement is a claim,
// not a proof: a substrate that announces data it serves corrupted fails
// its moves with DataCorrupt and is not asked again.
func dataFor(ctx context.Context, spec *v1.ProblemSpec, subs []*kube.Substrate, now time.Time) (*plan.Data, *refusal) {
	d := spec.Data
	if !identity.IsDigest(d.Digest) {
		return nil, &refusal{reason.InvalidRequest, fmt.Sprintf("spec.data.digest %q is not sha256:<64 lowercase hex>", d.Digest)}
	}
	if d.Bytes < 0 {
		return nil, &refusal{reason.InvalidRequest, "spec.data.bytes is negative"}
	}
	var listed []identity.ID
	for i, h := range append([]string{d.Holder}, d.Holders...) {
		if h == "" && i == 0 {
			continue
		}
		id, err := identity.Parse(h)
		if err != nil {
			field := "spec.data.holder"
			if i > 0 {
				field = fmt.Sprintf("spec.data.holders[%d]", i-1)
			}
			return nil, &refusal{reason.InvalidRequest, field + ": " + err.Error()}
		}
		listed = append(listed, id)
	}
	byName := map[string]*kube.Substrate{}
	for _, s := range subs {
		byName[s.Meta.Name] = s
	}
	// Announced holders, in the order of the substrates.
	for _, s := range subs {
		if slices.Contains(s.Status.Holds, d.Digest) {
			if r, ok := identity.RecordOf(s.Meta.Name, s.Spec, s.Status); ok {
				listed = append(listed, r.ID)
			}
		}
	}
	if len(listed) == 0 {
		return nil, &refusal{reason.DataUnavailable, "spec.data names no holder and no substrate announces " + d.Digest}
	}
	res := &identity.Resolver{Dir: identity.DirectoryFunc(func(context.Context) ([]identity.Record, error) {
		var out []identity.Record
		for _, s := range subs {
			if r, ok := identity.RecordOf(s.Meta.Name, s.Spec, s.Status); ok {
				out = append(out, r)
			}
		}
		return out, nil
	})}
	out := &plan.Data{Digest: d.Digest, Bytes: float64(d.Bytes), Jurisdictions: d.Jurisdictions}
	seen := map[identity.ID]bool{}
	var first *refusal
	// Holders with a direct endpoint serve ranges, so a move from them can
	// stop at the end of a contact window and continue in the next.
	direct := true
	for i, id := range listed {
		if seen[id] {
			continue
		}
		seen[id] = true
		rec, err := res.Resolve(ctx, id)
		if err != nil {
			if first == nil {
				first = &refusal{reason.DataUnavailable, "the holder of spec.data: " + err.Error()}
			}
			continue
		}
		if s := byName[rec.Substrate]; s != nil && !alive(s, now) {
			if first == nil {
				first = &refusal{reason.DataUnavailable, fmt.Sprintf("the holder of spec.data, substrate %s, stopped sending heartbeats", rec.Substrate)}
			}
			continue
		}
		if i == 0 && d.Holder != "" && spec.DataZone != "" && spec.DataZone != rec.Zone {
			return nil, &refusal{reason.InvalidRequest, fmt.Sprintf("spec.dataZone %s disagrees with the zone %s of the holder of spec.data", spec.DataZone, rec.Zone)}
		}
		out.Holders = append(out.Holders, plan.Holder{Identity: id.String(), Substrate: rec.Substrate, Zone: rec.Zone})
		if _, ok := rec.Endpoint(v1.TransportHTTPS); !ok {
			direct = false
		}
	}
	if len(out.Holders) == 0 {
		return nil, first
	}
	if spec.DataBytes != 0 && spec.DataBytes != float64(d.Bytes) {
		return nil, &refusal{reason.InvalidRequest, fmt.Sprintf("spec.dataBytes %g disagrees with spec.data.bytes %d", spec.DataBytes, d.Bytes)}
	}
	h := out.Holders[0]
	out.Holder, out.HolderSubstrate, out.Zone = h.Identity, h.Substrate, h.Zone
	out.Resumable = direct
	return out, nil
}

// afterFailedMoves reads the failed moves of a problem. Without the
// holders (d nil) or with one holder: a receiver the holder refused is not
// planned again, data the holder serves corrupted is given up at once (any
// receiver would get the same bytes), and so is a problem whose moves
// failed MaxMoveFailures times. With replicas each failure counts against
// the holder that failed: a holder that served corrupted bytes is not
// asked again and the problem is given up only when no holder is left, a
// refusal is remembered for that holder and receiver, and every holder
// gets MaxMoveFailures attempts.
func afterFailedMoves(st *v1.ProblemStatus, live []*plan.Substrate, d *plan.Data) ([]*plan.Substrate, *refusal) {
	fs := st.MoveFailures
	if d == nil || len(d.Holders) < 2 {
		return afterFailedMovesOne(fs, live)
	}
	corrupt := map[string]bool{}
	refused := map[string][]string{}
	for _, f := range fs {
		switch f.Code {
		case reason.DataCorrupt:
			corrupt[f.Holder] = true
		case reason.MoveRefused:
			refused[f.Holder] = append(refused[f.Holder], f.Substrate)
		}
	}
	if limit := v1.MaxMoveFailures * len(d.Holders); len(fs) >= limit {
		last := fs[len(fs)-1]
		return nil, &refusal{last.Code, fmt.Sprintf("%d moves of spec.data from %d holders failed, the last: %s", len(fs), len(d.Holders), last.Message)}
	}
	var keep []plan.Holder
	var lastCorrupt string
	for _, h := range d.Holders {
		if corrupt[h.Identity] {
			lastCorrupt = h.Substrate
			continue
		}
		h.Refused = append(h.Refused, refused[h.Identity]...)
		keep = append(keep, h)
	}
	if len(keep) == 0 {
		return nil, &refusal{reason.DataCorrupt, "every holder serves other bytes than spec.data.digest, the last " + lastCorrupt}
	}
	d.Holders = keep
	d.Holder, d.HolderSubstrate, d.Zone = keep[0].Identity, keep[0].Substrate, keep[0].Zone
	return live, nil
}

func afterFailedMovesOne(fs []v1.MoveFailure, live []*plan.Substrate) ([]*plan.Substrate, *refusal) {
	refused := map[string]bool{}
	for _, f := range fs {
		switch f.Code {
		case reason.DataCorrupt:
			return nil, &refusal{reason.DataCorrupt, "the holder serves other bytes than spec.data.digest: " + f.Message}
		case reason.MoveRefused:
			refused[f.Substrate] = true
		}
	}
	if len(fs) >= v1.MaxMoveFailures {
		last := fs[len(fs)-1]
		return nil, &refusal{last.Code, fmt.Sprintf("%d moves of spec.data failed, the last: %s", len(fs), last.Message)}
	}
	if len(refused) == 0 {
		return live, nil
	}
	var out []*plan.Substrate
	for _, s := range live {
		if !refused[s.Name] {
			out = append(out, s)
		}
	}
	return out, nil
}

// returnFor reads spec.returnTo: the result goes back to the holder the
// data came from, or to a registered substrate's identity (it receives
// through the mailbox, so it need not be live). The predicted size is
// that of the result's bytes: one byte per spin for MaxCut, a count for
// classification.
func returnFor(ctx context.Context, spec *v1.ProblemSpec, subs []*kube.Substrate, shape plan.Shape) (*plan.Return, *refusal) {
	if spec.ReturnTo == "" {
		return nil, nil
	}
	bytes := 20.0
	if shape.Class != plan.Classify {
		bytes = float64(shape.N)
	}
	if spec.ReturnTo == v1.ReturnToHolder {
		if spec.Data == nil {
			return nil, &refusal{reason.InvalidRequest, "spec.returnTo is holder, but the problem names no spec.data"}
		}
		return &plan.Return{Holder: true, Bytes: bytes}, nil
	}
	id, err := identity.Parse(spec.ReturnTo)
	if err != nil {
		return nil, &refusal{reason.InvalidRequest, "spec.returnTo: " + err.Error()}
	}
	for _, s := range subs {
		if r, ok := identity.RecordOf(s.Meta.Name, s.Spec, s.Status); ok && r.ID == id {
			return &plan.Return{To: id.String(), ToSubstrate: s.Meta.Name, Zone: s.Spec.Zone, Bytes: bytes}, nil
		}
	}
	return nil, &refusal{reason.InvalidRequest, "spec.returnTo names no registered substrate: " + id.String()}
}

// learnMove folds a measured move into the link's learned time. The
// prediction is scaled to the bytes that really moved, so a dataset
// declared with the wrong size does not teach the link a wrong speed. A
// move through the mailbox went through the API server, at the speed of
// etcd and of polling, and does not measure the link; a move from a
// fallback holder came over another link than the one predicted.
func (s *scheduler) learnMove(st *v1.ProblemStatus) {
	mv, res := st.Plan.Move, st.Result
	if mv == nil || res.MoveSeconds <= 0 || res.MoveBytes <= 0 || mv.Bytes <= 0 || mv.ModelSeconds <= 0 {
		return
	}
	if res.MoveVia == v1.TransportRelay || (res.MoveLink != "" && res.MoveLink != mv.Link) {
		return
	}
	if k := plan.LinkKey(mv.Link); k != "" {
		s.store.Measure(k, "seconds", res.MoveSeconds, mv.ModelSeconds*float64(res.MoveBytes)/mv.Bytes)
	}
}
