package identity

import (
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/quic-go/quic-go"
	"github.com/quic-go/quic-go/http3"

	v1 "github.com/kuberoot-dev/physis/api/v1alpha1"
)

// A transport carries the chunks of a named object from one identity to
// another. Every transport authenticates the peer's identity key before the
// first byte and keeps the transfer protocol the same: ranged reads of a
// named object, announced by its content digest, resumable from any offset.
// What differs is the wire:
//
//   - https: HTTP/1.1 over TLS 1.3 over TCP, the original channel;
//   - mptcp: the same over Multipath TCP when the kernel negotiates it, and
//     plain TCP otherwise (the result says which one happened);
//   - quic: HTTP/3 over QUIC, TLS 1.3 keyed by the same identity, ALPN h3,
//     0-RTT off, one QUIC stream per chunk;
//   - homa: the Homa kernel transport, one RPC per chunk, inside an
//     identity-keyed session (rpc.go, homa_linux.go).
//
// Which one a transfer uses is decided per pair of substrates (choose.go).

// Transport is one way of dialling an identity.
type Transport interface {
	// Name is the endpoint transport it dials (v1.Transport*).
	Name() string
	// Available is nil when this host can use the transport now.
	Available() error
	open(ctx context.Context, c *Client, addr string, want ID) (session, error)
}

// session is an authenticated channel to one identity at one address.
type session interface {
	// chunk reads at most one chunk of name from offset on and returns the
	// bytes, the size of the whole object and its digest. Errors wrapped in
	// permanent come from the authenticated peer and are final.
	chunk(ctx context.Context, name string, offset int64, digest string) ([]byte, int64, string, error)
	// via is the transport the session actually runs on.
	via() string
	close()
}

// TCP is HTTP/1.1 over TLS 1.3 over TCP.
func TCP() Transport { return tcpTransport{} }

// MPTCP is TCP with Multipath TCP requested on the socket. Go asks the
// kernel for MPTCP and silently uses plain TCP where the kernel, the system
// or the peer does not support it; the session reports which one it got.
func MPTCP() Transport { return tcpTransport{multipath: true} }

// QUIC is HTTP/3 over QUIC.
func QUIC() Transport { return quicTransport{} }

// DefaultTransports are all transports this package implements. Selection
// skips those not Available on this host.
func DefaultTransports() []Transport { return []Transport{TCP(), MPTCP(), QUIC(), Homa()} }

type tcpTransport struct{ multipath bool }

func (t tcpTransport) Name() string {
	if t.multipath {
		return v1.TransportMPTCP
	}
	return v1.TransportHTTPS
}

func (t tcpTransport) Available() error {
	if t.multipath {
		return mptcpAvailable()
	}
	return nil
}

func (t tcpTransport) open(_ context.Context, c *Client, addr string, want ID) (session, error) {
	tc, err := clientTLS(c.Key, want, c.Peers)
	if err != nil {
		return nil, err
	}
	s := &httpSession{c: c, addr: addr, name: v1.TransportHTTPS}
	d := &net.Dialer{Timeout: c.DialTimeout}
	if t.multipath {
		d.SetMultipathTCP(true)
		s.multipath = &atomic.Bool{}
	}
	tr := &http.Transport{
		ResponseHeaderTimeout: time.Minute,
		DialTLSContext: func(ctx context.Context, network, a string) (net.Conn, error) {
			raw, err := d.DialContext(ctx, network, a)
			if err != nil {
				return nil, err
			}
			if s.multipath != nil {
				on := false
				if tcp, ok := raw.(*net.TCPConn); ok {
					on, _ = tcp.MultipathTCP()
				}
				s.multipath.Store(on)
			}
			conn := tls.Client(raw, tc)
			if err := conn.HandshakeContext(ctx); err != nil {
				raw.Close()
				return nil, err
			}
			return conn, nil
		},
	}
	s.hc, s.done = &http.Client{Transport: tr}, tr.CloseIdleConnections
	return s, nil
}

// MultipathTCP reports whether a connection runs over Multipath TCP: true
// only when the kernel negotiated it with the peer. A TLS connection is
// looked through.
func MultipathTCP(conn net.Conn) bool {
	if tc, ok := conn.(*tls.Conn); ok {
		conn = tc.NetConn()
	}
	tcp, ok := conn.(*net.TCPConn)
	if !ok {
		return false
	}
	on, err := tcp.MultipathTCP()
	return err == nil && on
}

// httpSession is a session on HTTP semantics: https, mptcp and quic share
// the ranged GET of fetch.go and the handler of serve.go.
type httpSession struct {
	c    *Client
	hc   *http.Client
	addr string
	name string
	// multipath is set for mptcp sessions: whether the last connection
	// negotiated MPTCP.
	multipath *atomic.Bool
	done      func()
}

func (s *httpSession) chunk(ctx context.Context, name string, offset int64, digest string) ([]byte, int64, string, error) {
	return s.c.chunk(ctx, s.hc, s.addr, name, offset, digest)
}

func (s *httpSession) via() string {
	if s.multipath != nil && s.multipath.Load() {
		return v1.TransportMPTCP
	}
	return s.name
}

func (s *httpSession) close() { s.done() }

type quicTransport struct{}

func (quicTransport) Name() string     { return v1.TransportQUIC }
func (quicTransport) Available() error { return nil }

// quicConfig is shared by both ends. 0-RTT is off: early data can be
// replayed by anyone on the path, and a fetch gains nothing from saving one
// round trip on a transfer of megabytes. The client also keeps no session
// tickets, so every connection is a full handshake signed anew.
func quicConfig(handshake time.Duration) *quic.Config {
	return &quic.Config{
		HandshakeIdleTimeout: handshake,
		MaxIdleTimeout:       time.Minute,
		KeepAlivePeriod:      15 * time.Second,
		Allow0RTT:            false,
	}
}

func (quicTransport) open(_ context.Context, c *Client, addr string, want ID) (session, error) {
	tc, err := clientTLS(c.Key, want, c.Peers)
	if err != nil {
		return nil, err
	}
	tc.NextProtos = []string{http3.NextProtoH3}
	// quic-go reports a failed VerifyConnection as a TLS alert; keep our
	// error so a wrong peer is recognised as ErrWrongPeer.
	var refused atomic.Pointer[error]
	verify := tc.VerifyConnection
	tc.VerifyConnection = func(cs tls.ConnectionState) error {
		err := verify(cs)
		if err != nil {
			refused.Store(&err)
		}
		return err
	}
	tr := &http3.Transport{
		TLSClientConfig: tc,
		QUICConfig:      quicConfig(c.DialTimeout),
		// DialAddr, not DialAddrEarly: no 0-RTT.
		Dial: func(ctx context.Context, a string, tlsCfg *tls.Config, cfg *quic.Config) (*quic.Conn, error) {
			conn, err := quic.DialAddr(ctx, a, tlsCfg, cfg)
			if err != nil {
				if e := refused.Load(); e != nil {
					return nil, *e
				}
			}
			return conn, err
		},
	}
	return &httpSession{c: c, hc: &http.Client{Transport: tr}, addr: addr, name: v1.TransportQUIC,
		done: func() { tr.Close() }}, nil
}

// sessions holds the sessions of one fetch, one per transport and address,
// and the failures of each transport, which demote it.
type sessions struct {
	c      *Client
	want   ID
	open   map[Candidate]session
	failed map[string]int
}

func newSessions(c *Client, want ID) *sessions {
	return &sessions{c: c, want: want, open: map[Candidate]session{}, failed: map[string]int{}}
}

// next is the candidate to try now: the most preferred among those that
// failed least. ok is false when there is no candidate.
func (s *sessions) next(cands []Candidate) (Candidate, bool) {
	if len(cands) == 0 {
		return Candidate{}, false
	}
	best := 0
	for i := range cands {
		if s.failed[cands[i].Transport] < s.failed[cands[best].Transport] {
			best = i
		}
	}
	return cands[best], true
}

func (s *sessions) get(ctx context.Context, cand Candidate) (session, error) {
	if sess, ok := s.open[cand]; ok {
		return sess, nil
	}
	t := s.c.transport(cand.Transport)
	if t == nil {
		return nil, fmt.Errorf("identity: no transport %s", cand.Transport)
	}
	sess, err := t.open(ctx, s.c, cand.Address, s.want)
	if err != nil {
		return nil, err
	}
	s.open[cand] = sess
	return sess, nil
}

// fail closes the session of a failed candidate and demotes its transport;
// it reports whether the next attempt will use another transport.
func (s *sessions) fail(cand Candidate, cands []Candidate) bool {
	if sess, ok := s.open[cand]; ok {
		sess.close()
		delete(s.open, cand)
	}
	s.failed[cand.Transport]++
	nxt, _ := s.next(cands)
	return nxt.Transport != cand.Transport
}

func (s *sessions) closeAll() {
	for _, sess := range s.open {
		sess.close()
	}
}

// transports returns the client's transports.
func (c *Client) transports() []Transport {
	if c.Transports != nil {
		return c.Transports
	}
	return defaultTransports()
}

var (
	defaultOnce sync.Once
	defaultSet  []Transport
)

// defaultTransports is DefaultTransports, made once.
func defaultTransports() []Transport {
	defaultOnce.Do(func() { defaultSet = DefaultTransports() })
	return defaultSet
}

func (c *Client) transport(name string) Transport {
	for _, t := range c.transports() {
		if t.Name() == name {
			return t
		}
	}
	return nil
}

// dialable returns the names of the client's transports usable here, and
// for the others why not.
func (c *Client) dialable() ([]string, map[string]error) {
	var ok []string
	why := map[string]error{}
	for _, t := range c.transports() {
		if err := t.Available(); err != nil {
			why[t.Name()] = err
			continue
		}
		if !slices.Contains(ok, t.Name()) {
			ok = append(ok, t.Name())
		}
	}
	return ok, why
}
