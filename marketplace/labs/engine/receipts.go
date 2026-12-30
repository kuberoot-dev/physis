package main

import (
	"crypto/ed25519"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/kuberoot-dev/physis/pkg/device"
	"github.com/kuberoot-dev/physis/pkg/plan"
	"github.com/kuberoot-dev/physis/pkg/problem"
	"github.com/kuberoot-dev/physis/pkg/receipt"
	"github.com/kuberoot-dev/physis/pkg/run"
	"github.com/kuberoot-dev/physis/pkg/solve"
)

// What can have happened to a history.
const (
	edited  = iota // a figure was changed after signing
	foreign        // someone else signed a receipt in the substrate's name
	removed        // a receipt is missing
	kinds
)

var kindNames = [kinds]string{edited: "edited", foreign: "foreign", removed: "removed"}

// key makes the lab's key pair of a name. Labs have no secrets: anyone can
// derive these keys.
func key(name string) ed25519.PrivateKey {
	seed := make([]byte, ed25519.SeedSize)
	copy(seed, "physis lab: "+name)
	return ed25519.NewKeyFromSeed(seed)
}

type chain struct {
	Substrate string             `json:"substrate"`
	Key       string             `json:"key"` // as published in Substrate.status.publicKey
	Receipts  []*receipt.Receipt `json:"receipts"`
	Kind      string             `json:"kind"`
	Seq       uint64             `json:"seq"` // which receipt was forged or removed
}

// forgedChain solves six problems on an emulated annealer, signs a receipt for
// each as its agent does, and then forges the history.
func (e *engine) forgedChain(kind int) (*chain, error) {
	if kind < 0 || kind >= kinds {
		return nil, fmt.Errorf("no forgery %d", kind)
	}
	i := slices.IndexFunc(e.substrates, func(s *plan.Substrate) bool { return s.Name == "ising-digital-pl" })
	if i < 0 {
		return nil, fmt.Errorf("the fleet has no ising-digital-pl")
	}
	s := e.substrates[i]
	signer := receipt.NewSigner(key(s.Name), 0, "")
	c := &chain{Substrate: s.Name, Key: signer.PublicKey(), Kind: kindNames[kind], Seq: uint64(3 + kind%2)}
	for n := range 6 {
		r, err := e.solve(s, uint64(10*kind+n), now.Add(time.Duration(n)*7*time.Minute))
		if err != nil {
			return nil, err
		}
		r.Problem = fmt.Sprintf("lab/route-%d", n+1)
		signer.Sign(r)
		c.Receipts = append(c.Receipts, r)
	}
	at := int(c.Seq) - 1
	switch kind {
	case edited:
		c.Receipts[at].DeviceJoules /= 10
	case foreign:
		// The forger runs the next receipts too: the chain has to be of one
		// piece, or its links give the forgery away.
		stranger := receipt.NewSigner(key("a stranger"), c.Seq-1, c.Receipts[at-1].Hash())
		for _, r := range c.Receipts[at:] {
			stranger.Sign(r)
		}
	case removed:
		c.Receipts = slices.Delete(c.Receipts, at, at+1)
	}
	return c, nil
}

// solve runs the annealer on a random graph and fills in a receipt.
func (e *engine) solve(s *plan.Substrate, seed uint64, at time.Time) (*receipt.Receipt, error) {
	g := problem.RandomGraph(20, 0.5, seed)
	in := &run.Instance{Graph: g, Reference: solve.ExactMaxCut(g).Cut}
	res, err := run.Execute(s.Model, "anneal", "w300", in, seed)
	if err != nil {
		return nil, err
	}
	d := time.Duration(res.Device.Seconds * float64(time.Second))
	ci := e.grid.Zones[s.Zone].CarbonActual(at, d)
	return &receipt.Receipt{Requester: "lab", InstanceDigest: in.Digest(), Algorithm: "anneal", Effort: "w300", Code: "lab", Seed: seed,
		Substrate: s.Name, Physics: string(device.IsingDigital), Emulated: true, Zone: s.Zone, ResultDigest: res.ResultDigest, Quality: res.Quality, Value: res.Value,
		Started: at, Finished: at.Add(d), SpinUpdates: res.Ops.SpinUpdates, MACs: res.Ops.MACs, DeviceSeconds: res.Device.Seconds, DeviceJoules: res.Device.Joules,
		EnergySource: "model", CI: ci, GCO2: res.Device.Joules / 3.6e6 * ci,
		EUR: res.Device.Joules / 3.6e9 * e.grid.Zones[s.Zone].PriceAt(at, d), GridSource: e.grid.Source}, nil
}

// verdict is what verification says; Error is empty when it passes.
type verdict struct {
	Error string `json:"error"`
}

// verify checks one receipt, or a chain of them, as physis-submit verify does.
func verify(r *request) (*verdict, error) {
	text := r.Chain
	if len(text) == 0 {
		text = []string{r.Receipt}
	}
	var rs []*receipt.Receipt
	for _, t := range text {
		one := &receipt.Receipt{}
		if err := json.Unmarshal([]byte(t), one); err != nil {
			return nil, err
		}
		rs = append(rs, one)
	}
	var err error
	if len(r.Chain) > 0 {
		err = receipt.VerifyChain(rs, r.Key)
	} else {
		err = receipt.Verify(rs[0], r.Key)
	}
	if err != nil {
		return &verdict{Error: err.Error()}, nil
	}
	return &verdict{}, nil
}
