//go:build !(linux && (amd64 || arm64))

package identity

import (
	"fmt"
	"runtime"
)

// HomaAvailable: Homa is a Linux kernel transport.
func HomaAvailable() error {
	return fmt.Errorf("%w: a Linux kernel transport, bound here for linux/amd64 and linux/arm64; this is %s/%s", ErrHomaUnavailable, runtime.GOOS, runtime.GOARCH)
}

func dialHoma(string) (rpcCaller, error)     { return nil, HomaAvailable() }
func listenHoma(string) (rpcListener, error) { return nil, HomaAvailable() }
