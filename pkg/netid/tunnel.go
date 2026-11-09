package netid

import (
	"encoding/hex"
	"fmt"
	"net"
	"sort"
	"strings"

	corev1 "k8s.io/api/core/v1"

	"github.com/kuberoot-dev/physis/pkg/identity"
)

// DefaultTunnelPort is where the tunnel listens (WireGuard's usual port).
const DefaultTunnelPort = 51820

// KeepaliveSeconds keeps NAT and conntrack state on the path alive.
const KeepaliveSeconds = 25

// Peer is another node as the tunnel knows it: its identity, the WireGuard
// key derived from it, where it listens, and the one pod range packets from
// it may carry as their source. That last part is what makes a source
// address in another node's range mean "sent by that node": WireGuard drops
// any packet whose inner source is outside the AllowedIPs of the key that
// encrypted it.
type Peer struct {
	Node       string
	Identity   identity.ID
	PublicKey  Key
	Endpoint   string
	AllowedIPs []string
}

// Peers reads the other nodes' announcements. A node without one, with one
// that fails verification, or whose identity differs from the one pinned
// for it is left out and reported; pin may be nil.
func Peers(self string, nodes []*corev1.Node, pin func(node string, id identity.ID) error) ([]Peer, []string) {
	var out []Peer
	var problems []string
	claimed := map[identity.ID]string{}
	for _, n := range nodes {
		if n.Name == self {
			continue
		}
		v := n.Annotations[AnnouncementAnnotation]
		if v == "" {
			problems = append(problems, fmt.Sprintf("node %s: no announcement yet", n.Name))
			continue
		}
		a, err := ParseAnnouncement(v, n.Name, n.Spec.PodCIDR)
		if err != nil {
			problems = append(problems, err.Error())
			continue
		}
		if other, ok := claimed[a.Identity]; ok {
			problems = append(problems, fmt.Sprintf("node %s announces the identity of node %s", n.Name, other))
			continue
		}
		if pin != nil {
			if err := pin(n.Name, a.Identity); err != nil {
				problems = append(problems, err.Error())
				continue
			}
		}
		claimed[a.Identity] = n.Name
		pub, _ := WireGuardPublic(a.Identity)
		out = append(out, Peer{Node: n.Name, Identity: a.Identity, PublicKey: pub, Endpoint: a.Endpoint, AllowedIPs: []string{a.PodCIDR}})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Node < out[j].Node })
	return out, problems
}

// TunnelConfig is the whole state of the node's tunnel.
type TunnelConfig struct {
	PrivateKey Key
	ListenPort int
	Peers      []Peer
}

// UAPI writes the configuration in WireGuard's cross-platform configuration
// protocol, which the userspace implementation reads (device.IpcSet). It
// replaces the peers, so a node that left is removed.
func (c TunnelConfig) UAPI() string {
	var b strings.Builder
	fmt.Fprintf(&b, "private_key=%s\nlisten_port=%d\nreplace_peers=true\n", hex.EncodeToString(c.PrivateKey[:]), c.ListenPort)
	for _, p := range c.Peers {
		fmt.Fprintf(&b, "public_key=%s\n", hex.EncodeToString(p.PublicKey[:]))
		if p.Endpoint != "" {
			fmt.Fprintf(&b, "endpoint=%s\n", p.Endpoint)
		}
		fmt.Fprintf(&b, "persistent_keepalive_interval=%d\nreplace_allowed_ips=true\n", KeepaliveSeconds)
		for _, a := range p.AllowedIPs {
			fmt.Fprintf(&b, "allowed_ip=%s\n", a)
		}
	}
	return b.String()
}

// Routes are the pod ranges reached through the tunnel.
func (c TunnelConfig) Routes() []*net.IPNet {
	var out []*net.IPNet
	for _, p := range c.Peers {
		for _, a := range p.AllowedIPs {
			if _, n, err := net.ParseCIDR(a); err == nil {
				out = append(out, n)
			}
		}
	}
	return out
}
