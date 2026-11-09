package netid

import (
	"fmt"
	"net"
	"sort"
	"strings"

	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/util/intstr"

	"github.com/kuberoot-dev/physis/pkg/identity"
	"github.com/kuberoot-dev/physis/pkg/kube"
)

// Endpoint is one address and port a service port leads to.
type Endpoint struct {
	IP   string
	Port int32
}

// ServicePort is one port of one Service as the node routes it: the virtual
// addresses and ports clients use, and the endpoints behind them now.
type ServicePort struct {
	Namespace, Name, PortName string
	Protocol                  corev1.Protocol
	ClusterIPs                []string
	Port                      int32
	NodePort                  int32
	Endpoints                 []Endpoint
	// Identities is set for an identity service: the endpoints are the
	// addresses these identities hold now, not the Service's EndpointSlices.
	Identities []identity.ID
}

// Key names the port for logs and rule comments.
func (s ServicePort) Key() string {
	k := s.Namespace + "/" + s.Name
	if s.PortName != "" {
		k += ":" + s.PortName
	}
	return k + "/" + strings.ToLower(string(s.Protocol))
}

// substrateLabels are what a Service's substrate selector matches: the
// Substrate's own labels and its spec, as substrate, physics, zone,
// jurisdiction and operator, so "zone=DE,physics=cpu" needs no labelling.
func substrateLabels(s *kube.Substrate) labels.Set {
	set := labels.Set{}
	for k, v := range s.Meta.Labels {
		set[k] = v
	}
	set["substrate"] = s.Meta.Name
	set["physics"] = s.Spec.Physics
	set["zone"] = s.Spec.Zone
	set["jurisdiction"] = s.Spec.Jurisdiction
	set["operator"] = s.Spec.Operator
	return set
}

// ServiceIdentities returns the identities a Service leads to, and whether
// it is an identity service at all. The identities are named directly, or
// are those the selected substrates hold now: when a substrate's agent moves
// to another node, or its key is rotated, the Service follows.
func ServiceIdentities(svc *corev1.Service, subs []*kube.Substrate) ([]identity.ID, bool, error) {
	named, sel := svc.Annotations[IdentityAnnotation], svc.Annotations[SubstratesAnnotation]
	if named == "" && sel == "" {
		return nil, false, nil
	}
	seen := map[identity.ID]bool{}
	var out []identity.ID
	add := func(id identity.ID) {
		if !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	for _, a := range strings.Split(named, ",") {
		if a = strings.TrimSpace(a); a == "" {
			continue
		}
		id, err := identity.Parse(a)
		if err != nil {
			return nil, true, err
		}
		add(id)
	}
	if sel != "" {
		s, err := labels.Parse(sel)
		if err != nil {
			return nil, true, fmt.Errorf("netid: substrate selector %q: %w", sel, err)
		}
		for _, sub := range subs {
			if !s.Matches(substrateLabels(sub)) {
				continue
			}
			if id, err := identity.FromHex(sub.Status.PublicKey); err == nil {
				add(id)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].String() < out[j].String() })
	return out, true, nil
}

func ipv4s(ips []string) []string {
	var out []string
	for _, s := range ips {
		if ip := net.ParseIP(s); ip != nil && ip.To4() != nil {
			out = append(out, ip.String())
		}
	}
	return out
}

func clusterIPs(svc *corev1.Service) []string {
	ips := svc.Spec.ClusterIPs
	if len(ips) == 0 && svc.Spec.ClusterIP != "" {
		ips = []string{svc.Spec.ClusterIP}
	}
	return ipv4s(ips)
}

func targetPort(tp intstr.IntOrString, port int32, proto corev1.Protocol, b Binding) (int32, bool) {
	switch {
	case tp.Type == intstr.String && tp.StrVal != "":
		p, ok := b.Ports[string(proto)+"/"+tp.StrVal]
		return p, ok
	case tp.IntVal != 0:
		return tp.IntVal, true
	default:
		return port, true
	}
}

// Services computes every routed service port, sorted. Problems are reported
// per Service and do not stop the others.
func Services(svcs []*corev1.Service, slices []*discoveryv1.EndpointSlice, bs []Binding, subs []*kube.Substrate) ([]ServicePort, []string) {
	bySvc := map[string][]*discoveryv1.EndpointSlice{}
	for _, s := range slices {
		if s.AddressType != discoveryv1.AddressTypeIPv4 {
			continue
		}
		name := s.Labels[discoveryv1.LabelServiceName]
		bySvc[s.Namespace+"/"+name] = append(bySvc[s.Namespace+"/"+name], s)
	}
	var out []ServicePort
	var problems []string
	for _, svc := range svcs {
		if svc.Spec.Type == corev1.ServiceTypeExternalName {
			continue
		}
		ips := clusterIPs(svc)
		ids, isID, err := ServiceIdentities(svc, subs)
		if err != nil {
			problems = append(problems, fmt.Sprintf("service %s/%s: %v", svc.Namespace, svc.Name, err))
			continue
		}
		if len(ips) == 0 {
			continue // headless, or IPv6 only
		}
		for _, p := range svc.Spec.Ports {
			proto := p.Protocol
			if proto == "" {
				proto = corev1.ProtocolTCP
			}
			sp := ServicePort{Namespace: svc.Namespace, Name: svc.Name, PortName: p.Name, Protocol: proto,
				ClusterIPs: ips, Port: p.Port}
			if svc.Spec.Type == corev1.ServiceTypeNodePort || svc.Spec.Type == corev1.ServiceTypeLoadBalancer {
				sp.NodePort = p.NodePort
			}
			if isID {
				sp.Identities = ids
				want := map[identity.ID]bool{}
				for _, id := range ids {
					want[id] = true
				}
				for _, b := range bs {
					if !b.Bound || !b.Ready || !want[b.Identity] {
						continue
					}
					if tp, ok := targetPort(p.TargetPort, p.Port, proto, b); ok {
						sp.Endpoints = append(sp.Endpoints, Endpoint{IP: b.IP, Port: tp})
					}
				}
			} else {
				sp.Endpoints = sliceEndpoints(bySvc[svc.Namespace+"/"+svc.Name], p.Name, proto)
			}
			sortEndpoints(sp.Endpoints)
			out = append(out, sp)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key() < out[j].Key() })
	return out, problems
}

func sliceEndpoints(slices []*discoveryv1.EndpointSlice, portName string, proto corev1.Protocol) []Endpoint {
	seen := map[Endpoint]bool{}
	var out []Endpoint
	for _, s := range slices {
		var port int32
		found := false
		for _, sp := range s.Ports {
			name := ""
			if sp.Name != nil {
				name = *sp.Name
			}
			pr := corev1.ProtocolTCP
			if sp.Protocol != nil {
				pr = *sp.Protocol
			}
			if name == portName && pr == proto && sp.Port != nil {
				port, found = *sp.Port, true
				break
			}
		}
		if !found {
			continue
		}
		for _, e := range s.Endpoints {
			if e.Conditions.Ready != nil && !*e.Conditions.Ready {
				continue
			}
			for _, a := range ipv4s(e.Addresses) {
				ep := Endpoint{IP: a, Port: port}
				if !seen[ep] {
					seen[ep] = true
					out = append(out, ep)
				}
			}
		}
	}
	return out
}

func sortEndpoints(eps []Endpoint) {
	sort.Slice(eps, func(i, j int) bool {
		if eps[i].IP != eps[j].IP {
			return lessIP(eps[i].IP, eps[j].IP)
		}
		return eps[i].Port < eps[j].Port
	})
}
