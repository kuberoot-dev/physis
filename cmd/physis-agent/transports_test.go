package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"testing"

	v1 "github.com/kuberoot-dev/physis/api/v1alpha1"
	"github.com/kuberoot-dev/physis/pkg/identity"
)

func TestExtraTransports(t *testing.T) {
	_, priv, _ := ed25519.GenerateKey(rand.Reader)
	srv := &identity.Server{Key: priv, Store: &identity.MemStore{}}
	*listen = "127.0.0.1:7473" // Homa servers need a port below 32768
	t.Cleanup(func() { *listen = "" })
	if _, err := startIdentity(srv, []string{"carrier-pigeon"}); err == nil {
		t.Fatal("unknown transport accepted")
	}
	ln, err := startIdentity(srv, []string{v1.TransportQUIC, v1.TransportHoma, v1.TransportMPTCP})
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	eps := extraEndpoints(srv, ln, []string{v1.TransportQUIC, v1.TransportHoma, v1.TransportMPTCP}, "10.0.0.1:7443")
	got := map[string]v1.Endpoint{}
	for _, e := range eps {
		got[e.Transport] = e
	}
	if e, ok := got[v1.TransportQUIC]; !ok || e.Address != "10.0.0.1:7443" {
		t.Fatalf("quic not published: %+v", eps)
	}
	if _, ok := got[v1.TransportHoma]; ok != (identity.HomaAvailable() == nil) {
		t.Fatalf("homa published %v, available %v", ok, identity.HomaAvailable())
	}
	if e, ok := got[v1.TransportMPTCP]; ok != (identity.MPTCP().Available() == nil) || (ok && e.Paths < 1) {
		t.Fatalf("mptcp endpoint %+v, available %v", e, identity.MPTCP().Available())
	}
}
