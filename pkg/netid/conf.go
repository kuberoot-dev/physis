package netid

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/containernetworking/cni/pkg/types"
)

// Names shared by the plugin, the node daemon and the rules they make.
const (
	PluginType = "physis-cni"
	// DefaultDataDir holds the address pool and the pod records.
	DefaultDataDir = "/var/lib/physis-net"
	// DefaultMTU leaves room for WireGuard (60 bytes over IPv4, 80 over
	// IPv6) on a 1500-byte underlay.
	DefaultMTU = 1420
	// TunnelDevice carries pod traffic between nodes.
	TunnelDevice = "physis-wg"
	// HostVethPrefix starts the name of every pod's host-side interface, so
	// rules can tell traffic from pods by its interface.
	HostVethPrefix = "phv"
	// PodGateway is the next hop a pod is given: a link-local address
	// answered by the host side of its veth through a static neighbour
	// entry, so no address of the node's range is spent on gateways.
	PodGateway = "169.254.1.1"
)

// SupportedVersions are the CNI spec versions the plugin speaks.
var SupportedVersions = []string{"1.0.0", "1.1.0"}

// NetConf is the plugin's configuration in the network list.
type NetConf struct {
	types.NetConf
	// Subnet is the node's pod range (written by physis-netd from
	// Node.spec.podCIDR).
	Subnet  string `json:"subnet"`
	DataDir string `json:"dataDir,omitempty"`
	MTU     int    `json:"mtu,omitempty"`
}

// ParseConf reads and checks the plugin configuration.
func ParseConf(b []byte) (*NetConf, *net.IPNet, error) {
	c := &NetConf{}
	if err := json.Unmarshal(b, c); err != nil {
		return nil, nil, fmt.Errorf("netid: configuration: %w", err)
	}
	if !slices.Contains(SupportedVersions, c.CNIVersion) {
		return nil, nil, fmt.Errorf("netid: cniVersion %q not supported, want one of %v", c.CNIVersion, SupportedVersions)
	}
	if c.Type != PluginType {
		return nil, nil, fmt.Errorf("netid: configuration of type %q, want %q", c.Type, PluginType)
	}
	_, subnet, err := net.ParseCIDR(c.Subnet)
	if err != nil {
		return nil, nil, fmt.Errorf("netid: subnet %q: %w", c.Subnet, err)
	}
	if err := CheckSubnet(subnet); err != nil {
		return nil, nil, err
	}
	if c.DataDir == "" {
		c.DataDir = DefaultDataDir
	}
	if !filepath.IsAbs(c.DataDir) {
		return nil, nil, fmt.Errorf("netid: dataDir %q is not absolute", c.DataDir)
	}
	if c.MTU == 0 {
		c.MTU = DefaultMTU
	}
	if c.MTU < 576 || c.MTU > 9000 {
		return nil, nil, fmt.Errorf("netid: mtu %d out of 576..9000", c.MTU)
	}
	return c, subnet, nil
}

// NetworkList is the configuration file physis-netd writes into the
// runtime's CNI directory once the node has its range.
func NetworkList(subnet *net.IPNet, dataDir string, mtu int) []byte {
	b, _ := json.MarshalIndent(map[string]any{
		"cniVersion": "1.1.0",
		"name":       "physis",
		"plugins": []map[string]any{{
			"type": PluginType, "subnet": subnet.String(), "dataDir": dataDir, "mtu": mtu,
		}},
	}, "", "  ")
	return append(b, '\n')
}

// K8sArgs are the pod coordinates the kubelet passes in CNI_ARGS.
type K8sArgs struct {
	types.CommonArgs
	K8S_POD_NAMESPACE          types.UnmarshallableString //nolint:revive // the names are the protocol's
	K8S_POD_NAME               types.UnmarshallableString //nolint:revive
	K8S_POD_UID                types.UnmarshallableString //nolint:revive
	K8S_POD_INFRA_CONTAINER_ID types.UnmarshallableString //nolint:revive
}

// PodRecord is what the plugin writes for every attachment: which pod an
// address and a host interface belong to. physis-netd reads the records of
// its node to tie each local address to exactly one interface (a pod cannot
// send from another's address) and to the pod whose identity it carries.
type PodRecord struct {
	ContainerID string    `json:"containerID"`
	IfName      string    `json:"ifName"`
	Netns       string    `json:"netns"`
	IP          string    `json:"ip"`
	HostVeth    string    `json:"hostVeth"`
	Namespace   string    `json:"namespace,omitempty"`
	Pod         string    `json:"pod,omitempty"`
	PodUID      string    `json:"podUID,omitempty"`
	Created     time.Time `json:"created"`
}

// Owner is the attachment's key in the pool: container and interface.
func Owner(containerID, ifName string) string { return containerID + ":" + ifName }

// HostVethName is the host side of an attachment's veth: the prefix and a
// hash of the owner, within the kernel's 15 characters.
func HostVethName(containerID, ifName string) string {
	h := sha256.Sum256([]byte(Owner(containerID, ifName)))
	return HostVethPrefix + hex.EncodeToString(h[:])[:11]
}

func recordPath(dataDir, owner string) string {
	return filepath.Join(dataDir, "pods", strings.NewReplacer("/", "_", ":", "_").Replace(owner)+".json")
}

// WriteRecord stores a record, atomically.
func WriteRecord(dataDir string, r PodRecord) error {
	if err := os.MkdirAll(filepath.Join(dataDir, "pods"), 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	p := recordPath(dataDir, Owner(r.ContainerID, r.IfName))
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

// ReadRecord loads one attachment's record.
func ReadRecord(dataDir, containerID, ifName string) (PodRecord, error) {
	var r PodRecord
	b, err := os.ReadFile(recordPath(dataDir, Owner(containerID, ifName)))
	if err != nil {
		return r, err
	}
	return r, json.Unmarshal(b, &r)
}

// RemoveRecord deletes a record; a missing one is not an error.
func RemoveRecord(dataDir, containerID, ifName string) error {
	err := os.Remove(recordPath(dataDir, Owner(containerID, ifName)))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

// ReadRecords loads every record of the node, sorted by address. Records
// that do not parse are skipped: a half-written file never names an address.
func ReadRecords(dataDir string) ([]PodRecord, error) {
	entries, err := os.ReadDir(filepath.Join(dataDir, "pods"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []PodRecord
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dataDir, "pods", e.Name()))
		if err != nil {
			return nil, err
		}
		var r PodRecord
		if json.Unmarshal(b, &r) != nil || net.ParseIP(r.IP) == nil {
			continue
		}
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].IP < out[j].IP })
	return out, nil
}
