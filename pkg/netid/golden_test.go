package netid

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var update = flag.Bool("update", false, "rewrite the golden files in testdata")

func golden(t *testing.T, name, got string) {
	t.Helper()
	p := filepath.Join("testdata", name)
	if *update {
		if err := os.WriteFile(p, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("%v (run go test ./pkg/netid -update)", err)
	}
	if string(want) != got {
		t.Errorf("%s differs from the golden file; diff:\n%s", name, diff(string(want), got))
	}
}

// diff is a minimal line diff for test failures.
func diff(a, b string) string {
	al, bl := strings.Split(a, "\n"), strings.Split(b, "\n")
	var out strings.Builder
	for i := 0; i < len(al) || i < len(bl); i++ {
		var x, y string
		if i < len(al) {
			x = al[i]
		}
		if i < len(bl) {
			y = bl[i]
		}
		if x != y {
			fmt.Fprintf(&out, "%4d - %s\n%4d + %s\n", i+1, x, i+1, y)
		}
	}
	return out.String()
}

// summary prints what Compute decided, in words, for the golden file.
func summary(d Desired) string {
	var b strings.Builder
	b.WriteString("bindings:\n")
	for _, x := range d.Bindings {
		fmt.Fprintf(&b, "  %s ready=%v\n", x, x.Ready)
	}
	b.WriteString("services:\n")
	for _, s := range d.Services {
		fmt.Fprintf(&b, "  %s %v:%d nodePort=%d ->", s.Key(), s.ClusterIPs, s.Port, s.NodePort)
		for _, e := range s.Endpoints {
			fmt.Fprintf(&b, " %s:%d", e.IP, e.Port)
		}
		b.WriteString("\n")
	}
	b.WriteString("policies:\n")
	for _, s := range d.Subjects {
		fmt.Fprintf(&b, "  %s holds %v admits %v anonymous=%v\n", s.Identity, s.Addresses, s.Peers, s.Anonymous)
		for _, r := range s.Refused {
			fmt.Fprintf(&b, "    refuses %s: %s\n", r.Peer, r.Reason)
		}
		if s.Conflict != "" {
			fmt.Fprintf(&b, "    closed: %s\n", s.Conflict)
		}
	}
	b.WriteString("tunnel peers:\n")
	for _, p := range d.Peers {
		fmt.Fprintf(&b, "  %s %s key=%s endpoint=%s allowed=%v\n", p.Node, p.Identity, p.PublicKey, p.Endpoint, p.AllowedIPs)
	}
	b.WriteString("problems:\n")
	for _, p := range d.Problems {
		fmt.Fprintf(&b, "  %s\n", p)
	}
	return b.String()
}

// TestGoldenCluster computes node-a's network from a cluster dump: the
// fixture is written as YAML (testdata/cluster.yaml, which "physis-netd
// render" also reads), loaded back, and the decision and the nftables
// script are compared with the golden files.
func TestGoldenCluster(t *testing.T) {
	y := fixtureYAML(t, fixture(t))
	golden(t, "cluster.yaml", y)
	s, err := LoadState([]byte(y))
	if err != nil {
		t.Fatal(err)
	}
	d := Compute(s, nil)
	golden(t, "cluster.summary", summary(d))
	golden(t, "cluster.nft", d.Rules)
	tc := TunnelConfig{PrivateKey: WireGuardPrivate(key("node-a")), ListenPort: DefaultTunnelPort, Peers: d.Peers}
	golden(t, "cluster.uapi", tc.UAPI())
}
