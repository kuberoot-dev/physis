package netid

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/json"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"sigs.k8s.io/yaml"

	v1 "github.com/kuberoot-dev/physis/api/v1alpha1"
	"github.com/kuberoot-dev/physis/pkg/identity"
	"github.com/kuberoot-dev/physis/pkg/kube"
)

// key is a deterministic key for tests: Ed25519 signatures are
// deterministic too, so the fixture's proofs and announcements are stable.
func key(name string) ed25519.PrivateKey {
	seed := sha256.Sum256([]byte("physis-netid-test/" + name))
	return ed25519.NewKeyFromSeed(seed[:])
}

func idOf(name string) identity.ID { return identity.Of(key(name)) }

var fixedTime = time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)

func node(name, cidr, ip string, announce func() string) *corev1.Node {
	n := &corev1.Node{
		TypeMeta:   metav1.TypeMeta{Kind: "Node", APIVersion: "v1"},
		ObjectMeta: metav1.ObjectMeta{Name: name, Annotations: map[string]string{}},
		Spec:       corev1.NodeSpec{PodCIDR: cidr},
		Status:     corev1.NodeStatus{Addresses: []corev1.NodeAddress{{Type: corev1.NodeInternalIP, Address: ip}}},
	}
	if announce != nil {
		n.Annotations[AnnouncementAnnotation] = announce()
	}
	return n
}

func announcement(t testing.TB, keyName, nodeName, endpoint, cidr string) func() string {
	return func() string {
		k := key(keyName)
		v, err := Announcement{Node: nodeName, Identity: identity.Of(k), Endpoint: endpoint, PodCIDR: cidr, Issued: fixedTime}.Sign(k)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
}

type podOpt func(*corev1.Pod)

func withClaim(keyName, sa string) podOpt {
	return func(p *corev1.Pod) {
		p.Annotations[IdentityAnnotation] = idOf(keyName).String()
		p.Annotations[ProofAnnotation] = identity.SignWorkload(key(keyName), p.Namespace, sa)
	}
}

func withPolicy(pol string) podOpt {
	return func(p *corev1.Pod) { p.Annotations[PolicyAnnotation] = pol }
}
func withSA(sa string) podOpt { return func(p *corev1.Pod) { p.Spec.ServiceAccountName = sa } }
func withPort(name string, port int32) podOpt {
	return func(p *corev1.Pod) {
		p.Spec.Containers[0].Ports = append(p.Spec.Containers[0].Ports, corev1.ContainerPort{Name: name, ContainerPort: port, Protocol: corev1.ProtocolTCP})
	}
}
func notReady() podOpt {
	return func(p *corev1.Pod) { p.Status.Conditions[0].Status = corev1.ConditionFalse }
}
func hostNetwork() podOpt {
	return func(p *corev1.Pod) { p.Spec.HostNetwork = true }
}

func pod(ns, name, nodeName, ip string, opts ...podOpt) *corev1.Pod {
	p := &corev1.Pod{
		TypeMeta:   metav1.TypeMeta{Kind: "Pod", APIVersion: "v1"},
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name, UID: types.UID("uid-" + name), Annotations: map[string]string{}},
		Spec:       corev1.PodSpec{NodeName: nodeName, ServiceAccountName: "default", Containers: []corev1.Container{{Name: "main", Image: "busybox"}}},
		Status: corev1.PodStatus{Phase: corev1.PodRunning, PodIP: ip, PodIPs: []corev1.PodIP{{IP: ip}},
			Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}},
	}
	for _, o := range opts {
		o(p)
	}
	return p
}

func record(p *corev1.Pod) PodRecord {
	cid := "c-" + p.Name
	return PodRecord{ContainerID: cid, IfName: "eth0", Netns: "/var/run/netns/" + cid, IP: p.Status.PodIP,
		HostVeth: HostVethName(cid, "eth0"), Namespace: p.Namespace, Pod: p.Name, PodUID: string(p.UID), Created: fixedTime}
}

func serviceAccount(ns, name string, annotations map[string]string) *corev1.ServiceAccount {
	return &corev1.ServiceAccount{TypeMeta: metav1.TypeMeta{Kind: "ServiceAccount", APIVersion: "v1"},
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name, Annotations: annotations}}
}

func service(ns, name, clusterIP string, typ corev1.ServiceType, annotations map[string]string, ports ...corev1.ServicePort) *corev1.Service {
	return &corev1.Service{TypeMeta: metav1.TypeMeta{Kind: "Service", APIVersion: "v1"},
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name, Annotations: annotations},
		Spec:       corev1.ServiceSpec{Type: typ, ClusterIP: clusterIP, ClusterIPs: []string{clusterIP}, Ports: ports}}
}

func ptr[T any](v T) *T { return &v }

func slice(ns, svc string, portName string, port int32, proto corev1.Protocol, eps map[string]bool) *discoveryv1.EndpointSlice {
	s := &discoveryv1.EndpointSlice{TypeMeta: metav1.TypeMeta{Kind: "EndpointSlice", APIVersion: "discovery.k8s.io/v1"},
		ObjectMeta:  metav1.ObjectMeta{Namespace: ns, Name: svc + "-abcde", Labels: map[string]string{discoveryv1.LabelServiceName: svc}},
		AddressType: discoveryv1.AddressTypeIPv4,
		Ports:       []discoveryv1.EndpointPort{{Name: ptr(portName), Port: ptr(port), Protocol: ptr(proto)}}}
	for _, ip := range sortedKeys(eps) {
		s.Endpoints = append(s.Endpoints, discoveryv1.Endpoint{Addresses: []string{ip}, Conditions: discoveryv1.EndpointConditions{Ready: ptr(eps[ip])}})
	}
	return s
}

func sortedKeys(m map[string]bool) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	for i := range out {
		for j := i + 1; j < len(out); j++ {
			if lessIP(out[j], out[i]) {
				out[i], out[j] = out[j], out[i]
			}
		}
	}
	return out
}

func substrate(name, physics, zone, jur, keyName string) *kube.Substrate {
	return &kube.Substrate{Meta: metav1.ObjectMeta{Name: name},
		Spec:   v1.SubstrateSpec{Physics: physics, Zone: zone, Operator: "op-" + name, Jurisdiction: jur, Slots: 1},
		Status: v1.SubstrateStatus{PublicKey: idOf(keyName).Hex()}}
}

// fixture is the cluster of the golden test, as node-a sees it.
//
//	node-a 10.244.1.0/24: web-0 (identity web, policy EU only), anon (no identity)
//	node-b 10.244.2.0/24: client-eu (identity via its ServiceAccount), client-uk,
//	                      forged (copies web's claim, runs as another account),
//	                      liar (reports an address in node-a's range)
//	node-c 10.244.3.0/24: announces node-b's range, so it gets no tunnel
func fixture(t testing.TB) []any {
	const ns = "demo"
	web := pod(ns, "web-0", "node-a", "10.244.1.2", withSA("web"), withClaim("web", "web"), withPolicy(`{"jurisdictions":["EU"]}`), withPort("http", 8080))
	anon := pod(ns, "anon", "node-a", "10.244.1.3")
	clientEU := pod(ns, "client-eu", "node-b", "10.244.2.2", withSA("client"))
	clientUK := pod(ns, "client-uk", "node-b", "10.244.2.3", withClaim("client-uk", "default"))
	forged := pod(ns, "forged", "node-b", "10.244.2.4", withClaim("web", "web"))
	liar := pod(ns, "liar", "node-b", "10.244.1.9", withClaim("client-uk", "default"))
	host := pod("kube-system", "host-thing", "node-b", "10.0.0.12", hostNetwork())
	waiting := pod(ns, "web-1", "node-b", "10.244.2.5", withSA("web"), withClaim("web", "web"), withPolicy(`{"jurisdictions":["EU"]}`), withPort("http", 8080), notReady())

	objs := []any{
		map[string]any{"kind": "NodeNetwork", "node": "node-a", "identity": idOf("node-a").String(), "clusterCIDR": "10.244.0.0/16"},
		node("node-a", "10.244.1.0/24", "10.0.0.11", announcement(t, "node-a", "node-a", "10.0.0.11:51820", "10.244.1.0/24")),
		node("node-b", "10.244.2.0/24", "10.0.0.12", announcement(t, "node-b", "node-b", "10.0.0.12:51820", "10.244.2.0/24")),
		node("node-c", "10.244.3.0/24", "10.0.0.13", announcement(t, "node-c", "node-c", "10.0.0.13:51820", "10.244.2.0/24")),
		web, anon, clientEU, clientUK, forged, liar, host, waiting,
		record(web), record(anon),
		serviceAccount(ns, "client", map[string]string{IdentityAnnotation: idOf("client-eu").String(), ProofAnnotation: identity.SignWorkload(key("client-eu"), ns, "client")}),
		service(ns, "web", "10.96.0.20", corev1.ServiceTypeClusterIP, nil, corev1.ServicePort{Name: "http", Port: 80, TargetPort: intstr.FromInt32(8080), Protocol: corev1.ProtocolTCP}),
		slice(ns, "web", "http", 8080, corev1.ProtocolTCP, map[string]bool{"10.244.1.2": true, "10.244.2.9": false}),
		service(ns, "web-id", "10.96.0.21", corev1.ServiceTypeNodePort, map[string]string{IdentityAnnotation: idOf("web").String()},
			corev1.ServicePort{Name: "http", Port: 80, TargetPort: intstr.FromString("http"), NodePort: 30080, Protocol: corev1.ProtocolTCP}),
		service(ns, "eu-cpu", "10.96.0.22", corev1.ServiceTypeClusterIP, map[string]string{SubstratesAnnotation: "jurisdiction=EU,physics=cpu"},
			corev1.ServicePort{Port: 9000, Protocol: corev1.ProtocolTCP}),
		service(ns, "empty", "10.96.0.23", corev1.ServiceTypeNodePort, nil, corev1.ServicePort{Name: "x", Port: 81, NodePort: 30081, Protocol: corev1.ProtocolTCP}),
		service(ns, "headless", "None", corev1.ServiceTypeClusterIP, nil, corev1.ServicePort{Port: 80}),
		service("kube-system", "kube-dns", "10.96.0.10", corev1.ServiceTypeClusterIP, nil, corev1.ServicePort{Name: "dns", Port: 53, Protocol: corev1.ProtocolUDP}),
		slice("kube-system", "kube-dns", "dns", 53, corev1.ProtocolUDP, map[string]bool{"10.244.1.3": true}),
		substrate("web-eu", "cpu", "DE", "EU", "web"),
		substrate("client-eu", "cpu", "FR", "EU", "client-eu"),
		substrate("client-uk", "cpu", "GB", "UK", "client-uk"),
		map[string]any{"kind": "Link", "metadata": map[string]any{"name": "de-fr"}, "spec": map[string]any{"from": "DE", "to": "FR", "jPerByte": 4.77e-06, "pathJurisdictions": []string{"EU"}, "source": "test"}},
		map[string]any{"kind": "Link", "metadata": map[string]any{"name": "de-gb"}, "spec": map[string]any{"from": "DE", "to": "GB", "jPerByte": 4.77e-06, "pathJurisdictions": []string{"EU", "UK"}, "source": "test"}},
	}
	return objs
}

// fixtureYAML writes the objects as YAML documents, the way LoadState reads
// a cluster dump.
func fixtureYAML(t testing.TB, objs []any) string {
	var docs []string
	for _, o := range objs {
		var m map[string]any
		switch v := o.(type) {
		case PodRecord:
			b, _ := json.Marshal(v)
			_ = json.Unmarshal(b, &m)
			m["kind"] = "PodRecord"
		case *kube.Substrate:
			b, _ := json.Marshal(v)
			_ = json.Unmarshal(b, &m)
			m["kind"], m["apiVersion"] = "Substrate", v1.Group+"/"+v1.Version
		default:
			b, err := json.Marshal(v)
			if err != nil {
				t.Fatal(err)
			}
			_ = json.Unmarshal(b, &m)
		}
		dropEmpty(m)
		y, err := yaml.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		docs = append(docs, string(y))
	}
	return strings.Join(docs, "---\n")
}

// dropEmpty removes the null and empty values encoding/json leaves in API
// objects (creationTimestamp: null, resources: {}), to keep the fixture
// readable.
func dropEmpty(m map[string]any) {
	for k, v := range m {
		switch x := v.(type) {
		case nil:
			delete(m, k)
		case map[string]any:
			dropEmpty(x)
			if len(x) == 0 {
				delete(m, k)
			}
		case []any:
			for _, e := range x {
				if em, ok := e.(map[string]any); ok {
					dropEmpty(em)
				}
			}
		}
	}
}
