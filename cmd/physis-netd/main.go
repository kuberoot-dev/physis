// physis-netd replaces kube-proxy and the pod network on a node with
// networking by identity (docs/network.md, "Pod network and services by
// identity"). It reads the cluster, binds every pod address to the identity
// its pod proves, routes Services and identity services in nftables,
// enforces identity and jurisdiction policies there, and carries pod traffic
// between nodes in WireGuard keyed by the nodes' identities.
//
//	physis-netd [run] -node NAME -cluster-cidr CIDR [-kubeconfig F | -state-file F] ...
//	physis-netd render -f STATE.yaml        print the decision and the nft script
//	physis-netd claim -key F -namespace NS -serviceaccount SA [-new]
//	physis-netd identity -key F             print the address and tunnel key
//	physis-netd cleanup                     remove the table, the tunnel and its routes
package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/kuberoot-dev/physis/pkg/identity"
	"github.com/kuberoot-dev/physis/pkg/netid"
	"github.com/kuberoot-dev/physis/pkg/netid/datapath"
)

var metaPatchOptions = metav1.PatchOptions{FieldManager: "physis-netd"}

func main() {
	log.SetFlags(log.LstdFlags | log.Lmicroseconds)
	cmd, args := "run", os.Args[1:]
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		cmd, args = args[0], args[1:]
	}
	var err error
	switch cmd {
	case "run":
		err = runCmd(args)
	case "render":
		err = renderCmd(args)
	case "claim":
		err = claimCmd(args)
	case "identity":
		err = identityCmd(args)
	case "cleanup":
		err = cleanupCmd(args)
	default:
		err = fmt.Errorf("unknown command %q (run, render, claim, identity, cleanup)", cmd)
	}
	if err != nil {
		log.Fatal(err)
	}
}

// loadKey reads an Ed25519 seed in hex, creating one when create is set and
// the file does not exist.
func loadKey(path string, create bool) (ed25519.PrivateKey, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) && create {
		seed := make([]byte, ed25519.SeedSize)
		if _, err := rand.Read(seed); err != nil {
			return nil, err
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return nil, err
		}
		if err := os.WriteFile(path, []byte(hex.EncodeToString(seed)+"\n"), 0o600); err != nil {
			return nil, err
		}
		return ed25519.NewKeyFromSeed(seed), nil
	}
	if err != nil {
		return nil, err
	}
	seed, err := hex.DecodeString(strings.TrimSpace(string(b)))
	if err != nil || len(seed) != ed25519.SeedSize {
		return nil, fmt.Errorf("%s: want a %d-byte Ed25519 seed in hex", path, ed25519.SeedSize)
	}
	return ed25519.NewKeyFromSeed(seed), nil
}

func runCmd(args []string) error {
	fs := flag.NewFlagSet("run", flag.ExitOnError)
	o := options{}
	fs.StringVar(&o.node, "node", os.Getenv("NODE_NAME"), "this node's name")
	fs.StringVar(&o.nodeIP, "node-ip", "", "address the tunnel is announced at (default: the Node's InternalIP)")
	cluster := fs.String("cluster-cidr", "", "pod range of the whole cluster")
	fs.StringVar(&o.kubeconfig, "kubeconfig", "", "kubeconfig (empty: in-cluster)")
	fs.StringVar(&o.stateFile, "state-file", "", "read the cluster from this YAML dump instead of the API server (testing without Kubernetes)")
	fs.StringVar(&o.announceOut, "announce-out", "", "with -state-file: write this node's signed announcement here")
	fs.StringVar(&o.stateDir, "state", "/var/lib/physis-netd", "node key and pins")
	fs.StringVar(&o.dataDir, "data", netid.DefaultDataDir, "the CNI plugin's data directory (pool and pod records)")
	fs.StringVar(&o.cniConfDir, "cni-conf-dir", "/etc/cni/net.d", "write the network list here once the node has its range (empty: do not)")
	fs.StringVar(&o.runDir, "run", "/run/physis-netd", "status.json and the applied rules, for diagnostics")
	fs.IntVar(&o.port, "tunnel-port", netid.DefaultTunnelPort, "UDP port of the tunnel")
	fs.IntVar(&o.mtu, "mtu", netid.DefaultMTU, "MTU of pods and the tunnel")
	fs.StringVar(&o.mode, "tunnel", datapath.ModeAuto, "tunnel implementation: auto, kernel or userspace")
	fs.DurationVar(&o.resync, "resync", 10e9, "full pass at least this often")
	fs.BoolVar(&o.once, "once", false, "one pass, then exit (the userspace tunnel goes with the process)")
	_ = fs.Parse(args)
	if o.node == "" || *cluster == "" {
		return errors.New("-node and -cluster-cidr are required")
	}
	var err error
	if o.clusterCIDR, err = parseCIDR(*cluster); err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	d, err := newDaemon(ctx, o)
	if err != nil {
		return err
	}
	return d.run(ctx)
}

func renderCmd(args []string) error {
	fs := flag.NewFlagSet("render", flag.ExitOnError)
	file := fs.String("f", "", "state YAML (netid.LoadState)")
	check := fs.Bool("check", false, "also validate the script with nft -c (needs nft and CAP_NET_ADMIN)")
	_ = fs.Parse(args)
	b, err := os.ReadFile(*file)
	if err != nil {
		return err
	}
	s, err := netid.LoadState(b)
	if err != nil {
		return err
	}
	d := netid.Compute(s, nil)
	for _, p := range d.Problems {
		fmt.Fprintln(os.Stderr, "problem:", p)
	}
	for _, x := range d.Bindings {
		fmt.Fprintln(os.Stderr, "binding:", x)
	}
	fmt.Print(d.Rules)
	if *check {
		return datapath.CheckRules(context.Background(), d.Rules)
	}
	return nil
}

func claimCmd(args []string) error {
	fs := flag.NewFlagSet("claim", flag.ExitOnError)
	keyFile := fs.String("key", "", "the identity's Ed25519 seed in hex")
	create := fs.Bool("new", false, "create the key file if it does not exist")
	ns := fs.String("namespace", "default", "namespace of the pods")
	sa := fs.String("serviceaccount", "default", "ServiceAccount of the pods")
	_ = fs.Parse(args)
	k, err := loadKey(*keyFile, *create)
	if err != nil {
		return err
	}
	fmt.Printf("%s: %s\n%s: %s\n", netid.IdentityAnnotation, identity.Of(k), netid.ProofAnnotation, identity.SignWorkload(k, *ns, *sa))
	return nil
}

func identityCmd(args []string) error {
	fs := flag.NewFlagSet("identity", flag.ExitOnError)
	keyFile := fs.String("key", "/var/lib/physis-netd/node.key", "Ed25519 seed in hex")
	_ = fs.Parse(args)
	k, err := loadKey(*keyFile, false)
	if err != nil {
		return err
	}
	box, sig := identity.PublishBoxKey(k)
	pub, err := netid.WireGuardPublic(identity.Of(k), box, sig)
	if err != nil {
		return err
	}
	fmt.Printf("identity %s\npublicKeyHex %s\nboxKey %s\nboxKeySignature %s\nwireguard %s\n", identity.Of(k), identity.Of(k).Hex(), box, sig, pub)
	return nil
}

func cleanupCmd(args []string) error {
	fs := flag.NewFlagSet("cleanup", flag.ExitOnError)
	_ = fs.Parse(args)
	err := datapath.RemoveRules(context.Background(), netid.TableName)
	if t, terr := datapath.OpenTunnel(netid.TunnelDevice, netid.DefaultMTU, datapath.ModeAuto, log.Printf); terr == nil {
		err = errors.Join(err, t.Close())
	}
	return err
}
