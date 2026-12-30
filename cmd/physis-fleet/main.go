// Command physis-fleet runs one physis-agent process for each substrate of a
// table like hack/fleet.tsv, where a deployment for each would be too much:
// on one machine, or in one pod. Every agent stays a process of its own, so
// the CPU time it charges is its own. An agent that exits is started again.
//
//	physis-fleet -fleet fleet.tsv -data /data -state /state -- \
//	    -kubeconfig agent.conf -grid-dir /grid
//
// What follows "--" is given to every agent.
package main

import (
	"bufio"
	"context"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/kuberoot-dev/physis/pkg/device"
	"github.com/kuberoot-dev/physis/pkg/kube"
)

type substrate struct {
	Name, Physics, Zone, Operator, Jurisdiction string
	Slots                                       int
}

func main() {
	fleetFile := flag.String("fleet", "", "table: name, physics, zone, operator, jurisdiction, slots, separated by tabs")
	agent := flag.String("agent", "physis-agent", "the agent's program")
	data := flag.String("data", "/data", "directory of the benchmark inputs; missing ones are downloaded")
	bestFound := flag.String("best-found", "", "best-found.json to put into -data")
	state := flag.String("state", "/state", "each agent keeps its state in <state>/<name>")
	listen := flag.String("listen", "", "serve /readyz here: 200 when every substrate has sent a heartbeat")
	kubeconfig := flag.String("kubeconfig", "", "kubeconfig for /readyz")
	flag.Parse()
	fleet, err := readFleet(*fleetFile)
	if err != nil {
		log.Fatal(err)
	}
	if err := prepareData(*data, *bestFound); err != nil {
		log.Fatal(err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if *listen != "" {
		c, err := kube.New(*kubeconfig)
		if err != nil {
			log.Fatal(err)
		}
		go func() { log.Fatal(http.ListenAndServe(*listen, ready(c, fleet))) }()
	}
	// The agents wait a little for the inputs, so that a problem submitted at
	// once finds them; without internet access they start all the same.
	first := make(chan struct{})
	go fetchInputs(ctx, &http.Client{Timeout: 2 * time.Minute}, *data, inputs, time.Minute, func() { close(first) })
	select {
	case <-first:
	case <-time.After(20 * time.Second):
		log.Print("starting without all of the benchmark inputs")
	}
	var wg sync.WaitGroup
	for _, s := range fleet {
		args := append(s.args(*data, *state), flag.Args()...)
		wg.Go(func() { supervise(ctx, s.Name, *agent, args, time.Second) })
	}
	wg.Wait()
}

func (s substrate) args(data, state string) []string {
	return []string{"-name", s.Name, "-physics", s.Physics, "-zone", s.Zone, "-operator", s.Operator, "-jurisdiction", s.Jurisdiction,
		"-slots", strconv.Itoa(s.Slots), "-data", data, "-state", filepath.Join(state, s.Name), "-key-secret", "agent-key-" + s.Name}
}

func readFleet(path string) ([]substrate, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []substrate
	seen := map[string]bool{}
	for sc := bufio.NewScanner(f); sc.Scan(); {
		line := sc.Text()
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		s, err := parseSubstrate(line)
		if err != nil {
			return nil, fmt.Errorf("%s: %q: %w", path, line, err)
		}
		if seen[s.Name] {
			return nil, fmt.Errorf("%s: two substrates are called %s", path, s.Name)
		}
		seen[s.Name] = true
		out = append(out, s)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%s names no substrates", path)
	}
	return out, nil
}

func parseSubstrate(line string) (substrate, error) {
	c := strings.Split(line, "\t")
	if len(c) != 6 {
		return substrate{}, fmt.Errorf("%d columns, want 6", len(c))
	}
	slots, err := strconv.Atoi(c[5])
	if err != nil || slots < 1 {
		return substrate{}, fmt.Errorf("slots %q", c[5])
	}
	if device.Builtin(device.Physics(c[1])) == nil {
		return substrate{}, fmt.Errorf("unknown physics %q", c[1])
	}
	return substrate{Name: c[0], Physics: c[1], Zone: c[2], Operator: c[3], Jurisdiction: c[4], Slots: slots}, nil
}

// supervise runs the program until ctx ends, and prefixes its log.
func supervise(ctx context.Context, name, program string, args []string, pause time.Duration) {
	for ctx.Err() == nil {
		cmd := exec.CommandContext(ctx, program, args...)
		cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
		cmd.WaitDelay = 5 * time.Second
		r, w := io.Pipe()
		cmd.Stdout, cmd.Stderr = w, w
		done := make(chan struct{})
		go func() {
			defer close(done)
			for sc := bufio.NewScanner(r); sc.Scan(); {
				fmt.Printf("%s: %s\n", name, sc.Text())
			}
			io.Copy(io.Discard, r)
		}()
		err := cmd.Run()
		w.Close()
		<-done
		if ctx.Err() != nil {
			return
		}
		log.Printf("%s ended (%v); starting it again in %s", name, err, pause)
		select {
		case <-ctx.Done():
		case <-time.After(pause):
		}
	}
}

// ready answers 200 once every substrate of the fleet has been heard from.
// It stays at 200: an agent that is lost later is the scheduler's business,
// and no reason to cut callers off from the API.
func ready(c *kube.Client, fleet []substrate) http.Handler {
	mux := http.NewServeMux()
	var complete atomic.Bool
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		if complete.Load() {
			fmt.Fprintf(w, "%d substrates\n", len(fleet))
			return
		}
		subs, err := c.ListSubstrates(r.Context())
		if err != nil {
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
			return
		}
		alive := map[string]bool{}
		for _, s := range subs {
			alive[s.Meta.Name] = time.Since(s.Status.Heartbeat) < 30*time.Second
		}
		var silent []string
		for _, s := range fleet {
			if !alive[s.Name] {
				silent = append(silent, s.Name)
			}
		}
		if len(silent) > 0 {
			http.Error(w, "no heartbeat of "+strings.Join(silent, ", "), http.StatusServiceUnavailable)
			return
		}
		complete.Store(true)
		fmt.Fprintf(w, "%d substrates\n", len(fleet))
	})
	return mux
}
