//go:build !linux

package datapath

import (
	"net"
	"time"

	"github.com/kuberoot-dev/physis/pkg/netid"
)

// Tunnel modes.
const (
	ModeAuto      = "auto"
	ModeKernel    = "kernel"
	ModeUserspace = "userspace"
)

// Tunnel is the node's WireGuard device (Linux only).
type Tunnel struct {
	Name string
	Mode string
}

func SetupPod(netnsPath, ifName, hostVeth string, ip net.IP, mtu int) (string, error) {
	return "", ErrUnsupported
}
func TeardownPod(hostVeth string) error                            { return ErrUnsupported }
func CheckPod(netnsPath, ifName, hostVeth string, ip net.IP) error { return ErrUnsupported }
func OpenTunnel(name string, mtu int, mode string, logf func(string, ...any)) (*Tunnel, error) {
	return nil, ErrUnsupported
}
func (t *Tunnel) Close() error                                     { return ErrUnsupported }
func (t *Tunnel) Configure(c netid.TunnelConfig) error             { return ErrUnsupported }
func (t *Tunnel) Up(addr net.IP) error                             { return ErrUnsupported }
func (t *Tunnel) SyncRoutes(ranges []*net.IPNet, src net.IP) error { return ErrUnsupported }
func (t *Tunnel) Stats() (map[string]time.Time, error)             { return nil, ErrUnsupported }
