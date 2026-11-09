package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"path/filepath"
	"time"

	v1 "github.com/kuberoot-dev/physis/api/v1alpha1"
	"github.com/kuberoot-dev/physis/pkg/identity"
	"github.com/kuberoot-dev/physis/pkg/kube"
	"github.com/kuberoot-dev/physis/pkg/reason"
	"github.com/kuberoot-dev/physis/pkg/receipt"
)

// Data movement as a plan step (docs/network.md). A problem that names its
// dataset by content (spec.data) is computed only on bytes that match the
// digest. When the plan carries a move step, this agent is its
// destination: after claiming, it fetches the data from the holder by
// identity (the holder applies its policy to this agent's authenticated
// identity), checks the digest itself, keeps the data in its object store
// so it holds it from now on, records the move for the receipt, and only
// then computes. A move that fails returns the problem to the pool with a
// reason code; it never fails the computation.

// objectsPath is the directory of the objects this agent holds and serves.
func objectsPath() string {
	if *objectsDir != "" {
		return *objectsDir
	}
	return filepath.Join(*stateDir, "objects")
}

// moveError is a failed move with its reason code.
type moveError struct {
	code string
	err  error
}

func (e *moveError) Error() string { return e.err.Error() }
func (e *moveError) Unwrap() error { return e.err }

func moveFailed(code string, format string, args ...any) *moveError {
	return &moveError{code: code, err: fmt.Errorf(format, args...)}
}

// claimAt is when the agent claims a planned problem: at the start of its
// move step when it has one, so the data arrives when the work starts.
func claimAt(pl *v1.ProblemStatus) time.Time {
	at := pl.Plan.Start
	if mv := pl.Plan.Move; mv != nil && mv.ToSubstrate == *name && !mv.Start.IsZero() && mv.Start.Before(at) {
		at = mv.Start
	}
	return at
}

// obtainData returns spec.data's bytes, checked against its digest. With a
// move step it fetches them from the holder; without one the plan put the
// work where the data is, and the agent reads its own store. The returned
// move is nil when nothing moved.
func (a *agent) obtainData(ctx context.Context, p *kube.Problem) ([]byte, *receipt.Move, error) {
	d, pl := p.Spec.Data, p.Status.Plan
	store := identity.DirStore{Dir: objectsPath()}
	if !identity.IsDigest(d.Digest) {
		return nil, nil, moveFailed(reason.InvalidRequest, "spec.data.digest %q is not a content digest", d.Digest)
	}
	mv := pl.Move
	if mv == nil {
		o, err := store.Get(d.Digest)
		if err != nil {
			return nil, nil, moveFailed(reason.DataUnavailable, "substrate %s was planned as the holder of %s but does not hold it", *name, d.Digest)
		}
		if got := identity.Digest(o.Data); got != d.Digest {
			return nil, nil, moveFailed(reason.DataCorrupt, "the local copy of %s is %s", d.Digest, got)
		}
		return o.Data, nil, nil
	}
	if mv.ToSubstrate != *name {
		return nil, nil, moveFailed(reason.MoveFailed, "the move step is for %s, not %s", mv.ToSubstrate, *name)
	}
	if mv.Digest != d.Digest {
		return nil, nil, moveFailed(reason.InvalidRequest, "the move step carries %s, spec.data names %s", mv.Digest, d.Digest)
	}
	if a.priv == nil {
		return nil, nil, moveFailed(reason.MoveFailed, "the identity key is in the device core; this agent cannot fetch by identity")
	}
	me := identity.Of(a.priv)
	if mv.To != "" && mv.To != me.String() {
		return nil, nil, moveFailed(reason.MoveFailed, "the move step is addressed to %s, this agent is %s", mv.To, me)
	}
	from, err := identity.Parse(mv.From)
	if err != nil {
		return nil, nil, moveFailed(reason.InvalidRequest, "move step: %v", err)
	}
	// Data already here (an earlier move, or a copy put by an operator) is
	// used when it matches; nothing moves then.
	if o, err := store.Get(d.Digest); err == nil && identity.Digest(o.Data) == d.Digest {
		return o.Data, nil, nil
	}
	// A holder that publishes api-relay is fetched through the mailbox when
	// it has no direct endpoint or that endpoint does not answer.
	c := &identity.Client{Key: a.priv, Resolver: &identity.Resolver{Dir: a.directory()}, Relay: a.mailbox(), Backoff: a.fetchBackoff}
	started := time.Now().UTC()
	var f *identity.Fetched
	var secs float64
	if len(mv.Windows) > 0 {
		// A scheduled link: move only inside the planned windows.
		f, secs, err = fetchInWindows(ctx, c, from, d.Digest, mv.Windows)
	} else {
		f, err = c.FetchDigest(ctx, from, d.Digest)
		secs = time.Since(started).Seconds()
	}
	switch {
	case errors.Is(err, identity.ErrDigestMismatch):
		return nil, nil, &moveError{reason.DataCorrupt, err}
	case errors.Is(err, identity.ErrRefused):
		return nil, nil, &moveError{reason.MoveRefused, err}
	case err != nil:
		return nil, nil, &moveError{reason.MoveFailed, err}
	}
	// The check is the receiver's own, whatever the client did: these are
	// the bytes that will be computed on.
	if got := identity.Digest(f.Data); got != d.Digest {
		return nil, nil, moveFailed(reason.DataCorrupt, "received %s, spec.data names %s", got, d.Digest)
	}
	if _, err := store.Put(f.Data); err != nil {
		log.Printf("%s/%s: keeping %s: %v (computing anyway)", p.Meta.Namespace, p.Meta.Name, d.Digest, err)
	}
	log.Printf("%s/%s: moved %d bytes of %s from %s in %.3gs via %s", p.Meta.Namespace, p.Meta.Name, len(f.Data), d.Digest, from.Short(), secs, f.Via)
	return f.Data, &receipt.Move{From: from.String(), To: me.String(), Link: mv.Link, Via: f.Via, Digest: d.Digest,
		Bytes: int64(len(f.Data)), Seconds: secs, Started: started, Retries: f.Retries}, nil
}

// returnToPool gives a claimed problem back to the scheduler after a
// failed move, with the reason code and a record of the failure.
func (a *agent) returnToPool(ctx context.Context, p *kube.Problem, err error) {
	code := reason.MoveFailed
	var me *moveError
	if errors.As(err, &me) {
		code = me.code
	}
	holder := ""
	if p.Status.Plan != nil && p.Status.Plan.Move != nil {
		holder = p.Status.Plan.Move.From
	} else if p.Spec.Data != nil {
		holder = p.Spec.Data.Holder
	}
	log.Printf("%s/%s: move failed (%s): %v; returning it to the pool", p.Meta.Namespace, p.Meta.Name, code, err)
	st := &p.Status
	st.MoveFailures = append(st.MoveFailures, v1.MoveFailure{Substrate: *name, Holder: holder, Code: code, Message: err.Error(), At: time.Now().UTC()})
	st.Phase, st.Plan, st.ClaimedBy, st.ClaimedAt = v1.PhasePending, nil, "", nil
	st.Replans++
	st.Message = "returned to the pool: move failed: " + err.Error()
	st.ReasonCodes = []string{code}
	if _, err := a.c.UpdateProblemStatus(ctx, p); err != nil {
		log.Printf("%s/%s: returning to the pool: %v", p.Meta.Namespace, p.Meta.Name, err)
	}
}

// waitUntil sleeps until t or until ctx ends.
func waitUntil(ctx context.Context, t time.Time) error {
	d := time.Until(t)
	if d <= 0 {
		return nil
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}
