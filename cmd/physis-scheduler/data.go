package main

import (
	"context"
	"fmt"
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

// dataFor checks spec.data and resolves its holder among the substrates.
// The holder must be a live substrate: a move is a fetch from it, and data
// on a silent holder cannot be computed on anywhere.
func dataFor(ctx context.Context, spec *v1.ProblemSpec, subs []*kube.Substrate, now time.Time) (*plan.Data, *refusal) {
	d := spec.Data
	if !identity.IsDigest(d.Digest) {
		return nil, &refusal{reason.InvalidRequest, fmt.Sprintf("spec.data.digest %q is not sha256:<64 lowercase hex>", d.Digest)}
	}
	if d.Bytes < 0 {
		return nil, &refusal{reason.InvalidRequest, "spec.data.bytes is negative"}
	}
	id, err := identity.Parse(d.Holder)
	if err != nil {
		return nil, &refusal{reason.InvalidRequest, "spec.data.holder: " + err.Error()}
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
	rec, err := res.Resolve(ctx, id)
	if err != nil {
		return nil, &refusal{reason.DataUnavailable, "the holder of spec.data: " + err.Error()}
	}
	for _, s := range subs {
		if s.Meta.Name == rec.Substrate && !alive(s, now) {
			return nil, &refusal{reason.DataUnavailable, fmt.Sprintf("the holder of spec.data, substrate %s, stopped sending heartbeats", rec.Substrate)}
		}
	}
	if spec.DataZone != "" && spec.DataZone != rec.Zone {
		return nil, &refusal{reason.InvalidRequest, fmt.Sprintf("spec.dataZone %s disagrees with the zone %s of the holder of spec.data", spec.DataZone, rec.Zone)}
	}
	if spec.DataBytes != 0 && spec.DataBytes != float64(d.Bytes) {
		return nil, &refusal{reason.InvalidRequest, fmt.Sprintf("spec.dataBytes %g disagrees with spec.data.bytes %d", spec.DataBytes, d.Bytes)}
	}
	// A holder with a direct endpoint serves ranges, so a move from it can
	// stop at the end of a contact window and continue in the next; one
	// reachable only through the relay answers in one message.
	_, direct := rec.Endpoint(v1.TransportHTTPS)
	return &plan.Data{Digest: d.Digest, Bytes: float64(d.Bytes), Holder: id.String(), HolderSubstrate: rec.Substrate,
		Zone: rec.Zone, Jurisdictions: d.Jurisdictions, Resumable: direct}, nil
}

// afterFailedMoves reads the failed moves of a problem: a receiver the
// holder refused is not planned again, data the holder serves corrupted
// is given up at once (any receiver would get the same bytes), and so is a
// problem whose moves failed MaxMoveFailures times.
func afterFailedMoves(st *v1.ProblemStatus, live []*plan.Substrate) ([]*plan.Substrate, *refusal) {
	fs := st.MoveFailures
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

// learnMove folds a measured move into the link's learned time. The
// prediction is scaled to the bytes that really moved, so a dataset
// declared with the wrong size does not teach the link a wrong speed.
func (s *scheduler) learnMove(st *v1.ProblemStatus) {
	mv, res := st.Plan.Move, st.Result
	if mv == nil || res.MoveSeconds <= 0 || res.MoveBytes <= 0 || mv.Bytes <= 0 || mv.ModelSeconds <= 0 {
		return
	}
	if k := plan.LinkKey(mv.Link); k != "" {
		s.store.Measure(k, "seconds", res.MoveSeconds, mv.ModelSeconds*float64(res.MoveBytes)/mv.Bytes)
	}
}
