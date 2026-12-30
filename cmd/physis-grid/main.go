// Command physis-grid keeps a directory of grid data for the scheduler and
// the agents that run next to it (their -grid-dir), so that one process asks
// the providers and the others only read files.
//
//	physis-grid -dir /grid -source live
//	    fetches each zone from its provider (Energy-Charts for DE, FR and PL,
//	    the GB Carbon Intensity API for GB) every -every. A zone that fails is
//	    retried after -retry and does not hold up the others; its last
//	    series, which reaches two days ahead, stays until then.
//	physis-grid -dir /grid -source example
//	    writes invented data (grid.Example), for places without internet
//	    access. Receipts made with it say "gridSource": "example".
package main

import (
	"context"
	"flag"
	"log"
	"net/http"
	"os/signal"
	"syscall"
	"time"

	"github.com/kuberoot-dev/physis/pkg/grid"
)

func main() {
	dir := flag.String("dir", "", "directory to keep")
	source := flag.String("source", grid.SourceLive, "live or example")
	every := flag.Duration("every", 30*time.Minute, "how often to refresh")
	retry := flag.Duration("retry", time.Minute, "how soon to retry a zone that failed")
	flag.Parse()
	if *dir == "" || (*source != grid.SourceLive && *source != grid.SourceExample) {
		log.Fatal("physis-grid needs -dir, and -source live or example")
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if *source == grid.SourceExample {
		log.Print("the grid data is invented (-source example)")
		keep(ctx, *every, *retry, func() error {
			return grid.WriteDir(*dir, *source, grid.Example(time.Now()))
		})
		return
	}
	client := &http.Client{Timeout: 2 * time.Minute}
	for _, z := range grid.DefaultZones[1:] {
		go keep(ctx, *every, *retry, func() error { return fetch(client, *dir, z) })
	}
	keep(ctx, *every, *retry, func() error { return fetch(client, *dir, grid.DefaultZones[0]) })
}

func fetch(c *http.Client, dir string, z grid.ZoneSource) error {
	p, err := grid.FetchLive(c, []grid.ZoneSource{z}, time.Now().UTC())
	if err != nil {
		return err
	}
	if err := grid.WriteDir(dir, grid.SourceLive, p); err != nil {
		return err
	}
	log.Printf("zone %s: data up to %s", z.Zone, p.Zones[z.Zone].End().Format(time.RFC3339))
	return nil
}

// keep calls f until ctx ends: every period, and sooner after a failure.
func keep(ctx context.Context, every, retry time.Duration, f func() error) {
	for {
		wait := every
		if err := f(); err != nil {
			log.Printf("%v; retrying in %s", err, retry)
			wait = retry
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}
