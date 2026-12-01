package main

import (
	"crypto/ed25519"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/kuberoot-dev/physis/pkg/receipt"
)

// A receipt of an unsigned problem verifies offline against the substrate's
// published key, and a copy changed after signing does not.
func TestVerifyReceiptWithSubstrateKey(t *testing.T) {
	_, priv, _ := ed25519.GenerateKey(nil)
	s := receipt.NewSigner(priv, 0, "")
	r := &receipt.Receipt{Problem: "demo/p", Substrate: "cpu-de", DeviceJoules: 1.5}
	s.Sign(r)
	dir := t.TempDir()
	write := func(name string, r *receipt.Receipt) string {
		b, _ := json.Marshal(map[string]any{"spec": r})
		p := filepath.Join(dir, name)
		os.WriteFile(p, b, 0o600)
		return p
	}
	good := write("good.json", r)
	if err := verify([]string{"-receipt", good, "-key", s.PublicKey()}); err != nil {
		t.Fatalf("genuine receipt: %v", err)
	}
	bad := *r
	bad.DeviceJoules = 0.1
	if err := verify([]string{"-receipt", write("bad.json", &bad), "-key", s.PublicKey()}); err == nil {
		t.Fatal("tampered receipt verified")
	}
	_, other, _ := ed25519.GenerateKey(nil)
	if err := verify([]string{"-receipt", good, "-key", receipt.NewSigner(other, 0, "").PublicKey()}); err == nil {
		t.Fatal("receipt verified against another substrate's key")
	}
}
