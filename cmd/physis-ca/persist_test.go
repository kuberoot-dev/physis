package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/spiffe/go-spiffe/v2/spiffeid"

	"github.com/kuberoot-dev/physis/pkg/kube/kubefake"
	"github.com/kuberoot-dev/physis/pkg/svid"
)

// TestCAOutlivesThePod: the first start keeps its CA and identity in the
// Secret; a start with empty directories (a new pod) comes back with the
// same CA certificate and the same identity, so pinned agents and meshes
// still trust it; a second first start that lost the race is told so.
func TestCAOutlivesThePod(t *testing.T) {
	ctx := context.Background()
	c, _ := kubefake.New()
	td := spiffeid.RequireTrustDomainFromString("physis.local")
	start := func() (*svid.CA, string, bool) {
		*caDir, *stateDir = filepath.Join(t.TempDir(), "ca"), filepath.Join(t.TempDir(), "state")
		kept, err := restoreKept(ctx, c, "physis-system", "physis-ca-key")
		if err != nil {
			t.Fatal(err)
		}
		ca, err := svid.LoadOrCreateCA(*caDir, td, time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		id := string(identityKey())
		if !kept {
			if err := saveKept(ctx, c, "physis-system", "physis-ca-key"); err != nil {
				t.Fatal(err)
			}
		}
		return ca, id, kept
	}
	defer func(a, b string) { *caDir, *stateDir = a, b }(*caDir, *stateDir)
	first, id1, kept := start()
	if kept {
		t.Fatal("the first start found a kept CA")
	}
	second, id2, kept := start()
	if !kept || !second.Cert.Equal(first.Cert) || id1 != id2 {
		t.Fatal("a new pod came back with another CA or identity")
	}
	fi, err := os.Stat(filepath.Join(*caDir, "ca.key"))
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("restored CA key: %v %v", fi, err)
	}
	// Two first starts at once: the one that saves second loses.
	*caDir, *stateDir = filepath.Join(t.TempDir(), "ca"), filepath.Join(t.TempDir(), "state")
	if _, err := svid.LoadOrCreateCA(*caDir, td, time.Hour); err != nil {
		t.Fatal(err)
	}
	identityKey()
	if err := saveKept(ctx, c, "physis-system", "physis-ca-key"); err != errLostRace {
		t.Fatalf("the losing start: %v", err)
	}
}
