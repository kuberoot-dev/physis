package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	apierrors "k8s.io/apimachinery/pkg/api/errors"

	"github.com/kuberoot-dev/physis/pkg/kube"
)

// The files that make the trust domain's CA and the issuer's identity.
// Agents pin the issuer's identity (-svid-ca-id) and meshes trust the CA
// certificate, so a CA that comes back with new ones is another trust
// domain to all of them.
var keptFiles = []struct {
	dir  *string
	name string
}{
	{caDir, "ca.key"}, {caDir, "ca.crt"}, {stateDir, "ca-identity.key"},
}

// restoreKept writes the files kept in the Secret into their directories,
// where the CA and the identity are then loaded from. It reports whether
// the Secret existed.
func restoreKept(ctx context.Context, c *kube.Client, ns, name string) (bool, error) {
	b, err := c.SecretKey(ctx, ns, name)
	if err != nil || b == nil {
		return false, err
	}
	files := map[string][]byte{}
	if err := json.Unmarshal(b, &files); err != nil {
		return true, fmt.Errorf("secret %s/%s: %w", ns, name, err)
	}
	for _, f := range keptFiles {
		v, ok := files[f.name]
		if !ok {
			return true, fmt.Errorf("secret %s/%s has no %s", ns, name, f.name)
		}
		if err := os.MkdirAll(*f.dir, 0o700); err != nil {
			return true, err
		}
		if err := os.WriteFile(filepath.Join(*f.dir, f.name), v, 0o600); err != nil {
			return true, err
		}
	}
	return true, nil
}

// saveKept keeps the files made by this start in a new Secret. When
// another start kept its own first, that one is the CA: errLostRace says
// so, and the caller restarts from it.
func saveKept(ctx context.Context, c *kube.Client, ns, name string) error {
	files := map[string][]byte{}
	for _, f := range keptFiles {
		v, err := os.ReadFile(filepath.Join(*f.dir, f.name))
		if err != nil {
			return err
		}
		files[f.name] = v
	}
	b, _ := json.Marshal(files)
	err := c.CreateSecretKey(ctx, ns, name, b)
	if apierrors.IsAlreadyExists(err) {
		return errLostRace
	}
	return err
}

var errLostRace = errors.New("another start of the CA kept its key first")
