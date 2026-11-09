package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"sync"
	"testing"
	"time"

	v1 "github.com/kuberoot-dev/physis/api/v1alpha1"
	"github.com/kuberoot-dev/physis/pkg/cas"
	"github.com/kuberoot-dev/physis/pkg/identity"
	"github.com/kuberoot-dev/physis/pkg/plan"
)

// The move a plan orders (a chunked fetch into the chunk store) runs only
// inside its windows: the chunks of the first window stay in the store and
// the second fetches the rest.
func TestChunkedMoveSplitAcrossWindows(t *testing.T) {
	hkey, dkey := newKey(t), newKey(t)
	data := make([]byte, 6*64<<10)
	rand.Read(data)
	holder := &identity.Server{Key: hkey, Zone: "DE", Store: slowStore{&identity.Object{Data: data}, 50 * time.Millisecond}}
	ln, err := holder.Start("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	recs := []identity.Record{
		{ID: identity.Of(hkey), Substrate: "holder", Zone: "DE", Endpoints: []v1.Endpoint{{Transport: v1.TransportHTTPS, Address: ln.Addr()}}},
		{ID: identity.Of(dkey), Substrate: "dest", Zone: "FR"},
	}
	res := &identity.Resolver{Dir: identity.DirectoryFunc(func(context.Context) ([]identity.Record, error) { return recs, nil })}
	holder.Resolver = res
	var mu sync.Mutex
	var arrivals []time.Time
	c := &identity.Client{Key: dkey, Resolver: res, MoveChunkSize: 64 << 10, Backoff: time.Millisecond,
		OnChunk: func(int64, int64) { mu.Lock(); arrivals = append(arrivals, time.Now()); mu.Unlock() }}
	st := &cas.Store{Dir: t.TempDir()}
	now := time.Now()
	ws := []plan.Segment{{Start: now, End: now.Add(180 * time.Millisecond)}, {Start: now.Add(450 * time.Millisecond), End: now.Add(5 * time.Second)}}
	var m *identity.Moved
	_, err = inWindows(context.Background(), ws, func(ctx context.Context) (err error) {
		m, err = c.FetchInto(ctx, identity.Of(hkey), identity.Digest(data), st, nil)
		return err
	})
	if err != nil || !st.Has(identity.Digest(data)) {
		t.Fatalf("move: %v", err)
	}
	in1, in2 := 0, 0
	for _, a := range arrivals {
		switch {
		case !a.After(ws[0].End.Add(10 * time.Millisecond)):
			in1++
		case !a.Before(ws[1].Start):
			in2++
		default:
			t.Errorf("a chunk arrived between the windows at +%v", a.Sub(now))
		}
	}
	if in1 == 0 || in2 == 0 || m.Resumed == 0 {
		t.Fatalf("not split: %d chunks in the first window, %d in the second, %+v", in1, in2, m)
	}
}

// slowStore serves one object and takes a while per request, like a link
// slower than localhost, so that a window closes in the middle of a move.
type slowStore struct {
	o     *identity.Object
	delay time.Duration
}

func (s slowStore) Get(string) (*identity.Object, error) {
	time.Sleep(s.delay)
	return s.o, nil
}

// TestMoveSplitAcrossWindows: the move runs in the first window until it
// closes, keeps what it has, waits, and finishes in the second; no byte
// arrives between the windows, and the measured time is the time inside
// them.
func TestMoveSplitAcrossWindows(t *testing.T) {
	hkey, dkey := newKey(t), newKey(t)
	data := make([]byte, 6*64<<10)
	rand.Read(data)
	holder := &identity.Server{Key: hkey, Zone: "DE", Store: slowStore{&identity.Object{Data: data}, 50 * time.Millisecond}}
	ln, err := holder.Start("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	recs := []identity.Record{
		{ID: identity.Of(hkey), Substrate: "holder", Zone: "DE", Jurisdiction: "EU", Endpoints: []v1.Endpoint{{Transport: v1.TransportHTTPS, Address: ln.Addr()}}},
		{ID: identity.Of(dkey), Substrate: "dest", Zone: "FR", Jurisdiction: "EU"},
	}
	res := &identity.Resolver{Dir: identity.DirectoryFunc(func(context.Context) ([]identity.Record, error) { return recs, nil })}
	holder.Resolver = res

	var mu sync.Mutex
	var arrivals []time.Time
	c := &identity.Client{Key: dkey, Resolver: res, ChunkSize: 64 << 10, Backoff: time.Millisecond,
		OnChunk: func(int64, int64) { mu.Lock(); arrivals = append(arrivals, time.Now()); mu.Unlock() }}
	now := time.Now()
	ws := []plan.Segment{{Start: now, End: now.Add(130 * time.Millisecond)}, {Start: now.Add(400 * time.Millisecond), End: now.Add(5 * time.Second)}}
	f, secs, err := fetchInWindows(context.Background(), c, identity.Of(hkey), identity.Digest(data), ws)
	if err != nil || !bytes.Equal(f.Data, data) {
		t.Fatalf("move: %v", err)
	}
	in1, in2 := 0, 0
	for _, a := range arrivals {
		switch {
		case !a.After(ws[0].End.Add(10 * time.Millisecond)):
			in1++
		case !a.Before(ws[1].Start):
			in2++
		default:
			t.Errorf("a chunk arrived between the windows at +%v", a.Sub(now))
		}
	}
	if in1 == 0 || in2 == 0 {
		t.Fatalf("not split: %d chunks in the first window, %d in the second", in1, in2)
	}
	if secs >= time.Since(now).Seconds()-0.2 {
		t.Fatalf("measured %.3fs includes the wait between windows", secs)
	}
	// Windows too short for the whole move: it fails as such, and the
	// windows already past are not waited for.
	past := []plan.Segment{{Start: now.Add(-time.Hour), End: now.Add(-time.Minute)}, {Start: time.Now(), End: time.Now().Add(60 * time.Millisecond)}}
	if _, _, err := fetchInWindows(context.Background(), c, identity.Of(hkey), identity.Digest(data), past); !errors.Is(err, errWindowClosed) {
		t.Fatalf("short windows: %v", err)
	}
}
