package svid

import (
	"context"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/spiffe/go-spiffe/v2/bundle/x509bundle"
	"github.com/spiffe/go-spiffe/v2/spiffeid"
	"github.com/spiffe/go-spiffe/v2/svid/x509svid"
)

// Source holds the SVIDs an agent currently has and the trust bundle,
// keeps them fresh, and tells whoever watches when they change. It is a
// go-spiffe x509svid.Source (the default SVID, the substrate's) and an
// x509bundle.Source, so go-spiffe's tlsconfig can use it directly.
type Source struct {
	mu     sync.Mutex
	order  []string
	svids  map[string]*x509svid.SVID
	bundle *x509bundle.Bundle
	subs   map[chan struct{}]struct{}
}

var (
	_ x509svid.Source   = (*Source)(nil)
	_ x509bundle.Source = (*Source)(nil)
)

// NewSource makes an empty source.
func NewSource() *Source {
	return &Source{svids: map[string]*x509svid.SVID{}, subs: map[chan struct{}]struct{}{}}
}

func (s *Source) notifyLocked() {
	for c := range s.subs {
		select {
		case c <- struct{}{}:
		default:
		}
	}
}

// Set keeps an SVID under a key; the first key set is the default SVID.
func (s *Source) Set(key string, v *x509svid.SVID, b *x509bundle.Bundle) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.svids[key]; !ok {
		s.order = append(s.order, key)
	}
	s.svids[key] = v
	if b != nil {
		s.bundle = b
	}
	s.notifyLocked()
}

// Remove drops an SVID, for a workload that finished.
func (s *Source) Remove(key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.svids[key]; !ok {
		return
	}
	delete(s.svids, key)
	for i, k := range s.order {
		if k == key {
			s.order = append(s.order[:i:i], s.order[i+1:]...)
			break
		}
	}
	s.notifyLocked()
}

// SVIDs returns the SVIDs held, the default first.
func (s *Source) SVIDs() []*x509svid.SVID {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]*x509svid.SVID, 0, len(s.order))
	for _, k := range s.order {
		out = append(out, s.svids[k])
	}
	return out
}

// Bundle is the current trust bundle, nil before the first SVID.
func (s *Source) Bundle() *x509bundle.Bundle {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.bundle
}

// GetX509SVID returns the default SVID.
func (s *Source) GetX509SVID() (*x509svid.SVID, error) {
	if v := s.SVIDs(); len(v) > 0 {
		return v[0], nil
	}
	return nil, errors.New("svid: no SVID yet")
}

// GetX509BundleForTrustDomain returns the bundle of the trust domain.
func (s *Source) GetX509BundleForTrustDomain(td spiffeid.TrustDomain) (*x509bundle.Bundle, error) {
	b := s.Bundle()
	if b == nil || b.TrustDomain() != td {
		return nil, fmt.Errorf("svid: no bundle for trust domain %s", td)
	}
	return b, nil
}

// Watch returns a channel that receives after every change, and a
// function to stop watching.
func (s *Source) Watch() (<-chan struct{}, func()) {
	c := make(chan struct{}, 1)
	s.mu.Lock()
	s.subs[c] = struct{}{}
	s.mu.Unlock()
	return c, func() {
		s.mu.Lock()
		delete(s.subs, c)
		s.mu.Unlock()
	}
}

// FetchFunc obtains a fresh SVID, normally Fetch from the CA.
type FetchFunc func(ctx context.Context) (*x509svid.SVID, *x509bundle.Bundle, error)

// Keep holds an SVID under key and renews it at half its lifetime, until
// ctx ends; then it drops it. A failed renewal is retried with a backoff
// while the current SVID is still valid; one that has expired is dropped
// rather than served.
func (s *Source) Keep(ctx context.Context, key string, fetch FetchFunc, logf func(string, ...any)) {
	defer s.Remove(key)
	backoff := time.Second
	for {
		v, b, err := fetch(ctx)
		var wait time.Duration
		if err != nil {
			if logf != nil {
				logf("svid: %s: %v (retrying in %s)", key, err, backoff)
			}
			s.mu.Lock()
			if cur := s.svids[key]; cur != nil && !time.Now().Before(cur.Certificates[0].NotAfter) {
				s.mu.Unlock()
				s.Remove(key)
			} else {
				s.mu.Unlock()
			}
			wait, backoff = backoff, min(2*backoff, time.Minute)
		} else {
			s.Set(key, v, b)
			backoff = time.Second
			leaf := v.Certificates[0]
			wait = leaf.NotAfter.Sub(leaf.NotBefore) / 2
			wait -= time.Since(leaf.NotBefore)
			if wait < time.Second {
				wait = time.Second
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

// Default names of the files, those of spiffe-helper.
const (
	FileSVID   = "svid.pem"
	FileKey    = "svid_key.pem"
	FileBundle = "svid_bundle.pem"
)

// WriteFiles writes an SVID, its key and the bundle to dir as PEM, under
// the names spiffe-helper uses, each file replaced whole (written aside and
// renamed), the key readable by the owner only.
func WriteFiles(dir string, v *x509svid.SVID, b *x509bundle.Bundle) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	var chain []byte
	for _, c := range v.Certificates {
		chain = append(chain, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: c.Raw})...)
	}
	kd, err := x509.MarshalPKCS8PrivateKey(v.PrivateKey)
	if err != nil {
		return err
	}
	var bundle []byte
	for _, c := range b.X509Authorities() {
		bundle = append(bundle, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: c.Raw})...)
	}
	for _, f := range []struct {
		name string
		data []byte
		mode os.FileMode
	}{{FileKey, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: kd}), 0o600}, {FileSVID, chain, 0o644}, {FileBundle, bundle, 0o644}} {
		tmp := filepath.Join(dir, "."+f.name+".tmp")
		if err := os.WriteFile(tmp, f.data, f.mode); err != nil {
			return err
		}
		if err := os.Rename(tmp, filepath.Join(dir, f.name)); err != nil {
			return err
		}
	}
	return nil
}

// WriteOnChange writes the default SVID to dir whenever it changes, until
// ctx ends.
func (s *Source) WriteOnChange(ctx context.Context, dir string, logf func(string, ...any)) {
	c, stop := s.Watch()
	defer stop()
	var last []byte
	for {
		if v, err := s.GetX509SVID(); err == nil && s.Bundle() != nil {
			if raw := v.Certificates[0].Raw; string(raw) != string(last) {
				if err := WriteFiles(dir, v, s.Bundle()); err != nil && logf != nil {
					logf("svid: writing %s: %v", dir, err)
				} else {
					last = raw
				}
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-c:
		}
	}
}
