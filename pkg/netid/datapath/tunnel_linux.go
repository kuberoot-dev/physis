//go:build linux

package datapath

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"time"

	"github.com/vishvananda/netlink"
	"golang.zx2c4.com/wireguard/conn"
	"golang.zx2c4.com/wireguard/device"
	"golang.zx2c4.com/wireguard/tun"
	"golang.zx2c4.com/wireguard/wgctrl"
	"golang.zx2c4.com/wireguard/wgctrl/wgtypes"

	"github.com/kuberoot-dev/physis/pkg/netid"
)

// Tunnel modes.
const (
	ModeAuto      = "auto"
	ModeKernel    = "kernel"
	ModeUserspace = "userspace"
)

// Tunnel is the node's WireGuard device.
type Tunnel struct {
	Name string
	// Mode is the implementation in use: kernel or userspace.
	Mode string
	dev  *device.Device
}

// OpenTunnel creates (or adopts) the tunnel device. In auto mode it uses
// the kernel's WireGuard when the kernel has it and falls back to
// wireguard-go in this process, over a TUN device, when it does not; the
// userspace tunnel lives as long as the process.
func OpenTunnel(name string, mtu int, mode string, logf func(string, ...any)) (*Tunnel, error) {
	if mode == "" {
		mode = ModeAuto
	}
	if mode == ModeAuto || mode == ModeKernel {
		l, err := netlink.LinkByName(name)
		if err == nil && l.Type() == "wireguard" {
			_ = netlink.LinkSetMTU(l, mtu)
			return &Tunnel{Name: name, Mode: ModeKernel}, nil
		}
		if err == nil {
			// A leftover of another mode (a TUN of an earlier run).
			_ = netlink.LinkDel(l)
		}
		err = netlink.LinkAdd(&netlink.Wireguard{LinkAttrs: netlink.LinkAttrs{Name: name, MTU: mtu}})
		if err == nil {
			return &Tunnel{Name: name, Mode: ModeKernel}, nil
		}
		if mode == ModeKernel {
			return nil, fmt.Errorf("datapath: kernel WireGuard: %w", err)
		}
		logf("tunnel: kernel WireGuard unavailable (%v); using wireguard-go in process", err)
	}
	if l, err := netlink.LinkByName(name); err == nil {
		_ = netlink.LinkDel(l)
	}
	t, err := tun.CreateTUN(name, mtu)
	if err != nil {
		return nil, fmt.Errorf("datapath: TUN %s: %w", name, err)
	}
	dev := device.NewDevice(t, conn.NewDefaultBind(), device.NewLogger(device.LogLevelError, "wireguard: "))
	return &Tunnel{Name: name, Mode: ModeUserspace, dev: dev}, nil
}

// Close removes the device.
func (t *Tunnel) Close() error {
	if t.dev != nil {
		t.dev.Close()
		return nil
	}
	l, err := netlink.LinkByName(t.Name)
	if err != nil {
		return nil
	}
	return netlink.LinkDel(l)
}

func wgConfig(c netid.TunnelConfig) (wgtypes.Config, error) {
	priv := wgtypes.Key(c.PrivateKey)
	port := c.ListenPort
	keep := time.Duration(netid.KeepaliveSeconds) * time.Second
	cfg := wgtypes.Config{PrivateKey: &priv, ListenPort: &port, ReplacePeers: true}
	for _, p := range c.Peers {
		pc := wgtypes.PeerConfig{PublicKey: wgtypes.Key(p.PublicKey), ReplaceAllowedIPs: true, PersistentKeepaliveInterval: &keep}
		if p.Endpoint != "" {
			ap, err := netip.ParseAddrPort(p.Endpoint)
			if err != nil {
				return cfg, err
			}
			pc.Endpoint = net.UDPAddrFromAddrPort(ap)
		}
		for _, a := range p.AllowedIPs {
			_, n, err := net.ParseCIDR(a)
			if err != nil {
				return cfg, err
			}
			pc.AllowedIPs = append(pc.AllowedIPs, *n)
		}
		cfg.Peers = append(cfg.Peers, pc)
	}
	return cfg, nil
}

// Configure sets the key, the port and the peers, replacing all peers.
func (t *Tunnel) Configure(c netid.TunnelConfig) error {
	if t.dev != nil {
		if err := t.dev.IpcSet(c.UAPI()); err != nil {
			return fmt.Errorf("datapath: wireguard-go: %w", err)
		}
		return t.dev.Up()
	}
	cfg, err := wgConfig(c)
	if err != nil {
		return err
	}
	cl, err := wgctrl.New()
	if err != nil {
		return err
	}
	defer cl.Close()
	if err := cl.ConfigureDevice(t.Name, cfg); err != nil {
		return fmt.Errorf("datapath: configure %s: %w", t.Name, err)
	}
	return nil
}

// Up gives the device the node's own address (a /32 of its pod range, the
// source of what the node itself sends to other nodes' pods) and brings it
// up.
func (t *Tunnel) Up(addr net.IP) error {
	l, err := netlink.LinkByName(t.Name)
	if err != nil {
		return err
	}
	want := &netlink.Addr{IPNet: &net.IPNet{IP: addr.To4(), Mask: net.CIDRMask(32, 32)}}
	addrs, err := netlink.AddrList(l, netlink.FAMILY_V4)
	if err != nil {
		return err
	}
	has := false
	for _, a := range addrs {
		if a.IP.Equal(addr) {
			has = true
			continue
		}
		_ = netlink.AddrDel(l, &a)
	}
	if !has {
		if err := netlink.AddrAdd(l, want); err != nil {
			return err
		}
	}
	_ = writeSysctl("net/ipv4/conf/"+t.Name+"/rp_filter", "0")
	return netlink.LinkSetUp(l)
}

// SyncRoutes routes every given range through the tunnel with src as the
// source address, and removes the routes of ranges no longer given.
func (t *Tunnel) SyncRoutes(ranges []*net.IPNet, src net.IP) error {
	l, err := netlink.LinkByName(t.Name)
	if err != nil {
		return err
	}
	want := map[string]*net.IPNet{}
	for _, r := range ranges {
		want[r.String()] = r
	}
	cur, err := netlink.RouteListFiltered(netlink.FAMILY_V4, &netlink.Route{LinkIndex: l.Attrs().Index}, netlink.RT_FILTER_OIF)
	if err != nil {
		return err
	}
	var errs []error
	for _, r := range cur {
		if r.Protocol == RouteProtocol && (r.Dst == nil || want[r.Dst.String()] == nil) {
			errs = append(errs, netlink.RouteDel(&r))
		}
	}
	for _, r := range ranges {
		errs = append(errs, netlink.RouteReplace(&netlink.Route{LinkIndex: l.Attrs().Index, Dst: r, Src: src, Protocol: RouteProtocol}))
	}
	return errors.Join(errs...)
}

// Stats reports each peer's last handshake, for diagnostics.
func (t *Tunnel) Stats() (map[string]time.Time, error) {
	out := map[string]time.Time{}
	if t.dev != nil {
		return out, nil // wireguard-go keeps them; not read here
	}
	cl, err := wgctrl.New()
	if err != nil {
		return nil, err
	}
	defer cl.Close()
	d, err := cl.Device(t.Name)
	if err != nil {
		return nil, err
	}
	for _, p := range d.Peers {
		out[p.PublicKey.String()] = p.LastHandshakeTime
	}
	return out, nil
}
