package netid

import (
	"strings"
	"testing"
)

// TestPrefixesDoNotOverlap: the source check sends everything entering
// through an interface that matches the pod prefix to the per-pod rules, so
// the tunnel must not match it. An earlier prefix "phy" matched "physis-wg"
// and dropped all traffic from other nodes; the two-machine stand found it.
func TestPrefixesDoNotOverlap(t *testing.T) {
	if strings.HasPrefix(TunnelDevice, HostVethPrefix) {
		t.Fatalf("tunnel %q matches the pod prefix %q*", TunnelDevice, HostVethPrefix)
	}
}
