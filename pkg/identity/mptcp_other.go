//go:build !linux

package identity

import (
	"fmt"
	"runtime"
)

// mptcpAvailable: Go implements Multipath TCP only on Linux; elsewhere a
// socket asked for MPTCP is a plain TCP socket.
func mptcpAvailable() error {
	return fmt.Errorf("multipath TCP: not implemented by Go on %s", runtime.GOOS)
}
