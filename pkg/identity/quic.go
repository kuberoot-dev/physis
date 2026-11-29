package identity

import (
	"net"
	"time"

	"github.com/quic-go/quic-go"
	"github.com/quic-go/quic-go/http3"
)

// QUICListener is a running QUIC endpoint.
type QUICListener struct {
	srv *http3.Server
	ln  *quic.Listener
	pc  net.PacketConn
}

// Addr is the UDP address the listener is bound to.
func (l *QUICListener) Addr() string { return l.pc.LocalAddr().String() }

// Close stops the listener and drops its connections.
func (l *QUICListener) Close() error {
	l.srv.Close()
	l.ln.Close()
	return l.pc.Close()
}

// StartQUIC serves the direct channel over HTTP/3 on UDP addr: the same
// handler, the same policy and the same identity check as Start. TLS 1.3 is
// part of QUIC; the certificate is the identity key's, the client's is
// required, ALPN is h3, session tickets are off and 0-RTT is refused, so
// every connection is a full handshake in which both sides sign. Every
// ranged request is its own QUIC stream, so a lost packet delays one chunk,
// not all of them.
func (s *Server) StartQUIC(addr string) (*QUICListener, error) {
	cfg, err := serverTLS(s.Key, s.Peers)
	if err != nil {
		return nil, err
	}
	cfg.NextProtos = []string{http3.NextProtoH3}
	cfg.SessionTicketsDisabled = true
	pc, err := net.ListenPacket("udp", addr)
	if err != nil {
		return nil, err
	}
	ln, err := quic.Listen(pc, cfg, quicConfig(10*time.Second))
	if err != nil {
		pc.Close()
		return nil, err
	}
	srv := &http3.Server{Handler: s.Handler(), IdleTimeout: time.Minute}
	go srv.ServeListener(ln)
	return &QUICListener{srv: srv, ln: ln, pc: pc}, nil
}
