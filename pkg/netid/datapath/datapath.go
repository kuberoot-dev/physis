// Package datapath programs the Linux kernel for physis networking: a pod's
// veth and routes, the WireGuard tunnel between nodes (in the kernel when it
// has WireGuard, in process with wireguard-go over a TUN device when it does
// not), the routes to other nodes' pod ranges, and the nftables table.
// Deciding what to program is package netid's work; this package only does
// it. Everything here needs Linux and CAP_NET_ADMIN; on other systems the
// functions return ErrUnsupported, so the decision code still builds and is
// tested anywhere.
package datapath

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
)

// ErrUnsupported is returned off Linux.
var ErrUnsupported = errors.New("datapath: needs Linux")

// RouteProtocol marks the routes this package installs (rtnetlink's
// protocol field), so it removes only its own.
const RouteProtocol = 0x50

// ApplyRules runs an nft script as one transaction.
func ApplyRules(ctx context.Context, script string) error {
	cmd := exec.CommandContext(ctx, "nft", "-f", "-")
	cmd.Stdin = strings.NewReader(script)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("datapath: nft -f: %v: %s", err, strings.TrimSpace(out.String()))
	}
	return nil
}

// CheckRules asks nft to parse and validate a script against the kernel
// without committing it.
func CheckRules(ctx context.Context, script string) error {
	cmd := exec.CommandContext(ctx, "nft", "-c", "-f", "-")
	cmd.Stdin = strings.NewReader(script)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("datapath: nft -c -f: %v: %s", err, strings.TrimSpace(out.String()))
	}
	return nil
}

// RemoveRules deletes the table, if there is one.
func RemoveRules(ctx context.Context, table string) error {
	return ApplyRules(ctx, fmt.Sprintf("table inet %s\ndelete table inet %s\n", table, table))
}
