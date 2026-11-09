package netid

import (
	"bufio"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/kuberoot-dev/physis/pkg/identity"
)

// AnnouncementAnnotation holds a node's signed announcement on its Node.
const AnnouncementAnnotation = "net.physis.kuberoot.dev/announcement"

// Announcement is what a node says about itself to the other nodes: its
// identity, where its tunnel listens and which pod range it carries. It is
// signed by the identity, so whoever can write the Node object (the API
// server, another node's credentials) cannot change what it says without
// the key. The tunnel key is the identity's box key, with the identity's
// signature over it (identity.PublishBoxKey), so it is checked against the
// identity on its own, as the relay checks it.
type Announcement struct {
	Node            string      `json:"node"`
	Identity        identity.ID `json:"identity"`
	Endpoint        string      `json:"endpoint"`
	PodCIDR         string      `json:"podCIDR"`
	BoxKey          string      `json:"boxKey"`
	BoxKeySignature string      `json:"boxKeySignature"`
	Issued          time.Time   `json:"issued"`
}

// Signed is an announcement and the signature over its exact bytes.
type Signed struct {
	Body      string `json:"body"`
	Signature string `json:"signature"`
}

// Sign makes the annotation value of an announcement.
func (a Announcement) Sign(priv ed25519.PrivateKey) (string, error) {
	if identity.Of(priv) != a.Identity {
		return "", errors.New("netid: announcement signed by another key than its identity")
	}
	if a.BoxKey == "" {
		a.BoxKey, a.BoxKeySignature = boxKey(priv)
	}
	body, err := json.Marshal(a)
	if err != nil {
		return "", err
	}
	s, err := json.Marshal(Signed{Body: base64.StdEncoding.EncodeToString(body),
		Signature: base64.StdEncoding.EncodeToString(identity.SignNode(priv, body))})
	return string(s), err
}

// ParseAnnouncement checks an annotation value: the signature must be the
// announced identity's, the node name the Node's it was read from, the pod
// range the one the control plane assigned (Node.spec.podCIDR), and the
// endpoint a host and port, and the box key signed by the identity. A node
// cannot announce another node's range. It returns the tunnel key.
func ParseAnnouncement(value, node, podCIDR string) (Announcement, Key, error) {
	a, err := parseAnnouncement(value, node, podCIDR)
	if err != nil {
		return a, Key{}, err
	}
	k, err := WireGuardPublic(a.Identity, a.BoxKey, a.BoxKeySignature)
	if err != nil {
		return a, Key{}, fmt.Errorf("netid: node %s: %w", node, err)
	}
	return a, k, nil
}

func parseAnnouncement(value, node, podCIDR string) (Announcement, error) {
	var a Announcement
	var s Signed
	if err := json.Unmarshal([]byte(value), &s); err != nil {
		return a, fmt.Errorf("netid: announcement of %s: %w", node, err)
	}
	body, err := base64.StdEncoding.DecodeString(s.Body)
	if err != nil {
		return a, fmt.Errorf("netid: announcement of %s: %w", node, err)
	}
	sig, err := base64.StdEncoding.DecodeString(s.Signature)
	if err != nil {
		return a, fmt.Errorf("netid: announcement of %s: %w", node, err)
	}
	if err := json.Unmarshal(body, &a); err != nil {
		return a, fmt.Errorf("netid: announcement of %s: %w", node, err)
	}
	if !identity.VerifyNode(a.Identity, body, sig) {
		return a, fmt.Errorf("netid: announcement of %s: %w", node, identity.ErrNotProven)
	}
	if a.Node != node {
		return a, fmt.Errorf("netid: announcement on node %s names node %s", node, a.Node)
	}
	if a.PodCIDR != podCIDR {
		return a, fmt.Errorf("netid: node %s announces pod range %s, the control plane assigned %q", node, a.PodCIDR, podCIDR)
	}
	if ap, err := netip.ParseAddrPort(a.Endpoint); err != nil || ap.Port() == 0 {
		return a, fmt.Errorf("netid: node %s announces endpoint %q, want address:port", node, a.Endpoint)
	}
	if _, _, err := net.ParseCIDR(a.PodCIDR); err != nil {
		return a, fmt.Errorf("netid: node %s: pod range %q: %w", node, a.PodCIDR, err)
	}
	return a, nil
}

// Pins remembers the identity first seen for each node (trust on first
// use). An announcement of another identity for a pinned node is refused:
// credentials that can rewrite a Node object, with a key of their own, must
// not take over the node's pod range. Replacing a node's key is an
// operator's act: delete its line from the pins file.
type Pins struct {
	Path string
	mu   sync.Mutex
	m    map[string]identity.ID
}

func (p *Pins) load() error {
	if p.m != nil {
		return nil
	}
	p.m = map[string]identity.ID{}
	if p.Path == "" {
		return nil
	}
	f, err := os.Open(p.Path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		node, addr, ok := strings.Cut(line, " ")
		if !ok {
			return fmt.Errorf("netid: pins %s: bad line %q", p.Path, line)
		}
		id, err := identity.Parse(strings.TrimSpace(addr))
		if err != nil {
			return fmt.Errorf("netid: pins %s: %w", p.Path, err)
		}
		p.m[node] = id
	}
	return sc.Err()
}

func (p *Pins) save() error {
	if p.Path == "" {
		return nil
	}
	nodes := make([]string, 0, len(p.m))
	for n := range p.m {
		nodes = append(nodes, n)
	}
	sort.Strings(nodes)
	var b strings.Builder
	b.WriteString("# node identity, pinned on first sight (physis-netd)\n")
	for _, n := range nodes {
		fmt.Fprintf(&b, "%s %s\n", n, p.m[n])
	}
	if err := os.MkdirAll(filepath.Dir(p.Path), 0o700); err != nil {
		return err
	}
	tmp := p.Path + ".tmp"
	if err := os.WriteFile(tmp, []byte(b.String()), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, p.Path)
}

// Check pins a node's identity on first sight and refuses a different one
// later.
func (p *Pins) Check(node string, id identity.ID) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.load(); err != nil {
		return err
	}
	if cur, ok := p.m[node]; ok {
		if cur != id {
			return fmt.Errorf("netid: node %s announces identity %s, pinned %s", node, id.Short(), cur.Short())
		}
		return nil
	}
	p.m[node] = id
	return p.save()
}
