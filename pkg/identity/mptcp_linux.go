//go:build linux

package identity

import "fmt"

// mptcpAvailable is nil when the kernel lets sockets use Multipath TCP.
// Whether a given connection gets it still depends on the peer; the session
// reports what it got.
func mptcpAvailable() error {
	on, err := mptcpEnabled()
	if err != nil {
		return fmt.Errorf("multipath TCP: kernel without MPTCP (%v)", err)
	}
	if !on {
		return fmt.Errorf("multipath TCP: disabled (%s is 0)", mptcpSysctl)
	}
	return nil
}
