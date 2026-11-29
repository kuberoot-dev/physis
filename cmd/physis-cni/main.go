// physis-cni is the CNI plugin of physis networking (spec 1.0 and 1.1:
// ADD, DEL, CHECK, GC, STATUS, VERSION). It gives a pod an address from the
// node's range (Node.spec.podCIDR, written into its configuration by
// physis-netd), a veth whose host side only that pod sends through, and a
// route; and it records which pod holds the address and the interface, so
// the node daemon can bind the address to the pod's identity and refuse
// traffic from any other interface. It does not talk to the API server:
// who a pod is, and what it may reach, is physis-netd's decision.
package main

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/containernetworking/cni/pkg/skel"
	"github.com/containernetworking/cni/pkg/types"
	types100 "github.com/containernetworking/cni/pkg/types/100"
	"github.com/containernetworking/cni/pkg/version"

	"github.com/kuberoot-dev/physis/pkg/netid"
	"github.com/kuberoot-dev/physis/pkg/netid/datapath"
)

func main() {
	skel.PluginMainFuncs(skel.CNIFuncs{Add: add, Del: del, Check: check, GC: gc, Status: status},
		version.PluginSupports(netid.SupportedVersions...), "physis-cni: pod addresses bound to identities")
}

func load(args *skel.CmdArgs) (*netid.NetConf, *netid.Pool, error) {
	c, subnet, err := netid.ParseConf(args.StdinData)
	if err != nil {
		return nil, nil, types.NewError(types.ErrDecodingFailure, "bad configuration", err.Error())
	}
	return c, &netid.Pool{Dir: filepath.Join(c.DataDir, "ipam"), Subnet: subnet}, nil
}

func podArgs(args *skel.CmdArgs) netid.K8sArgs {
	var k netid.K8sArgs
	if args.Args != "" {
		_ = types.LoadArgs(args.Args, &k)
	}
	return k
}

func add(args *skel.CmdArgs) error {
	c, pool, err := load(args)
	if err != nil {
		return err
	}
	owner := netid.Owner(args.ContainerID, args.IfName)
	ip, err := pool.Allocate(owner)
	if err != nil {
		return types.NewError(types.ErrTryAgainLater, "no address", err.Error())
	}
	hostVeth := netid.HostVethName(args.ContainerID, args.IfName)
	mac, err := datapath.SetupPod(args.Netns, args.IfName, hostVeth, ip, c.MTU)
	if err != nil {
		_ = pool.Release(owner)
		return err
	}
	k := podArgs(args)
	rec := netid.PodRecord{ContainerID: args.ContainerID, IfName: args.IfName, Netns: args.Netns, IP: ip.String(), HostVeth: hostVeth,
		Namespace: string(k.K8S_POD_NAMESPACE), Pod: string(k.K8S_POD_NAME), PodUID: string(k.K8S_POD_UID), Created: time.Now().UTC()}
	if err := netid.WriteRecord(c.DataDir, rec); err != nil {
		_ = datapath.TeardownPod(hostVeth)
		_ = pool.Release(owner)
		return err
	}
	return types.PrintResult(result(c, args, hostVeth, mac, ip), c.CNIVersion)
}

func result(c *netid.NetConf, args *skel.CmdArgs, hostVeth, mac string, ip net.IP) *types100.Result {
	gw := net.ParseIP(netid.PodGateway)
	idx := 1
	_, all, _ := net.ParseCIDR("0.0.0.0/0")
	return &types100.Result{
		CNIVersion: c.CNIVersion,
		Interfaces: []*types100.Interface{{Name: hostVeth}, {Name: args.IfName, Mac: mac, Mtu: c.MTU, Sandbox: args.Netns}},
		IPs:        []*types100.IPConfig{{Interface: &idx, Address: net.IPNet{IP: ip, Mask: net.CIDRMask(32, 32)}, Gateway: gw}},
		Routes:     []*types.Route{{Dst: *all, GW: gw}},
	}
}

// del releases everything an attachment holds; it succeeds when there is
// nothing left to release, as the spec asks.
func del(args *skel.CmdArgs) error {
	c, pool, err := load(args)
	if err != nil {
		return err
	}
	if err := datapath.TeardownPod(netid.HostVethName(args.ContainerID, args.IfName)); err != nil {
		return err
	}
	if err := pool.Release(netid.Owner(args.ContainerID, args.IfName)); err != nil {
		return err
	}
	return netid.RemoveRecord(c.DataDir, args.ContainerID, args.IfName)
}

func check(args *skel.CmdArgs) error {
	c, pool, err := load(args)
	if err != nil {
		return err
	}
	rec, err := netid.ReadRecord(c.DataDir, args.ContainerID, args.IfName)
	if err != nil {
		return fmt.Errorf("physis-cni: no record of %s: %w", netid.Owner(args.ContainerID, args.IfName), err)
	}
	owners, err := pool.Owners()
	if err != nil {
		return err
	}
	ip := owners[netid.Owner(args.ContainerID, args.IfName)]
	if ip == nil || ip.String() != rec.IP {
		return fmt.Errorf("physis-cni: pool and record disagree on %s", netid.Owner(args.ContainerID, args.IfName))
	}
	if c.RawPrevResult != nil {
		if err := version.ParsePrevResult(&c.NetConf); err != nil {
			return err
		}
		prev, err := types100.NewResultFromResult(c.PrevResult)
		if err != nil {
			return err
		}
		found := false
		for _, a := range prev.IPs {
			found = found || a.Address.IP.Equal(ip)
		}
		if !found {
			return fmt.Errorf("physis-cni: the previous result does not hold %v", ip)
		}
	}
	return datapath.CheckPod(args.Netns, args.IfName, rec.HostVeth, ip)
}

// gc releases every attachment the runtime no longer knows (spec 1.1).
func gc(args *skel.CmdArgs) error {
	c, pool, err := load(args)
	if err != nil {
		return err
	}
	var g struct {
		Valid []struct {
			ContainerID string `json:"containerID"`
			IfName      string `json:"ifname"`
		} `json:"cni.dev/valid-attachments"`
	}
	if err := json.Unmarshal(args.StdinData, &g); err != nil {
		return err
	}
	keep := map[string]bool{}
	for _, v := range g.Valid {
		keep[netid.Owner(v.ContainerID, v.IfName)] = true
	}
	gone, err := pool.Retain(keep)
	if err != nil {
		return err
	}
	for _, o := range gone {
		i := strings.LastIndex(o, ":")
		cid, ifn := o[:i], o[i+1:]
		_ = datapath.TeardownPod(netid.HostVethName(cid, ifn))
		_ = netid.RemoveRecord(c.DataDir, cid, ifn)
	}
	return nil
}

// status reports whether the plugin can add pods: its state directory must
// be writable.
func status(args *skel.CmdArgs) error {
	c, _, err := load(args)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(c.DataDir, 0o700); err != nil {
		return types.NewError(types.ErrPluginNotAvailable, "state directory", err.Error())
	}
	f, err := os.CreateTemp(c.DataDir, ".status")
	if err != nil {
		return types.NewError(types.ErrPluginNotAvailable, "state directory", err.Error())
	}
	f.Close()
	return os.Remove(f.Name())
}
