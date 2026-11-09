package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"path/filepath"
	"time"

	v1 "github.com/kuberoot-dev/physis/api/v1alpha1"
	"github.com/kuberoot-dev/physis/pkg/cas"
	"github.com/kuberoot-dev/physis/pkg/identity"
	"github.com/kuberoot-dev/physis/pkg/kube"
	"github.com/kuberoot-dev/physis/pkg/reason"
	"github.com/kuberoot-dev/physis/pkg/receipt"
	"github.com/kuberoot-dev/physis/pkg/run"
)

// Data movement as a plan step (docs/network.md). A problem that names its
// dataset by content (spec.data) is computed only on bytes that match the
// digest. When the plan carries a move step, this agent is its
// destination: after claiming, it moves the data from the holder by
// identity into its chunk store, chunk by chunk (the holder applies its
// policy to this agent's authenticated identity, every chunk is checked
// and the whole is committed only when it matches the digest), falls back
// to the other holders of the plan when one fails, and from then on holds
// the data itself and announces it. Only then does it compute, reading the
// data as a stream. A move that fails with every holder returns the
// problem to the pool with a reason code; it never fails the computation.

var (
	chunksDir      = flag.String("chunks", "", "directory of the chunk store that keeps moved and received data by content (default: <state>/chunks)")
	migrateObjects = flag.Bool("migrate-objects", false, "import the files of -objects into the chunk store at start, so they are served chunked and announced in status.holds")
	returnWait     = flag.Duration("return-wait", 30*time.Second, "how long the agent waits for the acknowledgement of a result moved back (spec.returnTo) before reporting; the result stays in the mailbox until it is taken or expires")
	returnTTL      = flag.Duration("return-ttl", 24*time.Hour, "how long a result moved back waits in the mailbox for its receiver")
)

// objectsPath is the directory of the objects this agent holds and serves.
func objectsPath() string {
	if *objectsDir != "" {
		return *objectsDir
	}
	return filepath.Join(*stateDir, "objects")
}

// chunkStore is where moved and received data is kept by content.
func chunkStore() *cas.Store {
	d := *chunksDir
	if d == "" {
		d = filepath.Join(*stateDir, "chunks")
	}
	return &cas.Store{Dir: d}
}

// localStore is everything this agent holds: the files of -objects, as
// before, and the chunk store.
func localStore() identity.LocalStore {
	return identity.LocalStore{Files: identity.DirStore{Dir: objectsPath(), Jurisdictions: splitList(*objectJur)}, CAS: chunkStore()}
}

// holds is what the heartbeat announces: the digests of the chunk store,
// when this agent serves its identity so that others can fetch them.
func (a *agent) holds() []string {
	if len(a.endpoints) == 0 {
		return nil
	}
	h := localStore().Holds()
	if len(h) > v1.MaxHolds {
		h = h[:v1.MaxHolds]
	}
	return h
}

// moveError is a failed move with its reason code, and a record of every
// holder that was tried.
type moveError struct {
	code     string
	err      error
	failures []v1.MoveFailure
}

func (e *moveError) Error() string { return e.err.Error() }
func (e *moveError) Unwrap() error { return e.err }

func moveFailed(code string, format string, args ...any) *moveError {
	return &moveError{code: code, err: fmt.Errorf(format, args...)}
}

// codeOf is the reason code of a failed fetch.
func codeOf(err error) string {
	switch {
	case errors.Is(err, identity.ErrDigestMismatch), errors.Is(err, cas.ErrDigestMismatch), errors.Is(err, cas.ErrCorrupt):
		return reason.DataCorrupt
	case errors.Is(err, identity.ErrRefused):
		return reason.MoveRefused
	case errors.Is(err, identity.ErrNoObject):
		return reason.DataUnavailable
	}
	return reason.MoveFailed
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

// dataset is spec.data where this agent computes on it: read as a stream.
type dataset struct {
	o      *identity.Object
	digest string
}

// reader reads the dataset from its start; every chunk of a chunked copy
// is checked as it is read.
func (d *dataset) reader() io.Reader { return d.o.Reader() }

// obtainData returns spec.data, checked against its digest. With a move
// step it moves it from the holders of the plan, the cheapest first;
// without one the plan put the work where the data is, and the agent reads
// its own store. The returned move is nil when nothing moved.
func (a *agent) obtainData(ctx context.Context, p *kube.Problem) (*dataset, *receipt.Move, error) {
	d, pl := p.Spec.Data, p.Status.Plan
	store := localStore()
	if !identity.IsDigest(d.Digest) {
		return nil, nil, moveFailed(reason.InvalidRequest, "spec.data.digest %q is not a content digest", d.Digest)
	}
	local := func() (*dataset, bool) {
		o, err := store.Get(d.Digest)
		if err != nil || o.Digest() != d.Digest {
			return nil, false
		}
		return &dataset{o: o, digest: d.Digest}, true
	}
	mv := pl.Move
	if mv == nil {
		if ds, ok := local(); ok {
			return ds, nil, nil
		}
		return nil, nil, moveFailed(reason.DataUnavailable, "substrate %s was planned as the holder of %s but does not hold it", *name, d.Digest)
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
	// Data already here (an earlier move, or a copy put by an operator) is
	// used when it matches; nothing moves then.
	if ds, ok := local(); ok {
		return ds, nil, nil
	}
	type source struct{ from, link string }
	sources := []source{{mv.From, mv.Link}}
	for _, f := range mv.Fallbacks {
		sources = append(sources, source{f.From, f.Link})
	}
	// A holder that publishes api-relay is moved from through the mailbox
	// when it has no direct endpoint or that endpoint does not answer.
	c := &identity.Client{Key: a.priv, Resolver: &identity.Resolver{Dir: a.directory()}, Relay: a.mailbox(), Backoff: a.fetchBackoff, RelayWait: a.relayWait,
		Prekeys: a.prekeys, Peers: a.peers, Zone: *zone, Paths: localPaths(), Links: a.c.ListLinks}
	fail := &moveError{code: reason.MoveFailed}
	for i, src := range sources {
		from, err := identity.Parse(src.from)
		if err != nil {
			fail.add(src.from, reason.InvalidRequest, fmt.Errorf("move step: %v", err))
			continue
		}
		started := time.Now().UTC()
		// The data keeps the jurisdictions it may go to: this agent, now a
		// holder, passes it on under the same restriction.
		var m *identity.Moved
		fetch := func(ctx context.Context) (err error) {
			m, err = c.FetchInto(ctx, from, d.Digest, store.CAS, d.Jurisdictions)
			return err
		}
		var secs float64
		if i == 0 && len(mv.Windows) > 0 {
			// A scheduled link: move only inside the planned windows; the
			// chunks of one window stay in the store for the next.
			secs, err = inWindows(ctx, mv.Windows, fetch)
		} else {
			err = fetch(ctx)
			secs = time.Since(started).Seconds()
		}
		if err != nil {
			log.Printf("%s/%s: moving %s from %s failed: %v", p.Meta.Namespace, p.Meta.Name, d.Digest, from.Short(), err)
			fail.add(src.from, codeOf(err), err)
			continue
		}
		ds, ok := local()
		if !ok {
			fail.add(src.from, reason.DataCorrupt, fmt.Errorf("%s moved but does not read back as itself", d.Digest))
			continue
		}
		log.Printf("%s/%s: moved %d bytes of %s from %s in %.3gs via %s (%d of %d chunks, %d resumed, after %d failed holders)",
			p.Meta.Namespace, p.Meta.Name, m.Bytes, d.Digest, from.Short(), secs, m.Via, m.Fetched, m.Chunks, m.Resumed, len(fail.failures))
		return ds, &receipt.Move{From: from.String(), To: me.String(), Link: src.link, Via: m.Via, Digest: d.Digest,
			Bytes: m.Bytes, Seconds: secs, Started: started, Retries: m.Retries, Resumed: m.Resumed, Fallbacks: len(fail.failures)}, nil
	}
	return nil, nil, fail
}

// load makes the runnable instance, reading spec.data as a stream when the
// problem names one. A chunk that rotted on this disk after it was checked
// returns the problem to the pool rather than failing it; ok is false when
// the problem was handed back or failed.
func (a *agent) load(ctx context.Context, p *kube.Problem, data *dataset) (*run.Instance, bool) {
	var src io.Reader
	if data != nil {
		src = data.reader()
	}
	in, err := a.loader.LoadReader(p.Spec.Instance, src, a.best)
	switch {
	case err == nil:
		return in, true
	case errors.Is(err, cas.ErrCorrupt):
		a.returnToPool(ctx, p, &moveError{code: reason.DataCorrupt, err: err})
	default:
		a.fail(ctx, p, err)
	}
	return nil, false
}

// add records a failed holder; the last failure gives the code.
func (e *moveError) add(holder, code string, err error) {
	e.code, e.err = code, err
	e.failures = append(e.failures, v1.MoveFailure{Substrate: *name, Holder: holder, Code: code, Message: err.Error(), At: time.Now().UTC()})
}

// returnToPool gives a claimed problem back to the scheduler after a
// failed move, with the reason code and a record of every holder that
// failed.
func (a *agent) returnToPool(ctx context.Context, p *kube.Problem, err error) {
	code := reason.MoveFailed
	var failures []v1.MoveFailure
	var me *moveError
	if errors.As(err, &me) {
		code, failures = me.code, me.failures
	}
	if len(failures) == 0 {
		holder := ""
		if p.Status.Plan != nil && p.Status.Plan.Move != nil {
			holder = p.Status.Plan.Move.From
		} else if p.Spec.Data != nil {
			holder = p.Spec.Data.Holder
		}
		failures = []v1.MoveFailure{{Substrate: *name, Holder: holder, Code: code, Message: err.Error(), At: time.Now().UTC()}}
	}
	log.Printf("%s/%s: move failed (%s): %v; returning it to the pool", p.Meta.Namespace, p.Meta.Name, code, err)
	st := &p.Status
	st.MoveFailures = append(st.MoveFailures, failures...)
	st.Phase, st.Plan, st.ClaimedBy, st.ClaimedAt = v1.PhasePending, nil, "", nil
	st.Replans++
	st.Message = "returned to the pool: move failed: " + err.Error()
	st.ReasonCodes = []string{code}
	if _, err := a.c.UpdateProblemStatus(ctx, p); err != nil {
		log.Printf("%s/%s: returning to the pool: %v", p.Meta.Namespace, p.Meta.Name, err)
	}
}

// returnResult moves the result's bytes back to the receiver of the plan's
// return step through the mailbox, as a stream that waits for it, and
// waits up to -return-wait for the acknowledgement. The result is kept in
// the chunk store under its digest, under the problem's jurisdictions, and
// sent under this agent's policy like any object. A return that cannot be
// sent is logged and recorded as missing; it never fails the computation.
func (a *agent) returnResult(ctx context.Context, p *kube.Problem, out []byte, digest string) *receipt.Move {
	rt := p.Status.Plan.Return
	if rt == nil {
		return nil
	}
	if a.priv == nil || out == nil {
		log.Printf("%s/%s: the result cannot be moved back from here (key or output in the device core)", p.Meta.Namespace, p.Meta.Name)
		return nil
	}
	to, err := identity.Parse(rt.To)
	if err != nil {
		log.Printf("%s/%s: return step: %v", p.Meta.Namespace, p.Meta.Name, err)
		return nil
	}
	store := localStore()
	m, err := store.CAS.Put(bytes.NewReader(out), p.Spec.Jurisdictions)
	if err != nil {
		log.Printf("%s/%s: keeping the result: %v", p.Meta.Namespace, p.Meta.Name, err)
		return nil
	}
	if m.Digest != digest {
		log.Printf("%s/%s: the result's bytes are %s, its digest %s", p.Meta.Namespace, p.Meta.Name, m.Digest, digest)
		return nil
	}
	srv := a.identityServer(a.priv, *zone, store)
	mb := a.mailbox()
	if len(rt.Windows) > 0 {
		// A scheduled link: the result is released when its window opens.
		if err := waitUntil(ctx, rt.Windows[0].Start); err != nil {
			return nil
		}
	}
	started := time.Now().UTC()
	b, err := srv.SendStream(ctx, mb, to, digest, *returnTTL, p.Spec.Jurisdictions)
	if err != nil {
		log.Printf("%s/%s: moving the result back to %s: %v", p.Meta.Namespace, p.Meta.Name, to.Short(), err)
		return nil
	}
	rec := &receipt.Move{From: identity.Of(a.priv).String(), To: to.String(), Link: rt.Link, Via: v1.TransportRelay, Digest: digest,
		Bytes: int64(len(out)), Started: started, Pending: true}
	for deadline := time.Now().Add(*returnWait); time.Now().Before(deadline); {
		ok, err := srv.Delivered(ctx, mb, b)
		if err != nil {
			log.Printf("%s/%s: the result's receiver %s refused it: %v", p.Meta.Namespace, p.Meta.Name, to.Short(), err)
			break
		}
		if ok {
			rec.Pending = false
			break
		}
		if waitUntil(ctx, time.Now().Add(a.returnPoll())) != nil {
			break
		}
	}
	rec.Seconds = time.Since(started).Seconds()
	if rec.Pending {
		// The stream stays in the mailbox until its expiry; the mailbox
		// loop of an agent with -relay keeps pumping it.
		a.mu.Lock()
		a.returning = append(a.returning, srv)
		a.mu.Unlock()
	}
	log.Printf("%s/%s: moved the result (%d bytes, %s) back to %s, acknowledged: %v", p.Meta.Namespace, p.Meta.Name, len(out), digest, to.Short(), !rec.Pending)
	return rec
}

// pumpReturns keeps sending the results whose receivers had not
// acknowledged them when they were reported, until they do or expire.
func (a *agent) pumpReturns(ctx context.Context) {
	a.mu.Lock()
	srvs := a.returning
	a.mu.Unlock()
	if len(srvs) == 0 {
		return
	}
	var keep []*identity.Server
	for _, s := range srvs {
		if n, err := s.PumpStreams(ctx, a.mailbox()); err != nil || n > 0 {
			keep = append(keep, s)
		}
	}
	a.mu.Lock()
	a.returning = keep
	a.mu.Unlock()
}

func (a *agent) returnPoll() time.Duration {
	if a.fetchBackoff > 0 {
		return a.fetchBackoff
	}
	return 200 * time.Millisecond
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
