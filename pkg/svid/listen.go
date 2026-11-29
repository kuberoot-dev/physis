package svid

import (
	"crypto/tls"
	"io"
	"log"
	"net"
	"net/http"
	"time"

	"github.com/spiffe/go-spiffe/v2/spiffeid"
	"github.com/spiffe/go-spiffe/v2/spiffetls/tlsconfig"

	"github.com/kuberoot-dev/physis/pkg/identity"
)

// ServeSVID serves an identity endpoint's objects on a second listener
// that speaks plain SPIFFE mutual TLS: it presents the agent's current
// SVID, and accepts only clients whose SVID verifies against the bundle
// and belongs to the trust domain (go-spiffe's tlsconfig, as a mesh
// proxy would configure it). The caller's SVID is mapped back to its
// physis identity (Mapper) and served under the same policy as the
// identity channel, so a mesh client named spiffe://td/substrate/<addr>
// is treated exactly as the substrate <addr>.
func ServeSVID(srv *identity.Server, addr string, src *Source, td spiffeid.TrustDomain) (*Listener, error) {
	if srv.Peers == nil {
		srv.Peers = Mapper(src)
	}
	cfg := tlsconfig.MTLSServerConfig(src, src, tlsconfig.AuthorizeMemberOf(td))
	cfg.MinVersion = tls.VersionTLS13
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, err
	}
	hs := &http.Server{Handler: srv.Handler(), ReadHeaderTimeout: 10 * time.Second, ErrorLog: log.New(io.Discard, "", 0)}
	go hs.Serve(tls.NewListener(ln, cfg))
	return &Listener{srv: hs, ln: ln}, nil
}
