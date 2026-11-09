package main

import (
	"crypto/ed25519"
	"flag"
	"log"
	"path/filepath"
	"sync"
	"time"

	v1 "github.com/kuberoot-dev/physis/api/v1alpha1"
	"github.com/kuberoot-dev/physis/pkg/identity"
)

// Identities beyond the substrate's key (docs/network.md, "Workload and
// mandate identities", "SPIFFE", "Forward secrecy"). Everything here is off
// by default.
var (
	prekeysOn       = flag.Bool("prekeys", false, "publish signed X25519 prekeys in status.prekeys and erase their private parts when they expire, so relayed messages sealed to them cannot be opened afterwards, even with the identity key (forward secrecy)")
	prekeysLifetime = flag.Duration("prekey-lifetime", 48*time.Hour, "lifetime of a prekey; a new one is made at half of it, so relayed messages of up to half of it are sealed with forward secrecy")
)

// agentIdentities is the agent's state for these features.
type agentIdentities struct {
	// prekeys holds the private parts of the identity's prekeys, in
	// <state>/prekeys; nil without -prekeys.
	prekeys *identity.PrekeyStore
	// peers maps peers that present X.509-SVIDs to identities; nil
	// without an SVID trust bundle.
	peers identity.PeerMapper

	pkMu      sync.Mutex
	published []v1.Prekey
}

// startPrekeys opens the prekey store when -prekeys is on.
func (a *agent) startPrekeys(priv ed25519.PrivateKey) {
	if !*prekeysOn {
		return
	}
	a.prekeys = &identity.PrekeyStore{Dir: filepath.Join(*stateDir, "prekeys"), Lifetime: *prekeysLifetime}
	a.rotatePrekeys(priv)
}

// rotatePrekeys erases expired prekeys, makes a new one when it is due,
// and keeps what the heartbeat publishes.
func (a *agent) rotatePrekeys(priv ed25519.PrivateKey) {
	if a.prekeys == nil || priv == nil {
		return
	}
	ps, err := a.prekeys.Rotate(priv)
	if err != nil {
		log.Printf("prekeys: %v", err)
		return
	}
	a.pkMu.Lock()
	a.published = ps
	a.pkMu.Unlock()
}

// publishedPrekeys is what the heartbeat writes into status.prekeys; it
// rotates them first.
func (a *agent) publishedPrekeys() []v1.Prekey {
	a.rotatePrekeys(a.priv)
	a.pkMu.Lock()
	defer a.pkMu.Unlock()
	return a.published
}
