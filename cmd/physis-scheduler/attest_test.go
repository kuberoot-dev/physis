package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"strings"
	"testing"
	"time"

	v1 "github.com/kuberoot-dev/physis/api/v1alpha1"
	"github.com/kuberoot-dev/physis/pkg/kube"
	"github.com/kuberoot-dev/physis/pkg/kube/kubefake"
	"github.com/kuberoot-dev/physis/pkg/learn"
	"github.com/kuberoot-dev/physis/pkg/locate"
	"github.com/kuberoot-dev/physis/pkg/locate/locatetest"
	"github.com/kuberoot-dev/physis/pkg/plan"
)

// The scheduler marks a substrate attested only when it verifies, itself,
// fresh measurements by declared anchors that put the substrate inside
// its declared zone: an honest one in Orléans is; one in London that
// declares FR, one measured too long ago, one never measured and one that
// declares a jurisdiction its territory is not under are not.
func TestWithAttestations(t *testing.T) {
	now := t0
	c, _ := kubefake.New()
	ctx := context.Background()
	w := locatetest.New(locatetest.French, now)
	if err := w.Install(ctx, c, "physis-system"); err != nil {
		t.Fatal(err)
	}
	type sub struct {
		name, jur string
		where     locate.Point
		at        time.Time
		measured  bool
	}
	cases := []sub{
		{"honest", "EU", locatetest.Orleans, now.Add(-time.Minute), true},
		{"liar", "EU", locatetest.London, now.Add(-time.Minute), true},
		{"stale", "EU", locatetest.Orleans, now.Add(-2 * time.Hour), true},
		{"unmeasured", "EU", locatetest.Orleans, now, false},
		{"offshore", "US", locatetest.Orleans, now.Add(-time.Minute), true},
	}
	var subs []*kube.Substrate
	var live []*plan.Substrate
	for _, cs := range cases {
		pub, priv, _ := ed25519.GenerateKey(rand.Reader)
		k := &kube.Substrate{Spec: v1.SubstrateSpec{Physics: "cpu", Zone: "FR", Jurisdiction: cs.jur}, Status: v1.SubstrateStatus{PublicKey: hex.EncodeToString(pub), Heartbeat: now}}
		k.Meta.Name = cs.name
		subs = append(subs, k)
		live = append(live, &plan.Substrate{Name: cs.name, Zone: "FR", Jurisdiction: cs.jur})
		if cs.measured {
			if err := locatetest.Record(ctx, c, cs.name, priv, w.Measure(priv, cs.where, cs.at)); err != nil {
				t.Fatal(err)
			}
		}
	}
	s := &scheduler{c: c, store: learn.NewStore()}
	got := s.withAttestations(ctx, live, subs, now)
	want := map[string]string{"honest": "", "liar": "not attested", "stale": "older than", "unmeasured": "no Attestation", "offshore": "the substrate declares US"}
	for _, g := range got {
		why := want[g.Name]
		if g.Attested != (why == "") || !strings.Contains(g.NotAttested, why) {
			t.Errorf("%s: attested %v, %q", g.Name, g.Attested, g.NotAttested)
		}
	}
	if live[0].Attested {
		t.Fatal("the live substrates were changed in place")
	}
}
