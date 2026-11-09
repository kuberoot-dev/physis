package relay

import (
	"context"
	"io"
	"math/rand/v2"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	v1 "github.com/kuberoot-dev/physis/api/v1alpha1"
	"github.com/kuberoot-dev/physis/pkg/cas"
	"github.com/kuberoot-dev/physis/pkg/identity"
	"github.com/kuberoot-dev/physis/pkg/kube/kubefake"
)

func generated(seed byte, size int64) io.Reader {
	var s [32]byte
	s[0] = seed
	return io.LimitReader(rand.NewChaCha8(s), size)
}

// A move from a holder that has only api-relay, of a dataset forty-eight
// times the size of one message, through Message objects: the holder
// answers with a windowed stream, the API server never keeps more than the
// window of chunks, and no object is left when the move is done. A
// stream given up halfway leaves at most a window behind, and the sweep
// removes it at its expiry.
func TestLargeMoveThroughAPIRelay(t *testing.T) {
	c, _ := kubefake.New()
	mb := &Mailbox{C: c, Namespace: ns}
	w := &world{}
	b := w.add(t, "b", v1.Endpoint{Transport: v1.TransportRelay})
	a := w.add(t, "a")
	tmp := t.TempDir()
	hold := identity.LocalStore{Files: identity.DirStore{Dir: filepath.Join(tmp, "b-files")}, CAS: &cas.Store{Dir: filepath.Join(tmp, "b-cas")}}
	b.srv.Store = hold
	b.srv.Stream = identity.StreamLimits{Window: 4}
	const size = 48 * identity.MaxRelayBytes
	m, err := hold.CAS.Put(generated(1, size), []string{"EU"})
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var most atomic.Int64
	go func() {
		for ctx.Err() == nil {
			b.srv.ServeRelay(ctx, mb)
			b.srv.PumpStreams(ctx, mb)
			if n := int64(count(t, c)); n > most.Load() {
				most.Store(n)
			}
			time.Sleep(2 * time.Millisecond)
		}
	}()
	recv := &cas.Store{Dir: filepath.Join(tmp, "a-cas")}
	cl := &identity.Client{Key: a.key, Resolver: &identity.Resolver{Dir: w.dir()}, Relay: mb, Backoff: time.Millisecond, RelayPoll: 2 * time.Millisecond, RelayWait: 5 * time.Second}
	mv, err := cl.FetchInto(context.Background(), b.rec.ID, m.Digest, recv, []string{"EU"})
	if err != nil {
		t.Fatal(err)
	}
	if mv.Via != v1.TransportRelay || mv.Bytes != size || !recv.Has(m.Digest) {
		t.Fatalf("moved %+v", mv)
	}
	deadline := time.Now().Add(2 * time.Second)
	for count(t, c) != 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if n := count(t, c); n != 0 {
		t.Fatalf("%d Message objects left", n)
	}
	if most.Load() > 4+1+1+2 {
		t.Fatalf("the API server kept %d messages at once for a window of 4", most.Load())
	}
	t.Logf("%d chunks of %d bytes through Message objects, at most %d objects at once", mv.Chunks, m.ChunkSize, most.Load())

	// A receiver that gives up after the first chunks: what the holder
	// posted stays until the stream's expiry, and is swept then.
	recv2 := &cas.Store{Dir: filepath.Join(tmp, "a2-cas")}
	gctx, gcancel := context.WithCancel(context.Background())
	cl.StreamTTL = time.Minute
	cl.OnChunk = func(done, total int64) {
		if done >= 2 {
			gcancel()
		}
	}
	if _, err := cl.FetchInto(gctx, b.rec.ID, m.Digest, recv2, nil); err == nil {
		t.Fatal("the abandoned move succeeded")
	}
	time.Sleep(50 * time.Millisecond)
	cancel() // the holder stops too
	time.Sleep(10 * time.Millisecond)
	left := count(t, c)
	if left > 4+1 {
		t.Fatalf("%d messages left by an abandoned stream, more than its window", left)
	}
	later := &Mailbox{C: c, Namespace: ns, Now: func() time.Time { return time.Now().Add(2 * time.Minute) }}
	if n, err := later.Sweep(context.Background()); err != nil || n != left {
		t.Fatalf("swept %d of %d: %v", n, left, err)
	}
}
