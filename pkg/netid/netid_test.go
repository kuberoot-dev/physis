package netid

import (
	"crypto/ecdh"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	corev1 "k8s.io/api/core/v1"

	"github.com/kuberoot-dev/physis/pkg/identity"
	"github.com/kuberoot-dev/physis/pkg/kube"
	"github.com/kuberoot-dev/physis/pkg/plan"
)

func cidr(t testing.TB, s string) *net.IPNet {
	t.Helper()
	_, n, err := net.ParseCIDR(s)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func pubOf(t testing.TB, priv ed25519.PrivateKey) Key {
	t.Helper()
	k, sig := identity.PublishBoxKey(priv)
	pub, err := WireGuardPublic(identity.Of(priv), k, sig)
	if err != nil {
		t.Fatal(err)
	}
	return pub
}

func TestWireGuardKeyIsTheBoxKey(t *testing.T) {
	for i := 0; i < 20; i++ {
		_, priv, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		wgPriv := WireGuardPrivate(priv)
		k, err := ecdh.X25519().NewPrivateKey(wgPriv[:])
		if err != nil {
			t.Fatal(err)
		}
		if string(k.PublicKey().Bytes()) != string(identity.BoxKeyOf(priv).PublicKey().Bytes()) {
			t.Fatal("clamping changed the public key")
		}
		if pub := pubOf(t, priv); string(k.PublicKey().Bytes()) != string(pub[:]) {
			t.Fatalf("published key differs from the private key's")
		}
	}
	// Two nodes agree on a secret from each other's published keys.
	a, b := key("a"), key("b")
	pa, pb := pubOf(t, a), pubOf(t, b)
	ska, skb := WireGuardPrivate(a), WireGuardPrivate(b)
	x, _ := ecdh.X25519().NewPrivateKey(ska[:])
	y, _ := ecdh.X25519().NewPrivateKey(skb[:])
	xp, _ := ecdh.X25519().NewPublicKey(pb[:])
	yp, _ := ecdh.X25519().NewPublicKey(pa[:])
	s1, _ := x.ECDH(xp)
	s2, _ := y.ECDH(yp)
	if string(s1) != string(s2) {
		t.Fatal("no shared secret")
	}
}

func TestWireGuardKeyMustBeSignedByTheIdentity(t *testing.T) {
	k, sig := identity.PublishBoxKey(key("intruder"))
	if _, err := WireGuardPublic(idOf("node-b"), k, sig); !errors.Is(err, identity.ErrNoBoxKey) {
		t.Errorf("another identity's box key accepted: %v", err)
	}
	own, ownSig := identity.PublishBoxKey(key("node-b"))
	if _, err := WireGuardPublic(idOf("node-b"), k, ownSig); err == nil {
		t.Error("a box key with the signature of another accepted")
	}
	if _, err := WireGuardPublic(idOf("node-b"), own, ownSig); err != nil {
		t.Error(err)
	}
}

func TestPoolAllocates(t *testing.T) {
	p := &Pool{Dir: t.TempDir(), Subnet: cidr(t, "10.244.1.0/29")}
	var got []string
	for i := 0; i < 5; i++ {
		ip, err := p.Allocate(fmt.Sprintf("c%d:eth0", i))
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, ip.String())
	}
	if want := "10.244.1.2 10.244.1.3 10.244.1.4 10.244.1.5 10.244.1.6"; strings.Join(got, " ") != want {
		t.Errorf("got %v, want %s (no network, node or broadcast address)", got, want)
	}
	again, _ := p.Allocate("c2:eth0")
	if again.String() != "10.244.1.4" {
		t.Errorf("a second ADD gave %v, want the same address", again)
	}
	if _, err := p.Allocate("c9:eth0"); !errors.Is(err, ErrExhausted) {
		t.Errorf("full range: %v", err)
	}
	if err := p.Release("c1:eth0"); err != nil {
		t.Fatal(err)
	}
	if err := p.Release("c1:eth0"); err != nil {
		t.Errorf("a second DEL failed: %v", err)
	}
	ip, err := p.Allocate("c10:eth0")
	if err != nil || ip.String() != "10.244.1.3" {
		t.Errorf("after release: %v %v", ip, err)
	}
	if NodeAddress(p.Subnet).String() != "10.244.1.1" {
		t.Errorf("node address %v", NodeAddress(p.Subnet))
	}
}

func TestPoolDoesNotReuseAtOnce(t *testing.T) {
	p := &Pool{Dir: t.TempDir(), Subnet: cidr(t, "10.244.1.0/24")}
	a, _ := p.Allocate("a:eth0")
	if err := p.Release("a:eth0"); err != nil {
		t.Fatal(err)
	}
	b, _ := p.Allocate("b:eth0")
	if a.Equal(b) {
		t.Errorf("address %v reused at once", a)
	}
}

func TestPoolConcurrent(t *testing.T) {
	p := &Pool{Dir: t.TempDir(), Subnet: cidr(t, "10.244.1.0/26")}
	var mu sync.Mutex
	seen := map[string]string{}
	var wg sync.WaitGroup
	for i := 0; i < 40; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			q := &Pool{Dir: p.Dir, Subnet: p.Subnet} // as another plugin process
			ip, err := q.Allocate(fmt.Sprintf("c%d:eth0", i))
			if err != nil {
				t.Error(err)
				return
			}
			mu.Lock()
			defer mu.Unlock()
			if o, dup := seen[ip.String()]; dup {
				t.Errorf("%v given to %s and c%d", ip, o, i)
			}
			seen[ip.String()] = fmt.Sprintf("c%d", i)
		}(i)
	}
	wg.Wait()
}

func TestPoolRetain(t *testing.T) {
	p := &Pool{Dir: t.TempDir(), Subnet: cidr(t, "10.244.1.0/24")}
	for _, o := range []string{"a:eth0", "b:eth0", "c:eth0"} {
		if _, err := p.Allocate(o); err != nil {
			t.Fatal(err)
		}
	}
	gone, err := p.Retain(map[string]bool{"b:eth0": true})
	if err != nil || strings.Join(gone, ",") != "a:eth0,c:eth0" {
		t.Errorf("released %v %v", gone, err)
	}
	owners, _ := p.Owners()
	if len(owners) != 1 || owners["b:eth0"] == nil {
		t.Errorf("left %v", owners)
	}
}

func TestPoolRejects(t *testing.T) {
	for _, s := range []string{"fd00::/64", "10.0.0.0/31", "10.0.0.0/7"} {
		p := &Pool{Dir: t.TempDir(), Subnet: cidr(t, s)}
		if _, err := p.Allocate("a:eth0"); err == nil {
			t.Errorf("%s accepted", s)
		}
	}
	p := &Pool{Dir: t.TempDir(), Subnet: cidr(t, "10.0.0.0/24")}
	for _, o := range []string{"", "../x", "a\nb"} {
		if _, err := p.Allocate(o); err == nil {
			t.Errorf("owner %q accepted", o)
		}
	}
}

func conf(version, typ, subnet string, extra string) []byte {
	return []byte(fmt.Sprintf(`{"cniVersion":%q,"name":"physis","type":%q,"subnet":%q%s}`, version, typ, subnet, extra))
}

func TestParseConf(t *testing.T) {
	c, subnet, err := ParseConf(conf("1.1.0", PluginType, "10.244.1.0/24", ""))
	if err != nil {
		t.Fatal(err)
	}
	if subnet.String() != "10.244.1.0/24" || c.MTU != DefaultMTU || c.DataDir != DefaultDataDir {
		t.Errorf("defaults: %+v %v", c, subnet)
	}
	c, _, err = ParseConf(conf("1.0.0", PluginType, "10.244.1.0/24", `,"mtu":1380,"dataDir":"/tmp/x"`))
	if err != nil || c.MTU != 1380 || c.DataDir != "/tmp/x" {
		t.Errorf("explicit: %+v %v", c, err)
	}
	for name, b := range map[string][]byte{
		"old version":   conf("0.4.0", PluginType, "10.244.1.0/24", ""),
		"other type":    conf("1.1.0", "bridge", "10.244.1.0/24", ""),
		"no subnet":     conf("1.1.0", PluginType, "", ""),
		"ipv6":          conf("1.1.0", PluginType, "fd00::/64", ""),
		"relative dir":  conf("1.1.0", PluginType, "10.244.1.0/24", `,"dataDir":"x"`),
		"mtu too small": conf("1.1.0", PluginType, "10.244.1.0/24", `,"mtu":100`),
		"not json":      []byte("{"),
	} {
		if _, _, err := ParseConf(b); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestNetworkListIsReadByThePlugin(t *testing.T) {
	var list struct {
		CNIVersion string            `json:"cniVersion"`
		Name       string            `json:"name"`
		Plugins    []json.RawMessage `json:"plugins"`
	}
	if err := json.Unmarshal(NetworkList(cidr(t, "10.244.7.0/24"), "/var/lib/physis-net", 1420), &list); err != nil {
		t.Fatal(err)
	}
	// The runtime gives every plugin the list's version and name.
	var m map[string]any
	_ = json.Unmarshal(list.Plugins[0], &m)
	m["cniVersion"], m["name"] = list.CNIVersion, list.Name
	b, _ := json.Marshal(m)
	c, subnet, err := ParseConf(b)
	if err != nil || subnet.String() != "10.244.7.0/24" || c.MTU != 1420 {
		t.Errorf("%v %v %v", c, subnet, err)
	}
}

func TestRecords(t *testing.T) {
	dir := t.TempDir()
	r := PodRecord{ContainerID: "abc", IfName: "eth0", IP: "10.244.1.5", HostVeth: HostVethName("abc", "eth0"), Namespace: "n", Pod: "p", PodUID: "u", Created: fixedTime}
	if err := WriteRecord(dir, r); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "pods", "junk.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := ReadRecord(dir, "abc", "eth0")
	if err != nil || got != r {
		t.Errorf("read %+v %v", got, err)
	}
	all, err := ReadRecords(dir)
	if err != nil || len(all) != 1 {
		t.Errorf("all %v %v", all, err)
	}
	if err := RemoveRecord(dir, "abc", "eth0"); err != nil {
		t.Fatal(err)
	}
	if err := RemoveRecord(dir, "abc", "eth0"); err != nil {
		t.Errorf("second remove: %v", err)
	}
	if n := HostVethName("0123456789abcdef0123456789abcdef", "eth0"); len(n) > 15 || !strings.HasPrefix(n, HostVethPrefix) {
		t.Errorf("veth name %q", n)
	}
	if HostVethName("a", "eth0") == HostVethName("a", "eth1") {
		t.Error("two interfaces of one container share a veth name")
	}
}

func TestAnnouncement(t *testing.T) {
	k := key("node-b")
	a := Announcement{Node: "node-b", Identity: identity.Of(k), Endpoint: "10.0.0.12:51820", PodCIDR: "10.244.2.0/24", Issued: fixedTime}
	v, err := a.Sign(k)
	if err != nil {
		t.Fatal(err)
	}
	got, pub, err := ParseAnnouncement(v, "node-b", "10.244.2.0/24")
	if err != nil || got.Identity != a.Identity || got.Endpoint != a.Endpoint || pub != pubOf(t, k) {
		t.Fatalf("%+v %v", got, err)
	}
	if _, err := (Announcement{Node: "node-b", Identity: idOf("other")}).Sign(k); err == nil {
		t.Error("signed an announcement of another identity")
	}
	// Tampering: change the body and keep the signature.
	var s Signed
	_ = json.Unmarshal([]byte(v), &s)
	body, _ := base64.StdEncoding.DecodeString(s.Body)
	forged := strings.Replace(string(body), "10.0.0.12", "10.6.6.6", 1)
	s.Body = base64.StdEncoding.EncodeToString([]byte(forged))
	tampered, _ := json.Marshal(s)
	if _, _, err := ParseAnnouncement(string(tampered), "node-b", "10.244.2.0/24"); !errors.Is(err, identity.ErrNotProven) {
		t.Errorf("tampered endpoint: %v", err)
	}
	// Another key signs a body that names node-b's identity.
	s.Body = base64.StdEncoding.EncodeToString(body)
	s.Signature = base64.StdEncoding.EncodeToString(identity.SignNode(key("intruder"), body))
	other, _ := json.Marshal(s)
	if _, _, err := ParseAnnouncement(string(other), "node-b", "10.244.2.0/24"); !errors.Is(err, identity.ErrNotProven) {
		t.Errorf("signature of another key: %v", err)
	}
	// A receipt-style signature of the same bytes is not an announcement.
	s.Signature = base64.StdEncoding.EncodeToString(ed25519.Sign(k, body))
	plain, _ := json.Marshal(s)
	if _, _, err := ParseAnnouncement(string(plain), "node-b", "10.244.2.0/24"); err == nil {
		t.Error("a signature without the announcement's purpose was accepted")
	}
	if _, _, err := ParseAnnouncement(v, "node-a", "10.244.2.0/24"); err == nil {
		t.Error("announcement copied onto another node was accepted")
	}
	if _, _, err := ParseAnnouncement(v, "node-b", "10.244.9.0/24"); err == nil {
		t.Error("announcement of a range the control plane did not assign was accepted")
	}
	for _, ep := range []string{"node-b:51820", "10.0.0.12", "10.0.0.12:0"} {
		a2 := a
		a2.Endpoint = ep
		v2, _ := a2.Sign(k)
		if _, _, err := ParseAnnouncement(v2, "node-b", "10.244.2.0/24"); err == nil {
			t.Errorf("endpoint %q accepted", ep)
		}
	}
	// A body with another identity's box key, signed as node-b: the box key
	// signature does not verify.
	ik, isig := identity.PublishBoxKey(key("intruder"))
	a3 := a
	a3.BoxKey, a3.BoxKeySignature = ik, isig
	v3, _ := a3.Sign(k)
	if _, _, err := ParseAnnouncement(v3, "node-b", "10.244.2.0/24"); !errors.Is(err, identity.ErrNoBoxKey) {
		t.Errorf("an announcement with a box key the identity did not sign: %v", err)
	}
	if _, _, err := ParseAnnouncement("not json", "node-b", "10.244.2.0/24"); err == nil {
		t.Error("garbage accepted")
	}
}

func TestPins(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pins")
	p := &Pins{Path: path}
	if err := p.Check("node-b", idOf("node-b")); err != nil {
		t.Fatal(err)
	}
	if err := p.Check("node-b", idOf("node-b")); err != nil {
		t.Errorf("same identity again: %v", err)
	}
	if err := p.Check("node-b", idOf("intruder")); err == nil {
		t.Error("a new identity for a pinned node was accepted")
	}
	q := &Pins{Path: path} // after a restart
	if err := q.Check("node-b", idOf("intruder")); err == nil {
		t.Error("the pin did not survive a restart")
	}
	if err := q.Check("node-c", idOf("node-c")); err != nil {
		t.Error(err)
	}
}

func TestPeersRefuseBadAnnouncements(t *testing.T) {
	nodes := []*corev1.Node{
		node("node-a", "10.244.1.0/24", "10.0.0.11", announcement(t, "node-a", "node-a", "10.0.0.11:51820", "10.244.1.0/24")),
		node("node-b", "10.244.2.0/24", "10.0.0.12", announcement(t, "node-b", "node-b", "10.0.0.12:51820", "10.244.2.0/24")),
		node("node-c", "10.244.3.0/24", "10.0.0.13", nil),
		// node-d copies node-b's identity with its own announcement: it
		// cannot sign as node-b, so it copies node-b's annotation.
		node("node-d", "10.244.4.0/24", "10.0.0.14", announcement(t, "node-b", "node-b", "10.0.0.12:51820", "10.244.2.0/24")),
		node("node-e", "10.244.5.0/24", "10.0.0.15", announcement(t, "node-b", "node-e", "10.0.0.15:51820", "10.244.5.0/24")),
	}
	pins := &Pins{}
	peers, problems := Peers("node-a", nodes, pins.Check)
	if len(peers) != 1 || peers[0].Node != "node-b" || peers[0].AllowedIPs[0] != "10.244.2.0/24" {
		t.Errorf("peers %+v", peers)
	}
	if len(problems) != 3 {
		t.Errorf("problems %v", problems)
	}
	// node-e signs with node-b's key (a stolen key, or one operator for both):
	// one identity cannot hold two ranges.
	found := false
	for _, p := range problems {
		found = found || strings.Contains(p, "announces the identity of node")
	}
	if !found {
		t.Errorf("a second node with the same identity was not reported: %v", problems)
	}
}

func TestUAPI(t *testing.T) {
	c := TunnelConfig{PrivateKey: Key{1}, ListenPort: 51820, Peers: []Peer{{Node: "b", PublicKey: Key{2}, Endpoint: "10.0.0.12:51820", AllowedIPs: []string{"10.244.2.0/24"}}}}
	want := "private_key=0100000000000000000000000000000000000000000000000000000000000000\nlisten_port=51820\nreplace_peers=true\n" +
		"public_key=0200000000000000000000000000000000000000000000000000000000000000\nendpoint=10.0.0.12:51820\npersistent_keepalive_interval=25\nreplace_allowed_ips=true\nallowed_ip=10.244.2.0/24\n"
	if got := c.UAPI(); got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
	if r := c.Routes(); len(r) != 1 || r[0].String() != "10.244.2.0/24" {
		t.Errorf("routes %v", r)
	}
}

func state(t *testing.T) State {
	s, err := LoadState([]byte(fixtureYAML(t, fixture(t))))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func findBinding(bs []Binding, ns, pod string) (Binding, bool) {
	for _, b := range bs {
		if b.Namespace == ns && b.Pod == pod {
			return b, true
		}
	}
	return Binding{}, false
}

func TestBindingClaims(t *testing.T) {
	s := state(t)
	bs := Bind(s.Node, s.Pods, s.ServiceAccounts, s.Records, NodeRanges(s.Nodes))
	cases := map[string]struct {
		bound bool
		id    string
	}{
		"web-0":     {true, "web"},       // the pod's own annotation
		"client-eu": {true, "client-eu"}, // its ServiceAccount's
		"client-uk": {true, "client-uk"},
		"anon":      {false, ""},
		"forged":    {false, ""}, // web's proof, made for another ServiceAccount
	}
	for pod, c := range cases {
		b, ok := findBinding(bs, "demo", pod)
		if !ok {
			t.Errorf("%s: no binding", pod)
			continue
		}
		if b.Bound != c.bound || (c.bound && b.Identity != idOf(c.id)) {
			t.Errorf("%s: %s", pod, b)
		}
	}
	if _, ok := findBinding(bs, "demo", "liar"); ok {
		t.Error("a pod of node-b reporting an address of node-a's range was bound")
	}
	if _, ok := findBinding(bs, "kube-system", "host-thing"); ok {
		t.Error("a host-network pod was bound")
	}
}

func TestBindingTrustsLocalRecords(t *testing.T) {
	s := state(t)
	// The API says web-0 has another address; the node's record wins.
	for _, p := range s.Pods {
		if p.Name == "web-0" {
			p.Status.PodIPs = []corev1.PodIP{{IP: "10.244.1.77"}}
		}
	}
	bs := Bind(s.Node, s.Pods, s.ServiceAccounts, s.Records, NodeRanges(s.Nodes))
	b, _ := findBinding(bs, "demo", "web-0")
	if b.IP != "10.244.1.2" || !b.Bound {
		t.Errorf("web-0: %s", b)
	}
	// A record of an earlier pod of the same name is anonymous.
	for _, p := range s.Pods {
		if p.Name == "web-0" {
			p.UID = "a-new-pod"
		}
	}
	bs = Bind(s.Node, s.Pods, s.ServiceAccounts, s.Records, NodeRanges(s.Nodes))
	if b, _ := findBinding(bs, "demo", "web-0"); b.Bound {
		t.Errorf("an attachment of an earlier pod took the new pod's identity: %s", b)
	}
}

func TestBindingRejectsMalformedClaims(t *testing.T) {
	ns := "demo"
	p1 := pod(ns, "bad-address", "node-b", "10.244.2.10")
	p1.Annotations[IdentityAnnotation] = "physis:not-an-address"
	p2 := pod(ns, "bad-proof", "node-b", "10.244.2.11")
	p2.Annotations[IdentityAnnotation] = idOf("web").String()
	p2.Annotations[ProofAnnotation] = "!!"
	p3 := pod("other-ns", "wrong-namespace", "node-b", "10.244.2.12")
	p3.Annotations[IdentityAnnotation] = idOf("web").String()
	p3.Annotations[ProofAnnotation] = identity.SignWorkload(key("web"), "demo", "default")
	ranges := map[string]*net.IPNet{"node-a": cidr(t, "10.244.1.0/24"), "node-b": cidr(t, "10.244.2.0/24")}
	for _, b := range Bind("node-a", []*corev1.Pod{p1, p2, p3}, nil, nil, ranges) {
		if b.Bound || b.Why == "" {
			t.Errorf("%s accepted (%q)", b, b.Why)
		}
	}
}

func TestPolicyDecide(t *testing.T) {
	recs := Records([]identity.Record{
		{ID: idOf("web"), Substrate: "web-eu", Zone: "DE", Jurisdiction: "EU"},
		{ID: idOf("client-eu"), Substrate: "client-eu", Zone: "FR", Jurisdiction: "EU"},
		{ID: idOf("pl"), Substrate: "pl", Zone: "PL", Jurisdiction: "EU"},
		{ID: idOf("client-uk"), Substrate: "client-uk", Zone: "GB", Jurisdiction: "UK"},
		{ID: idOf("twice"), Substrate: "t1", Zone: "DE", Jurisdiction: "EU"},
		{ID: idOf("twice"), Substrate: "t2", Zone: "DE", Jurisdiction: "EU"},
	})
	links := []plan.Link{{Name: "de-fr", From: "DE", To: "FR", Jurisdictions: []string{"EU"}}, {Name: "de-pl", From: "DE", To: "PL", Jurisdictions: []string{"EU", "UK"}}}
	web := idOf("web")
	decide := func(p Policy, peer string) error {
		self, sok := recs[web]
		r, ok := recs[idOf(peer)]
		return p.Decide(web, idOf(peer), self, sok, r, ok, links)
	}
	eu := Policy{Jurisdictions: []string{"EU"}}
	for peer, want := range map[string]bool{
		"client-eu": true,  // FR, path through EU
		"client-uk": false, // UK
		"pl":        false, // EU, but the path crosses UK
		"stranger":  false, // no substrate holds it
		"twice":     false, // two substrates claim it
		"web":       true,  // itself
	} {
		if err := decide(eu, peer); (err == nil) != want {
			t.Errorf("EU policy, peer %s: %v", peer, err)
		}
	}
	if err := decide(Policy{Deny: []identity.ID{idOf("client-eu")}}, "client-eu"); err == nil {
		t.Error("denied identity admitted")
	}
	if err := decide(Policy{Allow: []identity.ID{idOf("client-uk")}}, "client-eu"); err == nil {
		t.Error("identity outside the allow list admitted")
	}
	if err := decide(Policy{Allow: []identity.ID{idOf("client-uk")}}, "client-uk"); err != nil {
		t.Error(err)
	}
	if err := decide(Policy{}, "stranger"); err != nil {
		t.Errorf("an empty policy refused: %v", err)
	}
	// A subject no substrate holds cannot use a jurisdiction policy.
	if err := eu.Decide(idOf("stranger"), web, identity.Record{}, false, recs[web], true, nil); err == nil {
		t.Error("jurisdiction policy of an unregistered subject admitted a peer")
	}
	if _, err := ParsePolicy(`{"jurisdiction":["EU"]}`); err == nil {
		t.Error("a misspelt field was accepted")
	}
	if _, err := ParsePolicy(`{"allow":["physis:bad"]}`); err == nil {
		t.Error("a malformed identity was accepted")
	}
}

func TestCompileClosesOnConflict(t *testing.T) {
	w := idOf("web")
	bs := []Binding{
		{IP: "10.244.1.2", Bound: true, Identity: w, Policy: `{"jurisdictions":["EU"]}`},
		{IP: "10.244.2.5", Bound: true, Identity: w, Policy: `{"anonymous":true}`},
		{IP: "10.244.2.6", Bound: true, Identity: idOf("broken"), Policy: `{"nonsense":1}`},
		{IP: "10.244.2.7", Bound: true, Identity: idOf("open")},
	}
	subs := Compile(bs, nil, nil)
	if len(subs) != 2 {
		t.Fatalf("subjects %+v", subs)
	}
	for _, s := range subs {
		if s.Conflict == "" || s.Anonymous {
			t.Errorf("%s not closed: %+v", s.Identity, s)
		}
		if strings.Join(s.Peers, ",") != strings.Join(s.Addresses, ",") {
			t.Errorf("%s admits %v beyond itself", s.Identity, s.Peers)
		}
	}
}

func TestServicesFromSlices(t *testing.T) {
	s := state(t)
	d := Compute(s, nil)
	byKey := map[string]ServicePort{}
	for _, sp := range d.Services {
		byKey[sp.Key()] = sp
	}
	web := byKey["demo/web:http/tcp"]
	if len(web.Endpoints) != 1 || web.Endpoints[0] != (Endpoint{"10.244.1.2", 8080}) {
		t.Errorf("web: not-ready endpoint kept or ready one lost: %+v", web.Endpoints)
	}
	if _, ok := byKey["demo/headless/tcp"]; ok {
		t.Error("headless service routed")
	}
	if e := byKey["demo/empty:x/tcp"]; len(e.Endpoints) != 0 || e.NodePort != 30081 {
		t.Errorf("empty: %+v", e)
	}
	if !strings.Contains(d.Rules, "ip daddr 10.96.0.23 tcp dport 81 reject") {
		t.Error("a service without endpoints is not refused")
	}
}

// TestIdentityServiceFollowsMove moves the substrate behind an identity
// service: its pod on node-a goes away, a pod on node-b takes the identity.
// The Service keeps its name and ClusterIP; the endpoint follows.
func TestIdentityServiceFollowsMove(t *testing.T) {
	s := state(t)
	before := Compute(s, nil)
	var pods []*corev1.Pod
	for _, p := range s.Pods {
		switch p.Name {
		case "web-0":
			continue // the old pod is gone
		case "web-1":
			p.Status.Conditions[0].Status = corev1.ConditionTrue // the new one is ready
		}
		pods = append(pods, p)
	}
	s.Pods = pods
	s.Records = s.Records[1:] // web-0's attachment was deleted
	after := Compute(s, nil)
	get := func(d Desired) ServicePort {
		for _, sp := range d.Services {
			if sp.Name == "web-id" {
				return sp
			}
		}
		t.Fatal("no web-id")
		return ServicePort{}
	}
	b, a := get(before), get(after)
	if b.ClusterIPs[0] != a.ClusterIPs[0] {
		t.Errorf("ClusterIP changed %v -> %v", b.ClusterIPs, a.ClusterIPs)
	}
	if len(b.Endpoints) != 1 || b.Endpoints[0].IP != "10.244.1.2" || len(a.Endpoints) != 1 || a.Endpoints[0] != (Endpoint{"10.244.2.5", 8080}) {
		t.Errorf("endpoints %v -> %v", b.Endpoints, a.Endpoints)
	}
	// web-0's address stays only behind the selector Service "web", whose
	// EndpointSlice the fixture does not update.
	if !strings.Contains(after.Rules, "dnat ip to 10.244.2.5:8080") || strings.Count(before.Rules, "dnat ip to 10.244.1.2:8080") != 2 ||
		strings.Count(after.Rules, "dnat ip to 10.244.1.2:8080") != 1 {
		t.Error("the ruleset does not follow the identity")
	}
	// The policy moved with it: the identity's set now holds the new address only.
	if len(after.Subjects) != 1 || strings.Join(after.Subjects[0].Addresses, ",") != "10.244.2.5" {
		t.Errorf("policy subject after the move: %+v", after.Subjects)
	}
}

func TestSubstrateSelector(t *testing.T) {
	subs := []*kube.Substrate{substrate("a", "cpu", "DE", "EU", "a"), substrate("b", "qpu", "DE", "EU", "b"), substrate("c", "cpu", "GB", "UK", "c")}
	subs[1].Meta.Labels = map[string]string{"tier": "gold"}
	for sel, want := range map[string][]string{
		"physics=cpu":          {"a", "c"},
		"jurisdiction=EU":      {"a", "b"},
		"tier=gold":            {"b"},
		"substrate in (a, c)":  {"a", "c"},
		"zone=DE,physics!=qpu": {"a"},
	} {
		svc := service("x", "s", "10.96.0.1", corev1.ServiceTypeClusterIP, map[string]string{SubstratesAnnotation: sel})
		ids, ok, err := ServiceIdentities(svc, subs)
		if err != nil || !ok {
			t.Fatal(sel, err)
		}
		var names []string
		for _, w := range want {
			names = append(names, idOf(w).String())
		}
		var got []string
		for _, id := range ids {
			got = append(got, id.String())
		}
		if strings.Join(sortStrings(got), ",") != strings.Join(sortStrings(names), ",") {
			t.Errorf("%s: got %v", sel, got)
		}
	}
	bad := service("x", "s", "10.96.0.1", corev1.ServiceTypeClusterIP, map[string]string{SubstratesAnnotation: "a in in"})
	if _, _, err := ServiceIdentities(bad, subs); err == nil {
		t.Error("bad selector accepted")
	}
	bad = service("x", "s", "10.96.0.1", corev1.ServiceTypeClusterIP, map[string]string{IdentityAnnotation: "physis:nope"})
	if _, _, err := ServiceIdentities(bad, subs); err == nil {
		t.Error("bad identity accepted")
	}
}

func sortStrings(s []string) []string {
	for i := range s {
		for j := i + 1; j < len(s); j++ {
			if s[j] < s[i] {
				s[i], s[j] = s[j], s[i]
			}
		}
	}
	return s
}

func TestRulesetBasics(t *testing.T) {
	d := Compute(state(t), nil)
	for _, want := range []string{
		"table inet physis\ndelete table inet physis\ntable inet physis {", // atomic replacement
		`iifname "phvd73a414e8e1" ip saddr 10.244.1.2 accept`,              // a pod sends only from its address
		"numgen random mod 2 vmap",                                         // load spread over endpoints
		"tcp dport 30080 meta mark set meta mark | 0x4000 jump",            // NodePort, source-NATed
		"ct state established,related accept",
	} {
		if !strings.Contains(d.Rules, want) {
			t.Errorf("ruleset lacks %q", want)
		}
	}
	if strings.Count(d.Rules, "{") != strings.Count(d.Rules, "}") {
		t.Error("unbalanced braces")
	}
	// Remote pods have no source rule here: their node checks them, and the
	// tunnel checks the node.
	if strings.Contains(d.Rules, "ip saddr 10.244.2.2 accept") {
		t.Error("a remote pod got a local source rule")
	}
}
