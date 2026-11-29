package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/kuberoot-dev/physis/pkg/identity"
	"github.com/kuberoot-dev/physis/pkg/netid"
	"github.com/kuberoot-dev/physis/pkg/netid/datapath"
)

type options struct {
	node, nodeIP, kubeconfig, stateFile, announceOut string
	stateDir, dataDir, cniConfDir, runDir, mode      string
	clusterCIDR                                      *net.IPNet
	port, mtu                                        int
	resync                                           time.Duration
	once                                             bool
}

func parseCIDR(s string) (*net.IPNet, error) {
	_, n, err := net.ParseCIDR(s)
	if err == nil && n.IP.To4() == nil {
		err = errors.New("only IPv4 is supported")
	}
	if err != nil {
		return nil, fmt.Errorf("cluster range %q: %w", s, err)
	}
	return n, nil
}

type daemon struct {
	o    options
	key  ed25519.PrivateKey
	id   identity.ID
	src  source
	pins *netid.Pins
	tun  *datapath.Tunnel

	lastRules, lastTunnel, lastProblems, lastConf string
}

func newDaemon(ctx context.Context, o options) (*daemon, error) {
	key, err := loadKey(filepath.Join(o.stateDir, "node.key"), true)
	if err != nil {
		return nil, err
	}
	d := &daemon{o: o, key: key, id: identity.Of(key), pins: &netid.Pins{Path: filepath.Join(o.stateDir, "pins")}}
	if o.stateFile != "" {
		d.src = &fileSource{path: o.stateFile, announceOut: o.announceOut, poke: make(chan struct{})}
	} else if d.src, err = newAPISource(ctx, o.kubeconfig); err != nil {
		return nil, err
	}
	log.Printf("node %s identity %s", o.node, d.id)
	return d, nil
}

func (d *daemon) run(ctx context.Context) error {
	tick := time.NewTicker(d.o.resync)
	defer tick.Stop()
	for {
		if err := d.pass(ctx); err != nil {
			log.Printf("pass: %v", err)
			if d.o.once {
				return err
			}
		} else if d.o.once {
			return nil
		}
		select {
		case <-ctx.Done():
			if d.tun != nil && d.tun.Mode == datapath.ModeUserspace {
				d.tun.Close()
			}
			return nil
		case <-tick.C:
		case <-d.src.Changed():
			// Let a burst of events settle into one pass.
			time.Sleep(200 * time.Millisecond)
		}
	}
}

func ownNode(nodes []*corev1.Node, name string) *corev1.Node {
	for _, n := range nodes {
		if n.Name == name {
			return n
		}
	}
	return nil
}

func internalIP(n *corev1.Node) string {
	for _, a := range n.Status.Addresses {
		if a.Type == corev1.NodeInternalIP {
			return a.Address
		}
	}
	return ""
}

// pass is one full reconciliation: read, decide, program.
func (d *daemon) pass(ctx context.Context) error {
	s, err := d.src.Load(ctx)
	if err != nil {
		return err
	}
	s.Node, s.Identity, s.ClusterCIDR = d.o.node, d.id, d.o.clusterCIDR
	if s.Records, err = netid.ReadRecords(d.o.dataDir); err != nil {
		return err
	}
	self := ownNode(s.Nodes, d.o.node)
	if self == nil || self.Spec.PodCIDR == "" {
		return fmt.Errorf("node %s has no pod range yet", d.o.node)
	}
	podCIDR, err := parseCIDR(self.Spec.PodCIDR)
	if err != nil {
		return err
	}
	if !d.o.clusterCIDR.Contains(podCIDR.IP) {
		return fmt.Errorf("node range %v is outside the cluster range %v", podCIDR, d.o.clusterCIDR)
	}
	if err := d.writeConf(podCIDR); err != nil {
		return err
	}
	s.Records = d.sweep(s.Records, podCIDR)
	nodeAddr := netid.NodeAddress(podCIDR)
	if d.tun == nil {
		if d.tun, err = datapath.OpenTunnel(netid.TunnelDevice, d.o.mtu, d.o.mode, log.Printf); err != nil {
			return err
		}
		log.Printf("tunnel %s: %s WireGuard", netid.TunnelDevice, d.tun.Mode)
		d.lastTunnel = ""
	}
	if err := d.tun.Up(nodeAddr); err != nil {
		return err
	}
	if err := d.announce(ctx, self, podCIDR); err != nil {
		log.Printf("announce: %v", err)
	}

	desired := netid.Compute(s, d.pins.Check)
	if p := strings.Join(desired.Problems, "\n"); p != d.lastProblems {
		for _, x := range desired.Problems {
			log.Printf("problem: %s", x)
		}
		d.lastProblems = p
	}
	if desired.Rules != d.lastRules {
		if err := datapath.ApplyRules(ctx, desired.Rules); err != nil {
			return err
		}
		d.lastRules = desired.Rules
		log.Printf("rules applied: %d bindings, %d service ports, %d policies", len(desired.Bindings), len(desired.Services), len(desired.Subjects))
	}
	tc := netid.TunnelConfig{PrivateKey: netid.WireGuardPrivate(d.key), ListenPort: d.o.port, Peers: desired.Peers}
	if u := tc.UAPI(); u != d.lastTunnel {
		if err := d.tun.Configure(tc); err != nil {
			return err
		}
		d.lastTunnel = u
		names := make([]string, len(tc.Peers))
		for i, p := range tc.Peers {
			names[i] = p.Node + "=" + p.Endpoint
		}
		log.Printf("tunnel peers: %v", names)
	}
	if err := d.tun.SyncRoutes(tc.Routes(), nodeAddr); err != nil {
		return err
	}
	return d.writeStatus(desired)
}

func (d *daemon) writeConf(podCIDR *net.IPNet) error {
	if d.o.cniConfDir == "" {
		return nil
	}
	b := netid.NetworkList(podCIDR, d.o.dataDir, d.o.mtu)
	if string(b) == d.lastConf {
		return nil
	}
	p := filepath.Join(d.o.cniConfDir, "10-physis.conflist")
	if cur, err := os.ReadFile(p); err != nil || !bytes.Equal(cur, b) {
		if err := os.MkdirAll(d.o.cniConfDir, 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(p+".tmp", b, 0o644); err != nil {
			return err
		}
		if err := os.Rename(p+".tmp", p); err != nil {
			return err
		}
		log.Printf("wrote %s for %v", p, podCIDR)
	}
	d.lastConf = string(b)
	return nil
}

// announce publishes the node's signed announcement unless the one already
// published says the same.
func (d *daemon) announce(ctx context.Context, self *corev1.Node, podCIDR *net.IPNet) error {
	ip := d.o.nodeIP
	if ip == "" {
		ip = internalIP(self)
	}
	if net.ParseIP(ip) == nil {
		return fmt.Errorf("no address to announce (set -node-ip)")
	}
	endpoint := net.JoinHostPort(ip, fmt.Sprint(d.o.port))
	if cur, _, err := netid.ParseAnnouncement(self.Annotations[netid.AnnouncementAnnotation], self.Name, self.Spec.PodCIDR); err == nil &&
		cur.Identity == d.id && cur.Endpoint == endpoint {
		if _, ok := d.src.(*fileSource); !ok {
			return nil
		}
	}
	v, err := netid.Announcement{Node: self.Name, Identity: d.id, Endpoint: endpoint, PodCIDR: podCIDR.String(), Issued: time.Now().UTC().Truncate(time.Second)}.Sign(d.key)
	if err != nil {
		return err
	}
	return d.src.Publish(ctx, self.Name, v)
}

func (d *daemon) writeStatus(desired netid.Desired) error {
	if d.o.runDir == "" {
		return nil
	}
	if err := os.MkdirAll(d.o.runDir, 0o755); err != nil {
		return err
	}
	type svc struct {
		Key        string           `json:"key"`
		ClusterIPs []string         `json:"clusterIPs"`
		Port       int32            `json:"port"`
		NodePort   int32            `json:"nodePort,omitempty"`
		Endpoints  []netid.Endpoint `json:"endpoints"`
		Identities []identity.ID    `json:"identities,omitempty"`
	}
	st := struct {
		Node      string          `json:"node"`
		Identity  identity.ID     `json:"identity"`
		Tunnel    string          `json:"tunnel"`
		Bindings  []netid.Binding `json:"bindings"`
		Services  []svc           `json:"services"`
		Policies  []netid.Subject `json:"policies"`
		Peers     []string        `json:"peers"`
		Problems  []string        `json:"problems"`
		Generated time.Time       `json:"generated"`
	}{Node: d.o.node, Identity: d.id, Tunnel: d.tun.Mode, Bindings: desired.Bindings, Policies: desired.Subjects, Problems: desired.Problems, Generated: time.Now().UTC()}
	for _, s := range desired.Services {
		st.Services = append(st.Services, svc{s.Key(), s.ClusterIPs, s.Port, s.NodePort, s.Endpoints, s.Identities})
	}
	for _, p := range desired.Peers {
		st.Peers = append(st.Peers, fmt.Sprintf("%s %s %s %v", p.Node, p.Identity, p.Endpoint, p.AllowedIPs))
	}
	slices.Sort(st.Peers)
	b, _ := json.MarshalIndent(st, "", "  ")
	if err := os.WriteFile(filepath.Join(d.o.runDir, "status.json"), b, 0o644); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(d.o.runDir, "rules.nft"), []byte(d.lastRules), 0o644)
}

// staleAfter is how long an attachment whose network namespace is gone is
// kept before the daemon releases it: the runtime calls DEL in the normal
// course, and a fresh attachment's namespace may not be visible yet.
const staleAfter = 2 * time.Minute

// sweep releases attachments whose pod's network namespace no longer
// exists. A sandbox whose setup failed after the plugin's ADD is not always
// deleted by the runtime (k3s without the loopback plugin left twenty on
// the stand), and its address would stay bound to the pod's identity.
func (d *daemon) sweep(recs []netid.PodRecord, podCIDR *net.IPNet) []netid.PodRecord {
	pool := &netid.Pool{Dir: filepath.Join(d.o.dataDir, "ipam"), Subnet: podCIDR}
	var keep []netid.PodRecord
	for _, r := range recs {
		_, err := os.Stat(r.Netns)
		if r.Netns == "" || !errors.Is(err, os.ErrNotExist) || time.Since(r.Created) < staleAfter {
			keep = append(keep, r)
			continue
		}
		err = errors.Join(datapath.TeardownPod(r.HostVeth), pool.Release(netid.Owner(r.ContainerID, r.IfName)),
			netid.RemoveRecord(d.o.dataDir, r.ContainerID, r.IfName))
		log.Printf("released %s of %s/%s: its network namespace %s is gone (%v)", r.IP, r.Namespace, r.Pod, r.Netns, err)
	}
	return keep
}
