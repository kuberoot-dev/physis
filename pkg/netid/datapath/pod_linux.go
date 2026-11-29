//go:build linux

package datapath

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"

	"github.com/vishvananda/netlink"
	"github.com/vishvananda/netns"
	"golang.org/x/sys/unix"

	"github.com/kuberoot-dev/physis/pkg/netid"
)

// hostMAC is the MAC of every pod's host side. Each veth is a link of its
// own, so one fixed address serves all of them, and the pod's permanent
// neighbour entry for its gateway never goes stale.
var hostMAC = net.HardwareAddr{0xee, 0xee, 0xee, 0xee, 0xee, 0xee}

func writeSysctl(path, value string) error {
	return os.WriteFile(filepath.Join("/proc/sys", path), []byte(value), 0o644)
}

// SetupPod gives a pod its interface: a veth pair with the host side in
// the node's namespace and the other side, named ifName, in the pod's, the
// pod's address on it as a /32, and a default route through PodGateway, a
// link-local next hop resolved by a permanent neighbour entry to the host
// side's MAC. The node routes the address to the host side. Nothing is
// bridged: every packet of a pod enters the node through its own interface,
// which is what lets the node tie an address to one pod. It returns the pod
// side's MAC.
func SetupPod(netnsPath, ifName, hostVeth string, ip net.IP, mtu int) (string, error) {
	podNS, err := netns.GetFromPath(netnsPath)
	if err != nil {
		return "", fmt.Errorf("datapath: netns %s: %w", netnsPath, err)
	}
	defer podNS.Close()
	ph, err := netlink.NewHandleAt(podNS)
	if err != nil {
		return "", err
	}
	defer ph.Close()
	if _, err := ph.LinkByName(ifName); err == nil {
		return "", fmt.Errorf("datapath: %s already exists in %s", ifName, netnsPath)
	}
	veth := &netlink.Veth{LinkAttrs: netlink.LinkAttrs{Name: hostVeth, MTU: mtu, HardwareAddr: hostMAC}, PeerName: ifName, PeerNamespace: netlink.NsFd(int(podNS))}
	if err := netlink.LinkAdd(veth); err != nil {
		return "", fmt.Errorf("datapath: add veth %s: %w", hostVeth, err)
	}
	ok := false
	defer func() {
		if !ok {
			_ = TeardownPod(hostVeth)
		}
	}()
	host, err := netlink.LinkByName(hostVeth)
	if err != nil {
		return "", err
	}
	// systemd-udevd gives new veths a MAC of its own (MACAddressPolicy) unless
	// one was set; set it again in case it raced the creation.
	if host.Attrs().HardwareAddr.String() != hostMAC.String() {
		if err := netlink.LinkSetHardwareAddr(host, hostMAC); err != nil {
			return "", err
		}
	}
	_ = writeSysctl("net/ipv4/conf/"+hostVeth+"/rp_filter", "0")
	_ = writeSysctl("net/ipv6/conf/"+hostVeth+"/disable_ipv6", "1")
	if err := netlink.LinkSetUp(host); err != nil {
		return "", err
	}
	podLink, err := ph.LinkByName(ifName)
	if err != nil {
		return "", err
	}
	if err := ph.LinkSetMTU(podLink, mtu); err != nil {
		return "", err
	}
	if err := ph.AddrAdd(podLink, &netlink.Addr{IPNet: &net.IPNet{IP: ip, Mask: net.CIDRMask(32, 32)}}); err != nil {
		return "", fmt.Errorf("datapath: address in pod: %w", err)
	}
	if err := ph.LinkSetUp(podLink); err != nil {
		return "", err
	}
	if lo, err := ph.LinkByName("lo"); err == nil {
		_ = ph.LinkSetUp(lo)
	}
	gw := net.ParseIP(netid.PodGateway).To4()
	if err := ph.RouteAdd(&netlink.Route{LinkIndex: podLink.Attrs().Index, Dst: &net.IPNet{IP: gw, Mask: net.CIDRMask(32, 32)}, Scope: netlink.SCOPE_LINK}); err != nil {
		return "", fmt.Errorf("datapath: gateway route in pod: %w", err)
	}
	if err := ph.RouteAdd(&netlink.Route{LinkIndex: podLink.Attrs().Index, Gw: gw}); err != nil {
		return "", fmt.Errorf("datapath: default route in pod: %w", err)
	}
	if err := ph.NeighSet(&netlink.Neigh{LinkIndex: podLink.Attrs().Index, Family: unix.AF_INET, State: netlink.NUD_PERMANENT,
		IP: gw, HardwareAddr: hostMAC}); err != nil {
		return "", fmt.Errorf("datapath: gateway neighbour in pod: %w", err)
	}
	if err := netlink.RouteReplace(&netlink.Route{LinkIndex: host.Attrs().Index, Dst: &net.IPNet{IP: ip, Mask: net.CIDRMask(32, 32)},
		Scope: netlink.SCOPE_LINK, Protocol: RouteProtocol}); err != nil {
		return "", fmt.Errorf("datapath: route to pod: %w", err)
	}
	ok = true
	return podLink.Attrs().HardwareAddr.String(), nil
}

// TeardownPod removes the host side of a pod's veth, which removes the pod
// side and the route with it. A veth already gone is not an error.
func TeardownPod(hostVeth string) error {
	l, err := netlink.LinkByName(hostVeth)
	var nf netlink.LinkNotFoundError
	if errors.As(err, &nf) {
		return nil
	}
	if err != nil {
		return err
	}
	return netlink.LinkDel(l)
}

// CheckPod verifies an attachment is as SetupPod left it.
func CheckPod(netnsPath, ifName, hostVeth string, ip net.IP) error {
	host, err := netlink.LinkByName(hostVeth)
	if err != nil {
		return fmt.Errorf("datapath: host side %s: %w", hostVeth, err)
	}
	if host.Attrs().OperState == netlink.OperDown {
		return fmt.Errorf("datapath: %s is down", hostVeth)
	}
	routes, err := netlink.RouteListFiltered(netlink.FAMILY_V4, &netlink.Route{LinkIndex: host.Attrs().Index}, netlink.RT_FILTER_OIF)
	if err != nil {
		return err
	}
	found := false
	for _, r := range routes {
		found = found || (r.Dst != nil && r.Dst.IP.Equal(ip))
	}
	if !found {
		return fmt.Errorf("datapath: no route to %v through %s", ip, hostVeth)
	}
	podNS, err := netns.GetFromPath(netnsPath)
	if err != nil {
		return err
	}
	defer podNS.Close()
	ph, err := netlink.NewHandleAt(podNS)
	if err != nil {
		return err
	}
	defer ph.Close()
	l, err := ph.LinkByName(ifName)
	if err != nil {
		return fmt.Errorf("datapath: %s in pod: %w", ifName, err)
	}
	addrs, err := ph.AddrList(l, netlink.FAMILY_V4)
	if err != nil {
		return err
	}
	for _, a := range addrs {
		if a.IP.Equal(ip) {
			return nil
		}
	}
	return fmt.Errorf("datapath: %s in pod lacks %v", ifName, ip)
}
