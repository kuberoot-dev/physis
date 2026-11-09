package identity

import (
	"crypto/tls"
	"net"
	"net/http"
	"os"
	"strings"
)

// StartMPTCP serves the direct channel like Start, with Multipath TCP
// enabled on the listening socket. Such a listener also accepts plain TCP
// connections, so it serves both the https and the mptcp endpoint. Where
// the kernel has no MPTCP (any system but Linux, or Linux with
// net.mptcp.enabled=0) it is a plain TCP listener; Conns tells which kind
// of connections it actually accepted.
func (s *Server) StartMPTCP(addr string) (*Listener, error) {
	return s.startTCP(addr, true)
}

// Conns returns how many connections the listener accepted over plain TCP
// and over Multipath TCP.
func (l *Listener) Conns() (tcp, mptcp int64) { return l.tcp.Load(), l.mptcp.Load() }

func (l *Listener) count(c net.Conn, st http.ConnState) {
	if st != http.StateNew {
		return
	}
	if tc, ok := c.(*tls.Conn); ok {
		c = tc.NetConn()
	}
	if MultipathTCP(c) {
		l.mptcp.Add(1)
	} else {
		l.tcp.Add(1)
	}
}

// mptcpSysctl is where Linux says whether MPTCP sockets may be created.
const mptcpSysctl = "/proc/sys/net/mptcp/enabled"

// mptcpEnabled reads the sysctl; it is a variable so tests can see the
// error path.
var mptcpEnabled = func() (bool, error) {
	b, err := os.ReadFile(mptcpSysctl)
	if err != nil {
		return false, err
	}
	return strings.TrimSpace(string(b)) == "1", nil
}
