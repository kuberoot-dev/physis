package identity

import (
	"context"
	"errors"

	v1 "github.com/kuberoot-dev/physis/api/v1alpha1"
)

// Homa is a transport for remote procedure calls inside a data centre
// (Ousterhout et al., "Homa: A Receiver-Driven Low-Latency Transport
// Protocol Using Network Priorities", SIGCOMM 2018). It is message based:
// a request message and a response message, no byte stream, no
// connection, no head-of-line blocking between calls, and the receiver
// schedules the senders. It is a Linux kernel module (HomaModule, and the
// homa protocol in recent kernels), opened as a socket of protocol
// IPPROTO_HOMA and driven by sendmsg and recvmsg (homa_linux.go).
//
// Homa has no encryption and no notion of identity, and TLS needs a byte
// stream that Homa does not have. So a Homa transfer runs the session of
// rpc.go on top of it: a handshake signed by both identity keys and an
// ephemeral X25519 exchange, then one sealed request and one sealed
// response per chunk. The handshake and the sealing are tested over an
// in-memory carrier, adversarial cases included. The socket binding has
// been run against HomaModule (commit 5cb0ec2) on Linux 6.17: on loopback,
// through a veth pair, and between two VMs with Homa's TCP hijacking
// (results/transport-lnx.txt).

// ErrHomaUnavailable is returned when this host cannot open Homa sockets.
var ErrHomaUnavailable = errors.New("homa: not available")

// Homa is the Homa transport. It is Available only where the kernel has
// the Homa protocol loaded.
func Homa() Transport { return homaTransport{} }

type homaTransport struct{}

func (homaTransport) Name() string     { return v1.TransportHoma }
func (homaTransport) Available() error { return HomaAvailable() }

func (homaTransport) open(ctx context.Context, c *Client, addr string, want ID) (session, error) {
	caller, err := dialHoma(addr)
	if err != nil {
		return nil, err
	}
	s, err := newRPCSession(ctx, c, caller, v1.TransportHoma, want)
	if err != nil {
		caller.Close()
		return nil, err
	}
	return s, nil
}

// HomaListener is a running Homa endpoint.
type HomaListener struct {
	rpc *rpcServer
	ln  rpcListener
}

// Addr is the address the listener is bound to.
func (l *HomaListener) Addr() string { return l.ln.Addr() }

// Close stops the listener.
func (l *HomaListener) Close() error { return l.ln.Close() }

// StartHoma serves the direct channel over Homa on addr (host:port).
// Where Homa is not available it returns an error wrapping
// ErrHomaUnavailable, and the agent does not publish a homa endpoint.
func (s *Server) StartHoma(addr string) (*HomaListener, error) {
	ln, err := listenHoma(addr)
	if err != nil {
		return nil, err
	}
	return &HomaListener{rpc: s.serveRPC(ln), ln: ln}, nil
}
