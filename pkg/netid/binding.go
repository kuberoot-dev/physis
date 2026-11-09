package netid

import (
	"fmt"
	"net"
	"sort"

	corev1 "k8s.io/api/core/v1"

	"github.com/kuberoot-dev/physis/pkg/identity"
)

// Annotations read on pods, ServiceAccounts and Services.
const (
	// IdentityAnnotation on a pod or ServiceAccount names the identity its
	// pods act as; on a Service, the identities it leads to (comma-separated).
	IdentityAnnotation = "physis.kuberoot.dev/identity"
	// ProofAnnotation is identity.SignWorkload for the pod's namespace and
	// ServiceAccount, made with the identity's key.
	ProofAnnotation = "physis.kuberoot.dev/identity-proof"
	// PolicyAnnotation is the identity's network policy, JSON (see Policy).
	PolicyAnnotation = "physis.kuberoot.dev/network-policy"
	// SubstratesAnnotation on a Service selects substrates; the Service leads
	// to the identities they hold now.
	SubstratesAnnotation = "physis.kuberoot.dev/substrates"
)

// Binding ties a pod's address to the identity the pod acts as. Pods
// without a proven identity get a Binding too, with Bound false: they are
// the anonymous peers of policies.
type Binding struct {
	IP        string      `json:"ip"`
	Namespace string      `json:"namespace"`
	Pod       string      `json:"pod"`
	Node      string      `json:"node"`
	Ready     bool        `json:"ready"`
	Bound     bool        `json:"bound"`
	Identity  identity.ID `json:"identity,omitzero"`
	// Policy is the raw policy annotation found next to the claim.
	Policy string `json:"policy,omitempty"`
	// Why is the reason a claim was not accepted, for diagnostics.
	Why string `json:"why,omitempty"`
	// HostVeth is the local interface of a pod on this node.
	HostVeth string `json:"hostVeth,omitempty"`
	// Ports are the pod's named container ports, for Services whose
	// targetPort is a name.
	Ports map[string]int32 `json:"-"`
}

func podReady(p *corev1.Pod) bool {
	for _, c := range p.Status.Conditions {
		if c.Type == corev1.PodReady {
			return c.Status == corev1.ConditionTrue
		}
	}
	return false
}

func namedPorts(p *corev1.Pod) map[string]int32 {
	m := map[string]int32{}
	for _, c := range p.Spec.Containers {
		for _, port := range c.Ports {
			if port.Name != "" {
				m[string(port.Protocol)+"/"+port.Name] = port.ContainerPort
			}
		}
	}
	return m
}

// claim reads a pod's identity claim: the pod's own annotations first, then
// its ServiceAccount's. The proof must be the identity's signature over the
// pod's namespace and ServiceAccount.
func claim(p *corev1.Pod, sas map[string]*corev1.ServiceAccount) (id identity.ID, policy string, why string, ok bool) {
	ann := p.Annotations
	sa := p.Spec.ServiceAccountName
	if sa == "" {
		sa = "default"
	}
	if ann[IdentityAnnotation] == "" {
		s := sas[p.Namespace+"/"+sa]
		if s == nil || s.Annotations[IdentityAnnotation] == "" {
			return id, "", "", false
		}
		ann = s.Annotations
	}
	id, err := identity.Parse(ann[IdentityAnnotation])
	if err != nil {
		return id, "", err.Error(), false
	}
	if err := identity.VerifyWorkload(id, p.Namespace, sa, ann[ProofAnnotation]); err != nil {
		return identity.ID{}, "", err.Error(), false
	}
	return id, ann[PolicyAnnotation], "", true
}

// NodeRanges maps node names to their assigned pod ranges.
func NodeRanges(nodes []*corev1.Node) map[string]*net.IPNet {
	out := map[string]*net.IPNet{}
	for _, n := range nodes {
		if _, c, err := net.ParseCIDR(n.Spec.PodCIDR); err == nil {
			out[n.Name] = c
		}
	}
	return out
}

// Bind computes the bindings of the cluster as one node sees them.
//
// Addresses of this node's pods come from the plugin's records, the node's
// own account of which interface each address is on; the API's podIPs are
// not trusted for them. Addresses of other nodes' pods come from their
// podIPs, and only when they lie inside the range the control plane assigned
// to the pod's node: that is the range the tunnel accepts from that node and
// no other, so a node that lies about its pods' addresses can at worst lie
// about its own range, never take over another's.
func Bind(self string, pods []*corev1.Pod, sas []*corev1.ServiceAccount, records []PodRecord, ranges map[string]*net.IPNet) []Binding {
	saIndex := map[string]*corev1.ServiceAccount{}
	for _, s := range sas {
		saIndex[s.Namespace+"/"+s.Name] = s
	}
	podIndex := map[string]*corev1.Pod{}
	for _, p := range pods {
		podIndex[p.Namespace+"/"+p.Name] = p
	}
	var out []Binding
	seen := map[string]bool{}
	add := func(b Binding, p *corev1.Pod) {
		if seen[b.IP] {
			return
		}
		seen[b.IP] = true
		if p != nil {
			b.Ready = podReady(p)
			b.Ports = namedPorts(p)
			if id, pol, why, ok := claim(p, saIndex); ok {
				b.Bound, b.Identity, b.Policy = true, id, pol
			} else {
				b.Why = why
			}
		}
		out = append(out, b)
	}
	own := ranges[self]
	for _, r := range records {
		p := podIndex[r.Namespace+"/"+r.Pod]
		if p != nil && r.PodUID != "" && string(p.UID) != r.PodUID {
			p = nil // a pod of the same name, created after this attachment
		}
		ip := net.ParseIP(r.IP)
		if ip == nil || (own != nil && !own.Contains(ip)) {
			continue
		}
		add(Binding{IP: ip.String(), Namespace: r.Namespace, Pod: r.Pod, Node: self, HostVeth: r.HostVeth}, p)
	}
	for _, p := range pods {
		if p.Spec.HostNetwork || p.Spec.NodeName == "" || p.Spec.NodeName == self {
			continue
		}
		if p.Status.Phase == corev1.PodSucceeded || p.Status.Phase == corev1.PodFailed {
			continue
		}
		rng := ranges[p.Spec.NodeName]
		for _, pip := range p.Status.PodIPs {
			ip := net.ParseIP(pip.IP)
			if ip == nil || rng == nil || !rng.Contains(ip) || (own != nil && own.Contains(ip)) {
				continue
			}
			add(Binding{IP: ip.String(), Namespace: p.Namespace, Pod: p.Name, Node: p.Spec.NodeName}, p)
		}
	}
	sort.Slice(out, func(i, j int) bool { return lessIP(out[i].IP, out[j].IP) })
	return out
}

func lessIP(a, b string) bool {
	x, okx := ip4(net.ParseIP(a))
	y, oky := ip4(net.ParseIP(b))
	if okx && oky {
		return x < y
	}
	return a < b
}

// Addresses groups the bound addresses by identity.
func Addresses(bs []Binding, readyOnly bool) map[identity.ID][]string {
	out := map[identity.ID][]string{}
	for _, b := range bs {
		if b.Bound && (b.Ready || !readyOnly) {
			out[b.Identity] = append(out[b.Identity], b.IP)
		}
	}
	return out
}

// String is a one-line description for logs.
func (b Binding) String() string {
	who := "anonymous"
	if b.Bound {
		who = b.Identity.String()
	}
	return fmt.Sprintf("%s %s/%s on %s: %s", b.IP, b.Namespace, b.Pod, b.Node, who)
}
