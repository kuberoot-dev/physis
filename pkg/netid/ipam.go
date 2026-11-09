package netid

import (
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
)

// Pool hands out the addresses of one node's pod range. The range is the
// node's spec.podCIDR, assigned by the control plane, so no two nodes hand
// out the same address and a node cannot choose its own range.
//
// The state is a directory with one file per address in use, holding its
// owner (container ID and interface), so it survives the plugin's exit and a
// node restart, and a lock file taken for every change, since the runtime may
// run several plugin processes at once. Addresses are handed out round robin
// from the last one given, so an address just released is the last to be
// reused: a policy refreshed a moment late then still finds the old pod's
// address unused rather than held by a stranger.
type Pool struct {
	Dir    string
	Subnet *net.IPNet
}

// ErrExhausted is returned when every address of the range is in use.
var ErrExhausted = errors.New("netid: pod range exhausted")

// NodeAddress is the first address of a node's range. The node keeps it for
// itself, on the tunnel device, as the source of what it sends to other
// nodes' pods; pods never get it.
func NodeAddress(subnet *net.IPNet) net.IP {
	return addOffset(subnet.IP.Mask(subnet.Mask).To4(), 1)
}

func ip4(ip net.IP) (uint32, bool) {
	v := ip.To4()
	if v == nil {
		return 0, false
	}
	return binary.BigEndian.Uint32(v), true
}

func addOffset(ip net.IP, n uint32) net.IP {
	v, _ := ip4(ip)
	out := make(net.IP, 4)
	binary.BigEndian.PutUint32(out, v+n)
	return out
}

// CheckSubnet accepts an IPv4 range of /8 to /30.
func CheckSubnet(subnet *net.IPNet) error {
	if subnet == nil || subnet.IP.To4() == nil {
		return fmt.Errorf("netid: %v: only IPv4 pod ranges are supported", subnet)
	}
	ones, bits := subnet.Mask.Size()
	if bits != 32 || ones < 8 || ones > 30 {
		return fmt.Errorf("netid: pod range %v: want a prefix of /8 to /30", subnet)
	}
	return nil
}

// usable is the first and last address a pod may get: not the network
// address, not the node's, not the broadcast address.
func usable(subnet *net.IPNet) (first, last uint32) {
	base, _ := ip4(subnet.IP.Mask(subnet.Mask))
	ones, _ := subnet.Mask.Size()
	size := uint32(1) << (32 - ones)
	return base + 2, base + size - 2
}

func (p *Pool) lock() (func(), error) {
	if err := os.MkdirAll(filepath.Join(p.Dir, "ips"), 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(p.Dir, "lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		f.Close()
		return nil, err
	}
	return func() { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN); f.Close() }, nil
}

func (p *Pool) path(ip net.IP) string { return filepath.Join(p.Dir, "ips", ip.String()) }

// Owners returns the addresses in use and their owners.
func (p *Pool) Owners() (map[string]net.IP, error) {
	entries, err := os.ReadDir(filepath.Join(p.Dir, "ips"))
	if errors.Is(err, os.ErrNotExist) {
		return map[string]net.IP{}, nil
	}
	if err != nil {
		return nil, err
	}
	out := map[string]net.IP{}
	for _, e := range entries {
		ip := net.ParseIP(e.Name())
		if ip == nil || !p.Subnet.Contains(ip) {
			continue
		}
		b, err := os.ReadFile(filepath.Join(p.Dir, "ips", e.Name()))
		if err != nil {
			return nil, err
		}
		out[strings.TrimSpace(string(b))] = ip.To4()
	}
	return out, nil
}

// Allocate gives owner an address, the same one again if it has one.
func (p *Pool) Allocate(owner string) (net.IP, error) {
	if err := CheckSubnet(p.Subnet); err != nil {
		return nil, err
	}
	if owner == "" || strings.ContainsAny(owner, "\n/") {
		return nil, fmt.Errorf("netid: bad owner %q", owner)
	}
	unlock, err := p.lock()
	if err != nil {
		return nil, err
	}
	defer unlock()
	owners, err := p.Owners()
	if err != nil {
		return nil, err
	}
	if ip, ok := owners[owner]; ok {
		return ip, nil
	}
	first, last := usable(p.Subnet)
	start := first
	if b, err := os.ReadFile(filepath.Join(p.Dir, "last")); err == nil {
		if v, ok := ip4(net.ParseIP(strings.TrimSpace(string(b)))); ok && v >= first && v < last {
			start = v + 1
		}
	}
	n := last - first + 1
	for i := uint32(0); i < n; i++ {
		v := first + (start-first+i)%n
		ip := make(net.IP, 4)
		binary.BigEndian.PutUint32(ip, v)
		f, err := os.OpenFile(p.path(ip), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if errors.Is(err, os.ErrExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		_, werr := f.WriteString(owner)
		if cerr := f.Close(); werr == nil {
			werr = cerr
		}
		if werr != nil {
			os.Remove(p.path(ip))
			return nil, werr
		}
		if err := os.WriteFile(filepath.Join(p.Dir, "last"), []byte(ip.String()), 0o600); err != nil {
			return nil, err
		}
		return ip, nil
	}
	return nil, fmt.Errorf("%w: %v", ErrExhausted, p.Subnet)
}

// Release frees owner's address; releasing nothing is not an error, since
// the runtime may call DEL more than once.
func (p *Pool) Release(owner string) error {
	unlock, err := p.lock()
	if err != nil {
		return err
	}
	defer unlock()
	owners, err := p.Owners()
	if err != nil {
		return err
	}
	if ip, ok := owners[owner]; ok {
		return os.Remove(p.path(ip))
	}
	return nil
}

// Retain releases every address whose owner is not in keep, and returns the
// owners released, sorted (the CNI GC command).
func (p *Pool) Retain(keep map[string]bool) ([]string, error) {
	unlock, err := p.lock()
	if err != nil {
		return nil, err
	}
	defer unlock()
	owners, err := p.Owners()
	if err != nil {
		return nil, err
	}
	var gone []string
	for o, ip := range owners {
		if !keep[o] {
			if err := os.Remove(p.path(ip)); err != nil {
				return gone, err
			}
			gone = append(gone, o)
		}
	}
	sort.Strings(gone)
	return gone, nil
}
