package netid

import (
	"fmt"
	"net"

	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"

	"github.com/kuberoot-dev/physis/pkg/identity"
	"github.com/kuberoot-dev/physis/pkg/kube"
	"github.com/kuberoot-dev/physis/pkg/plan"
)

// State is what one node reads to decide its network: the API objects and
// the plugin's records of its own pods.
type State struct {
	Node        string
	Identity    identity.ID
	ClusterCIDR *net.IPNet

	Nodes           []*corev1.Node
	Pods            []*corev1.Pod
	ServiceAccounts []*corev1.ServiceAccount
	Services        []*corev1.Service
	EndpointSlices  []*discoveryv1.EndpointSlice
	Substrates      []*kube.Substrate
	Links           []plan.Link
	Records         []PodRecord
}

// Desired is what the node should enforce.
type Desired struct {
	Bindings []Binding
	Services []ServicePort
	Subjects []Subject
	Peers    []Peer
	Rules    string
	Problems []string
}

// Compute decides the node's network from its state. It does no I/O except
// through pin, so the whole decision, from objects to the nftables script
// and the tunnel's peers, is tested without a kernel.
func Compute(s State, pin func(node string, id identity.ID) error) Desired {
	var d Desired
	ranges := NodeRanges(s.Nodes)
	d.Bindings = Bind(s.Node, s.Pods, s.ServiceAccounts, s.Records, ranges)
	for _, b := range d.Bindings {
		if b.Why != "" {
			d.Problems = append(d.Problems, fmt.Sprintf("pod %s/%s: identity claim refused: %s", b.Namespace, b.Pod, b.Why))
		}
	}
	var recs []identity.Record
	for _, sub := range s.Substrates {
		if r, ok := identity.RecordOf(sub.Meta.Name, sub.Spec, sub.Status); ok {
			recs = append(recs, r)
		}
	}
	d.Subjects = Compile(d.Bindings, Records(recs), s.Links)
	var problems []string
	d.Services, problems = Services(s.Services, s.EndpointSlices, d.Bindings, s.Substrates)
	d.Problems = append(d.Problems, problems...)
	peers, problems := Peers(s.Node, s.Nodes, pin)
	d.Problems = append(d.Problems, problems...)
	for _, p := range peers {
		if p.Identity == s.Identity {
			d.Problems = append(d.Problems, fmt.Sprintf("node %s announces this node's identity", p.Node))
			continue
		}
		d.Peers = append(d.Peers, p)
	}
	var local []Binding
	for _, b := range d.Bindings {
		if b.Node == s.Node {
			local = append(local, b)
		}
	}
	d.Rules = Ruleset{ClusterCIDR: s.ClusterCIDR, LocalPods: local, Bindings: d.Bindings, Services: d.Services, Subjects: d.Subjects}.Render()
	return d
}
