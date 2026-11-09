package main

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/spiffe/go-spiffe/v2/spiffeid"
	"github.com/spiffe/go-spiffe/v2/svid/x509svid"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/kuberoot-dev/physis/pkg/identity"
	"github.com/kuberoot-dev/physis/pkg/kube"
	"github.com/kuberoot-dev/physis/pkg/svid"
)

// TestAgentKeepsItsSVIDs: with -svid-ca the agent gets its substrate's
// SVID from the issuer it pins, writes it where spiffe-helper would, holds
// a workload SVID only while it runs the problem, and its identity
// endpoint accepts SVID peers.
func TestAgentKeepsItsSVIDs(t *testing.T) {
	td := spiffeid.RequireTrustDomainFromString("physis.test")
	ca, err := svid.NewCA(td, time.Hour, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	caKey := newKey(t)
	is := &svid.Issuer{CA: ca, Key: caKey, Logf: t.Logf,
		Auth: svid.AuthorizerFunc(func(context.Context, identity.ID, string, string, string) error { return nil })}
	ln, err := is.Start("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	dir := t.TempDir()
	*svidCA, *svidCAID, *trustDomain, *svidDir = ln.Addr(), identity.Of(caKey).String(), td.Name(), dir
	defer func() { *svidCA, *svidCAID, *svidDir = "", "", "" }()
	priv := newKey(t)
	a := &agent{priv: priv}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	a.startSVID(ctx, priv)
	if a.peers == nil {
		t.Fatal("the identity endpoint does not accept SVID peers")
	}
	want, _ := svid.SubstrateID(td, identity.Of(priv))
	var v *x509svid.SVID
	for range 300 {
		if v, err = x509svid.Load(filepath.Join(dir, svid.FileSVID), filepath.Join(dir, svid.FileKey)); err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err != nil || v.ID != want {
		t.Fatalf("SVID file: %v", err)
	}
	p := &kube.Problem{Meta: metav1.ObjectMeta{Namespace: "team", Name: "job"}}
	drop := a.workloadSVID(ctx, p)
	wl, _ := svid.WorkloadID(td, "team", "job")
	has := func() bool {
		for _, s := range a.svid.svids.SVIDs() {
			if s.ID == wl {
				return true
			}
		}
		return false
	}
	for range 300 {
		if has() {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !has() {
		t.Fatal("no workload SVID while running")
	}
	drop()
	for range 300 {
		if !has() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the workload SVID outlived the run")
}
