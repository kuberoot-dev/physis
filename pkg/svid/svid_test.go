package svid

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/spiffe/go-spiffe/v2/bundle/x509bundle"
	"github.com/spiffe/go-spiffe/v2/proto/spiffe/workload"
	"github.com/spiffe/go-spiffe/v2/spiffeid"
	"github.com/spiffe/go-spiffe/v2/spiffetls/tlsconfig"
	"github.com/spiffe/go-spiffe/v2/svid/x509svid"
	"github.com/spiffe/go-spiffe/v2/workloadapi"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"

	v1 "github.com/kuberoot-dev/physis/api/v1alpha1"
	"github.com/kuberoot-dev/physis/pkg/identity"
)

var td = spiffeid.RequireTrustDomainFromString("physis.test")

func key(t *testing.T) ed25519.PrivateKey {
	t.Helper()
	_, k, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func newCA(t *testing.T, domain spiffeid.TrustDomain) *CA {
	t.Helper()
	ca, err := NewCA(domain, 24*time.Hour, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return ca
}

// issue makes an SVID for sid with a fresh key, as Fetch does.
func issue(t *testing.T, ca *CA, sid spiffeid.ID, ttl time.Duration) *x509svid.SVID {
	t.Helper()
	k, err := NewKey()
	if err != nil {
		t.Fatal(err)
	}
	chain, err := ca.Issue(sid, k.Public(), ttl, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return &x509svid.SVID{ID: sid, Certificates: chain, PrivateKey: k}
}

func TestSPIFFEIDs(t *testing.T) {
	id := identity.Of(key(t))
	sub, err := SubstrateID(td, id)
	if err != nil {
		t.Fatal(err)
	}
	if want := "spiffe://physis.test/substrate/" + strings.TrimPrefix(id.String(), "physis:"); sub.String() != want {
		t.Fatalf("%s, want %s", sub, want)
	}
	if back, err := IdentityOf(sub); err != nil || back != id {
		t.Fatalf("back to %s: %v", back, err)
	}
	ag, _ := AgentID(td, id)
	if back, err := IdentityOf(ag); err != nil || back != id {
		t.Fatalf("agent id back: %v", err)
	}
	wl, err := WorkloadID(td, "team-a", "solve-1")
	if err != nil || wl.String() != "spiffe://physis.test/workload/team-a/solve-1" {
		t.Fatalf("%s %v", wl, err)
	}
	md, _ := MandateID(td, "team-a", "anna")
	for _, x := range []spiffeid.ID{wl, md, spiffeid.RequireFromString("spiffe://physis.test/substrate/nonsense"), spiffeid.RequireFromString("spiffe://physis.test/substrate/a/b")} {
		if _, err := IdentityOf(x); err == nil {
			t.Errorf("%s mapped to an identity", x)
		}
	}
}

// TestIssuedSVIDsVerifyWithGoSpiffe: go-spiffe's own verification accepts
// what the CA issues, and refuses another trust domain's, an expired one,
// one signed by another CA, and the CA certificate as a leaf.
func TestIssuedSVIDsVerifyWithGoSpiffe(t *testing.T) {
	ca := newCA(t, td)
	sid, _ := SubstrateID(td, identity.Of(key(t)))
	v := issue(t, ca, sid, time.Hour)
	got, chains, err := x509svid.Verify(v.Certificates, ca.Bundle())
	if err != nil || got != sid || len(chains) != 1 || !chains[0][len(chains[0])-1].Equal(ca.Cert) {
		t.Fatalf("go-spiffe: %s %v", got, err)
	}
	// The SVID with its key passes go-spiffe's own checks of a holder.
	cert, keyDER, err := v.MarshalRaw()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := x509svid.ParseRaw(cert, keyDER); err != nil {
		t.Fatalf("go-spiffe refuses the SVID and its key: %v", err)
	}
	if _, _, err := x509svid.Verify(v.Certificates, ca.Bundle(), x509svid.WithTime(time.Now().Add(2*time.Hour))); err == nil {
		t.Fatal("an expired SVID verified")
	}
	other := newCA(t, spiffeid.RequireTrustDomainFromString("other.test"))
	if _, _, err := x509svid.Verify(v.Certificates, other.Bundle()); err == nil {
		t.Fatal("verified against another trust domain's bundle")
	}
	rogue := newCA(t, td)
	if _, _, err := x509svid.Verify(issue(t, rogue, sid, time.Hour).Certificates, ca.Bundle()); err == nil {
		t.Fatal("an SVID of another CA of the same name verified")
	}
	if _, _, err := x509svid.Verify([]*x509.Certificate{ca.Cert}, ca.Bundle()); err == nil {
		t.Fatal("the CA certificate verified as an SVID")
	}
	if _, err := ca.Issue(spiffeid.RequireFromString("spiffe://other.test/substrate/x"), v.PrivateKey.Public(), time.Hour, time.Now()); err == nil {
		t.Fatal("issued outside the trust domain")
	}
	// Never beyond the CA itself.
	long := issue(t, ca, sid, 365*24*time.Hour)
	if long.Certificates[0].NotAfter.After(ca.Cert.NotAfter) {
		t.Fatal("an SVID outlives its CA")
	}
}

func TestCAPersists(t *testing.T) {
	dir := t.TempDir()
	a, err := LoadOrCreateCA(dir, td, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	b, err := LoadOrCreateCA(dir, td, time.Hour)
	if err != nil || !a.Cert.Equal(b.Cert) {
		t.Fatalf("reloaded another CA: %v", err)
	}
	if _, err := LoadOrCreateCA(dir, spiffeid.RequireTrustDomainFromString("other.test"), time.Hour); err == nil {
		t.Fatal("a CA of one trust domain loaded for another")
	}
	if fi, _ := os.Stat(filepath.Join(dir, "ca.key")); fi.Mode().Perm() != 0o600 {
		t.Fatalf("CA key mode %v", fi.Mode())
	}
}

// issuer starts a CA service whose authorizer lets substrates in subs have
// their SVIDs and claimant run workload ns/job.
func issuer(t *testing.T, ca *CA, subs map[identity.ID]bool, claimant identity.ID) (*Listener, identity.ID) {
	t.Helper()
	k := key(t)
	is := &Issuer{CA: ca, Key: k, TTL: 10 * time.Minute, Logf: t.Logf, Auth: AuthorizerFunc(func(_ context.Context, caller identity.ID, kind, ns, name string) error {
		switch kind {
		case KindSubstrate:
			if subs[caller] {
				return nil
			}
		case KindWorkload:
			if caller == claimant && ns == "ns" && name == "job" {
				return nil
			}
		}
		return errors.New("no")
	})}
	ln, err := is.Start("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	return ln, identity.Of(k)
}

// TestIssuerOverIdentityChannel: an agent proves its physis identity in
// the handshake and gets its substrate's SVID; it cannot get one it is not
// entitled to, and it refuses a CA that is not the identity it pinned.
func TestIssuerOverIdentityChannel(t *testing.T) {
	ca := newCA(t, td)
	agentKey, strangerKey := key(t), key(t)
	ln, caID := issuer(t, ca, map[identity.ID]bool{identity.Of(agentKey): true}, identity.Of(agentKey))
	ctx := context.Background()
	v, b, err := Fetch(ctx, agentKey, ln.Addr(), caID, td, KindSubstrate, "", "")
	if err != nil {
		t.Fatal(err)
	}
	want, _ := SubstrateID(td, identity.Of(agentKey))
	if v.ID != want || !b.HasX509Authority(ca.Cert) {
		t.Fatalf("issued %s", v.ID)
	}
	if left := time.Until(v.Certificates[0].NotAfter); left > 11*time.Minute || left < 9*time.Minute {
		t.Fatalf("SVID lives %s, want the issuer's 10 min", left)
	}
	if _, _, err := x509svid.Verify(v.Certificates, ca.Bundle()); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Fetch(ctx, agentKey, ln.Addr(), caID, td, KindWorkload, "ns", "job"); err != nil {
		t.Fatalf("workload SVID for the claimant: %v", err)
	}
	if _, _, err := Fetch(ctx, strangerKey, ln.Addr(), caID, td, KindSubstrate, "", ""); !errors.Is(err, ErrNotEntitled) {
		t.Fatalf("an unregistered identity got a substrate SVID: %v", err)
	}
	if _, _, err := Fetch(ctx, strangerKey, ln.Addr(), caID, td, KindWorkload, "ns", "job"); !errors.Is(err, ErrNotEntitled) {
		t.Fatalf("a substrate not running the problem got its SVID: %v", err)
	}
	if _, _, err := Fetch(ctx, agentKey, ln.Addr(), identity.Of(strangerKey), td, KindSubstrate, "", ""); !errors.Is(err, identity.ErrWrongPeer) {
		t.Fatalf("talked to a CA that is not the pinned identity: %v", err)
	}
	// A CSR whose key is Ed25519 would pass for a self-signed identity
	// certificate of that key: refused.
	is := &Issuer{CA: ca, Auth: AuthorizerFunc(func(context.Context, identity.ID, string, string, string) error { return nil })}
	csr, _ := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{}, key(t))
	if _, err := is.Issue(ctx, identity.Of(agentKey), &Request{Kind: KindSubstrate, CSR: csr}); err == nil {
		t.Fatal("issued an SVID over an Ed25519 key")
	}
}

// TestFilesForSpiffeHelperConsumers: the SVID, its key and the bundle are
// written as spiffe-helper writes them, go-spiffe loads them, and a
// rotation replaces them.
func TestFilesForSpiffeHelperConsumers(t *testing.T) {
	ca := newCA(t, td)
	sid, _ := SubstrateID(td, identity.Of(key(t)))
	src := NewSource()
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go src.WriteOnChange(ctx, dir, t.Logf)
	first := issue(t, ca, sid, time.Hour)
	src.Set("substrate", first, ca.Bundle())
	load := func() *x509svid.SVID {
		for range 200 {
			v, err := x509svid.Load(filepath.Join(dir, FileSVID), filepath.Join(dir, FileKey))
			if err == nil {
				return v
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal("files not written")
		return nil
	}
	v := load()
	b, err := x509bundle.Load(td, filepath.Join(dir, FileBundle))
	if err != nil {
		t.Fatal(err)
	}
	if got, _, err := x509svid.Verify(v.Certificates, b); err != nil || got != sid {
		t.Fatalf("written SVID: %s %v", got, err)
	}
	if fi, _ := os.Stat(filepath.Join(dir, FileKey)); fi.Mode().Perm() != 0o600 {
		t.Fatalf("key file mode %v", fi.Mode())
	}
	second := issue(t, ca, sid, time.Hour)
	src.Set("substrate", second, ca.Bundle())
	for range 200 {
		if v := load(); v.Certificates[0].Equal(second.Certificates[0]) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("rotation did not replace the files")
}

// TestKeepRenewsAtHalfLife: Keep renews before expiry and drops the SVID
// when its context ends.
func TestKeepRenewsAtHalfLife(t *testing.T) {
	ca := newCA(t, td)
	sid, _ := SubstrateID(td, identity.Of(key(t)))
	src := NewSource()
	var n atomic.Int32
	fetch := func(context.Context) (*x509svid.SVID, *x509bundle.Bundle, error) {
		n.Add(1)
		return issue(t, ca, sid, 2*time.Second+30*time.Second), ca.Bundle(), nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { src.Keep(ctx, "substrate", fetch, t.Logf); close(done) }()
	// NotBefore is 30 s in the past, so half the life is already gone
	// after one second of the 2 s left: a renewal comes within ~1 s.
	deadline := time.Now().Add(5 * time.Second)
	for n.Load() < 2 && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if n.Load() < 2 {
		t.Fatalf("renewed %d times", n.Load()-1)
	}
	cancel()
	<-done
	if len(src.SVIDs()) != 0 {
		t.Fatal("SVID kept after its keeper stopped")
	}
}

// TestWorkloadAPIInteropWithGoSpiffe: go-spiffe's Workload API client
// fetches the SVIDs and the bundle from the agent's socket, verifies them,
// and sees a rotation; a call without the security header is refused.
func TestWorkloadAPIInteropWithGoSpiffe(t *testing.T) {
	ca := newCA(t, td)
	sub, _ := SubstrateID(td, identity.Of(key(t)))
	wl, _ := WorkloadID(td, "ns", "job")
	src := NewSource()
	src.Set("substrate", issue(t, ca, sub, time.Hour), ca.Bundle())
	src.Set("workload/ns/job", issue(t, ca, wl, time.Hour), nil)
	sock := shortSocket(t)
	gs, err := ServeWorkloadAPI(sock, src)
	if err != nil {
		t.Fatal(err)
	}
	defer gs.Stop()
	if fi, _ := os.Stat(sock); fi.Mode().Perm() != 0o600 {
		t.Fatalf("socket mode %v", fi.Mode())
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	addr := workloadapi.WithAddr("unix://" + sock)
	svids, err := workloadapi.FetchX509SVIDs(ctx, addr)
	if err != nil {
		t.Fatal(err)
	}
	if len(svids) != 2 || svids[0].ID != sub || svids[1].ID != wl {
		t.Fatalf("SVIDs %v", svids)
	}
	bundles, err := workloadapi.FetchX509Bundles(ctx, addr)
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range svids {
		if got, _, err := x509svid.Verify(v.Certificates, bundles); err != nil || got != v.ID {
			t.Fatalf("go-spiffe verify of %s: %v", v.ID, err)
		}
	}
	// A watching client (as a proxy keeps one) sees the rotation.
	xs, err := workloadapi.NewX509Source(ctx, workloadapi.WithClientOptions(addr))
	if err != nil {
		t.Fatal(err)
	}
	defer xs.Close()
	rotated := issue(t, ca, sub, time.Hour)
	src.Set("substrate", rotated, nil)
	for range 200 {
		if v, err := xs.GetX509SVID(); err == nil && v.Certificates[0].Equal(rotated.Certificates[0]) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if v, _ := xs.GetX509SVID(); !v.Certificates[0].Equal(rotated.Certificates[0]) {
		t.Fatal("the watching client did not get the rotated SVID")
	}
	// Without the header the Workload API answers InvalidArgument.
	cc, err := grpc.NewClient("unix://"+sock, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	defer cc.Close()
	stream, err := workload.NewSpiffeWorkloadAPIClient(cc).FetchX509SVID(ctx, &workload.X509SVIDRequest{})
	if err == nil {
		_, err = stream.Recv()
	}
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("no header: %v", err)
	}
}

// node is an in-process identity endpoint holding one object.
func node(t *testing.T, peers identity.PeerMapper, known ...identity.ID) (*identity.Server, ed25519.PrivateKey) {
	t.Helper()
	k := key(t)
	store := &identity.MemStore{}
	store.Put("ds", &identity.Object{Data: []byte("the dataset")})
	dir := identity.DirectoryFunc(func(context.Context) ([]identity.Record, error) {
		recs := []identity.Record{{ID: identity.Of(k), Substrate: "server", Zone: "DE", Jurisdiction: "EU"}}
		for i, id := range known {
			recs = append(recs, identity.Record{ID: id, Substrate: "peer-" + string(rune('a'+i)), Zone: "DE", Jurisdiction: "EU"})
		}
		return recs, nil
	})
	return &identity.Server{Key: k, Zone: "DE", Store: store, Resolver: &identity.Resolver{Dir: dir}, Peers: peers, Logf: t.Logf}, k
}

func get(t *testing.T, cfg *tls.Config, addr string) (int, string) {
	t.Helper()
	hc := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{TLSClientConfig: cfg}}
	resp, err := hc.Get("https://" + addr + "/physis/v1/objects/ds")
	if err != nil {
		return 0, err.Error()
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// TestIdentityEndpointAcceptsSVIDPeers: a peer that presents the SVID of a
// registered substrate in the identity handshake is that substrate; an
// SVID of a workload, of another CA, or of an unregistered identity gets
// nothing.
func TestIdentityEndpointAcceptsSVIDPeers(t *testing.T) {
	ca := newCA(t, td)
	peer := identity.Of(key(t))
	srv, srvKey := node(t, Mapper(ca.Bundle()), peer)
	ln, err := srv.Start("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	// A mesh client: it presents its SVID and pins the server's physis
	// identity the way identity.Client does.
	client := func(v *x509svid.SVID) *tls.Config {
		cert, keyDER, _ := v.MarshalRaw()
		sv, _ := x509svid.ParseRaw(cert, keyDER)
		return &tls.Config{MinVersion: tls.VersionTLS13, InsecureSkipVerify: true,
			Certificates: []tls.Certificate{{Certificate: [][]byte{cert}, PrivateKey: sv.PrivateKey}},
			VerifyConnection: func(cs tls.ConnectionState) error {
				got, err := identity.PeerOf(&cs)
				if err != nil || got != identity.Of(srvKey) {
					return identity.ErrWrongPeer
				}
				return nil
			}}
	}
	sid, _ := SubstrateID(td, peer)
	if code, body := get(t, client(issue(t, ca, sid, time.Hour)), ln.Addr()); code != http.StatusOK || body != "the dataset" {
		t.Fatalf("SVID peer: %d %s", code, body)
	}
	wl, _ := WorkloadID(td, "ns", "job")
	if code, _ := get(t, client(issue(t, ca, wl, time.Hour)), ln.Addr()); code == http.StatusOK {
		t.Fatal("a workload SVID was served as a substrate")
	}
	if code, _ := get(t, client(issue(t, newCA(t, td), sid, time.Hour)), ln.Addr()); code == http.StatusOK {
		t.Fatal("an SVID of another CA was accepted")
	}
	stranger, _ := SubstrateID(td, identity.Of(key(t)))
	if code, _ := get(t, client(issue(t, ca, stranger, time.Hour)), ln.Addr()); code != http.StatusForbidden {
		t.Fatalf("an unregistered identity's SVID: %d", code)
	}
}

// TestClientAcceptsSVIDServer: a physis client asked to fetch from
// identity X accepts a server that presents X's substrate SVID when it
// trusts the bundle, and refuses it otherwise or when the SVID names
// another identity.
func TestClientAcceptsSVIDServer(t *testing.T) {
	ca := newCA(t, td)
	clientKey := key(t)
	srv, srvKey := node(t, nil, identity.Of(clientKey))
	serve := func(sid spiffeid.ID) string {
		v := issue(t, ca, sid, time.Hour)
		cert, keyDER, _ := v.MarshalRaw()
		sv, _ := x509svid.ParseRaw(cert, keyDER)
		cfg, err := identity.ServerTLS(srvKey)
		if err != nil {
			t.Fatal(err)
		}
		cfg.Certificates = []tls.Certificate{{Certificate: [][]byte{cert}, PrivateKey: sv.PrivateKey}}
		ln, err := tls.Listen("tcp", "127.0.0.1:0", cfg)
		if err != nil {
			t.Fatal(err)
		}
		hs := &http.Server{Handler: srv.Handler()}
		go hs.Serve(ln)
		t.Cleanup(func() { hs.Close() })
		return ln.Addr().String()
	}
	srvSID, _ := SubstrateID(td, identity.Of(srvKey))
	good := serve(srvSID)
	wrongSID, _ := SubstrateID(td, identity.Of(key(t)))
	wrong := serve(wrongSID)
	fetch := func(addr string, peers identity.PeerMapper) error {
		dir := identity.DirectoryFunc(func(context.Context) ([]identity.Record, error) {
			return []identity.Record{
				{ID: identity.Of(srvKey), Substrate: "server", Zone: "DE", Jurisdiction: "EU", Endpoints: []v1.Endpoint{{Transport: v1.TransportHTTPS, Address: addr}}},
				{ID: identity.Of(clientKey), Substrate: "client", Zone: "DE", Jurisdiction: "EU"},
			}, nil
		})
		c := &identity.Client{Key: clientKey, Resolver: &identity.Resolver{Dir: dir}, Peers: peers, Attempts: 1, Backoff: time.Millisecond}
		f, err := c.Fetch(context.Background(), identity.Of(srvKey), "ds")
		if err == nil && string(f.Data) != "the dataset" {
			return errors.New("other bytes")
		}
		return err
	}
	if err := fetch(good, Mapper(ca.Bundle())); err != nil {
		t.Fatalf("SVID server with the bundle: %v", err)
	}
	if err := fetch(good, nil); err == nil {
		t.Fatal("an SVID server was accepted without a bundle")
	}
	if err := fetch(wrong, Mapper(ca.Bundle())); err == nil {
		t.Fatal("an SVID naming another identity was accepted")
	}
}

// TestSVIDListenerWithGoSpiffeTLS: both ends configured with go-spiffe's
// tlsconfig, as a mesh would be: the client authorizes the server's
// substrate SPIFFE ID, the server maps the client's SVID back to its
// physis identity and serves it by policy.
func TestSVIDListenerWithGoSpiffeTLS(t *testing.T) {
	ca := newCA(t, td)
	peer := identity.Of(key(t))
	srv, srvKey := node(t, nil, peer)
	srvSID, _ := SubstrateID(td, identity.Of(srvKey))
	src := NewSource()
	src.Set("substrate", issue(t, ca, srvSID, time.Hour), ca.Bundle())
	ln, err := ServeSVID(srv, "127.0.0.1:0", src, td)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	peerSID, _ := SubstrateID(td, peer)
	cfg := tlsconfig.MTLSClientConfig(issue(t, ca, peerSID, time.Hour), ca.Bundle(), tlsconfig.AuthorizeID(srvSID))
	if code, body := get(t, cfg, ln.Addr()); code != http.StatusOK || body != "the dataset" {
		t.Fatalf("mesh client: %d %s", code, body)
	}
	// A client expecting another server identity refuses this one.
	other, _ := SubstrateID(td, identity.Of(key(t)))
	if code, _ := get(t, tlsconfig.MTLSClientConfig(issue(t, ca, peerSID, time.Hour), ca.Bundle(), tlsconfig.AuthorizeID(other)), ln.Addr()); code != 0 {
		t.Fatal("the client accepted a server it did not authorize")
	}
	// A client with a self-signed physis certificate is not a SPIFFE peer.
	cert := tlsSelfSigned(t)
	plain := &tls.Config{InsecureSkipVerify: true, Certificates: []tls.Certificate{cert}}
	if code, _ := get(t, plain, ln.Addr()); code != 0 {
		t.Fatal("a client without an SVID was served on the SVID listener")
	}
}

// shortSocket is a socket path short enough for sun_path (104 bytes on
// macOS), which the test's temporary directory may not be.
func shortSocket(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if len(dir) > 80 {
		var err error
		if dir, err = os.MkdirTemp("/tmp", "svid"); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.RemoveAll(dir) })
	}
	return filepath.Join(dir, "agent.sock")
}

func tlsSelfSigned(t *testing.T) tls.Certificate {
	t.Helper()
	cfg, err := identity.ClientTLS(key(t), identity.ID{})
	if err != nil {
		t.Fatal(err)
	}
	return cfg.Certificates[0]
}
