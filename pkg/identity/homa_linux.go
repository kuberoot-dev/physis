//go:build linux && (amd64 || arm64)

package identity

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"os"
	"runtime"
	"sync"
	"sync/atomic"
	"unsafe"

	"golang.org/x/sys/unix"
)

// The binding to the Homa socket API. It follows include/uapi/linux/homa.h
// of the Homa protocol as merged into Linux (net/homa) and of HomaModule
// releases since the receive-buffer API (2023 on):
//
//	socket(AF_INET6, SOCK_DGRAM, IPPROTO_HOMA)
//	setsockopt(SO_HOMA_RCVBUF, {start, length})   region for incoming messages
//	setsockopt(SO_HOMA_SERVER, 1)                 accept requests (servers)
//	sendmsg(msg_name=peer, iov=message, msg_control=&homa_sendmsg_args)
//	recvmsg(msg_control=&homa_recvmsg_args)       message lands in bpages
//
// A request is sent with id 0 and the kernel writes the new RPC's id back
// into the arguments; the response is awaited by that id. A server answers
// a request by sending to the requester with the request's id. Incoming
// messages are placed by the kernel in the receive region in pages of 64
// KiB ("bpages"); recvmsg returns their offsets, and the application hands
// them back on its next recvmsg.
//
// Older HomaModule versions laid out homa_recvmsg_args with a flags field
// and are not supported. None of this has been run against a kernel with
// Homa loaded: it compiles for Linux, detects at run time whether the
// protocol exists, and the transport is skipped when it does not.

const (
	ipprotoHoma        = 146  // IPPROTO_HOMA
	soHomaRcvbuf       = 10   // SO_HOMA_RCVBUF
	soHomaServer       = 11   // SO_HOMA_SERVER
	homaSendmsgPrivate = 0x01 // HOMA_SENDMSG_PRIVATE
	homaBpageShift     = 16
	homaBpageSize      = 1 << homaBpageShift
	homaMaxMessage     = 1000000 // HOMA_MAX_MESSAGE_LENGTH
	homaMaxBpages      = (homaMaxMessage + homaBpageSize - 1) >> homaBpageShift
	homaRegion         = 64 * homaBpageSize
	// struct homa_sendmsg_args { __u64 id; __u64 completion_cookie;
	// __u32 flags; __u32 reserved; }
	homaSendArgsLen = 24
	// struct homa_recvmsg_args { __u64 id; __u64 completion_cookie;
	// __u32 num_bpages; __u32 reserved; __u32 bpage_offsets[HOMA_MAX_BPAGES]; }
	homaRecvArgsLen = 24 + 4*homaMaxBpages
)

// HomaAvailable is nil when this host can open Homa sockets, that is when
// the kernel has the Homa protocol (module homa) loaded.
func HomaAvailable() error {
	fd, err := unix.Socket(unix.AF_INET6, unix.SOCK_DGRAM|unix.SOCK_CLOEXEC, ipprotoHoma)
	if err != nil {
		return homaError(err)
	}
	unix.Close(fd)
	return nil
}

func homaError(err error) error {
	hint := ""
	if _, serr := os.Stat("/sys/module/homa"); serr != nil {
		hint = "; kernel module homa is not loaded"
	}
	return fmt.Errorf("%w: socket(AF_INET6, SOCK_DGRAM, IPPROTO_HOMA): %v%s", ErrHomaUnavailable, err, hint)
}

// homaSock is one Homa socket and its receive region.
type homaSock struct {
	fd     int
	region []byte
	closed atomic.Bool

	mu  sync.Mutex // one recvmsg at a time: it hands bpages back
	ret []uint32
}

func openHoma() (*homaSock, error) {
	fd, err := unix.Socket(unix.AF_INET6, unix.SOCK_DGRAM|unix.SOCK_CLOEXEC, ipprotoHoma)
	if err != nil {
		return nil, homaError(err)
	}
	region, err := unix.Mmap(-1, 0, homaRegion, unix.PROT_READ|unix.PROT_WRITE, unix.MAP_PRIVATE|unix.MAP_ANONYMOUS)
	if err != nil {
		unix.Close(fd)
		return nil, fmt.Errorf("homa: receive region: %w", err)
	}
	// struct homa_rcvbuf_args { __u64 start; size_t length; }
	args := make([]byte, 16)
	binary.NativeEndian.PutUint64(args, uint64(uintptr(unsafe.Pointer(&region[0]))))
	binary.NativeEndian.PutUint64(args[8:], uint64(len(region)))
	if err := setsockopt(fd, ipprotoHoma, soHomaRcvbuf, args); err != nil {
		unix.Munmap(region)
		unix.Close(fd)
		return nil, fmt.Errorf("homa: SO_HOMA_RCVBUF: %w", err)
	}
	return &homaSock{fd: fd, region: region}, nil
}

func setsockopt(fd, level, opt int, val []byte) error {
	_, _, e := unix.Syscall6(unix.SYS_SETSOCKOPT, uintptr(fd), uintptr(level), uintptr(opt),
		uintptr(unsafe.Pointer(&val[0])), uintptr(len(val)), 0)
	if e != 0 {
		return e
	}
	return nil
}

// send sends a message; id 0 starts a request and returns its RPC id, a
// request's id answers it.
func (h *homaSock) send(to unix.Sockaddr, id uint64, msg []byte) (uint64, error) {
	if len(msg) > homaMaxMessage {
		return 0, fmt.Errorf("homa: message of %d bytes, the limit is %d", len(msg), homaMaxMessage)
	}
	args := make([]byte, homaSendArgsLen)
	binary.NativeEndian.PutUint64(args, id)
	if id == 0 {
		// A private RPC: its response is awaited by id (recv) instead of
		// going to the socket's shared queue.
		binary.NativeEndian.PutUint32(args[16:], homaSendmsgPrivate)
	}
	// Homa reads its arguments from msg_control in user memory and writes
	// the new RPC id back there. That only works with msg_controllen 0: a
	// non-zero length makes the kernel copy the control buffer into kernel
	// memory first, and Homa refuses it. unix.SendmsgN always sets the
	// length, so the call is made directly.
	sa, ok := to.(*unix.SockaddrInet6)
	if !ok {
		return 0, fmt.Errorf("homa: peer address %T is not IPv6", to)
	}
	raw := unix.RawSockaddrInet6{Family: unix.AF_INET6, Addr: sa.Addr, Scope_id: sa.ZoneId}
	binary.BigEndian.PutUint16((*[2]byte)(unsafe.Pointer(&raw.Port))[:], uint16(sa.Port))
	body := msg
	if len(body) == 0 {
		body = []byte{0}[:0:1]
	}
	iov := unix.Iovec{Base: unsafe.SliceData(body)}
	iov.SetLen(len(msg))
	var hdr unix.Msghdr
	hdr.Name = (*byte)(unsafe.Pointer(&raw))
	hdr.Namelen = unix.SizeofSockaddrInet6
	hdr.Iov = &iov
	hdr.SetIovlen(1)
	hdr.Control = &args[0]
	hdr.SetControllen(0)
	_, _, e := unix.Syscall(unix.SYS_SENDMSG, uintptr(h.fd), uintptr(unsafe.Pointer(&hdr)), 0)
	runtime.KeepAlive(body)
	runtime.KeepAlive(&raw)
	if e != 0 {
		return 0, fmt.Errorf("homa: sendmsg: %w", e)
	}
	return binary.NativeEndian.Uint64(args), nil
}

// recv waits for a message: the response of RPC id, or with id 0 any
// message (a server's requests). It copies the message out of the receive
// region and hands the bpages back on the next call.
func (h *homaSock) recv(id uint64) (uint64, []byte, unix.Sockaddr, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed.Load() {
		return 0, nil, nil, net.ErrClosed
	}
	args := make([]byte, homaRecvArgsLen)
	binary.NativeEndian.PutUint64(args, id)
	binary.NativeEndian.PutUint32(args[16:], uint32(len(h.ret)))
	for i, off := range h.ret {
		binary.NativeEndian.PutUint32(args[24+4*i:], off)
	}
	n, _, _, from, err := unix.Recvmsg(h.fd, nil, args, 0)
	// The kernel takes the returned bpages back whatever the outcome;
	// handing them back twice would corrupt its pool.
	h.ret = h.ret[:0]
	if err != nil {
		return binary.NativeEndian.Uint64(args), nil, nil, fmt.Errorf("homa: recvmsg: %w", err)
	}
	got := binary.NativeEndian.Uint64(args)
	pages := int(binary.NativeEndian.Uint32(args[16:]))
	if n < 0 || n > homaMaxMessage || pages > homaMaxBpages {
		return got, nil, nil, fmt.Errorf("homa: recvmsg: message of %d bytes in %d bpages", n, pages)
	}
	data := make([]byte, 0, n)
	for i := 0; i < pages; i++ {
		off := binary.NativeEndian.Uint32(args[24+4*i:])
		l := min(homaBpageSize, n-len(data))
		if int(off)+l > len(h.region) {
			return got, nil, nil, fmt.Errorf("homa: bpage offset %d outside the region", off)
		}
		data = append(data, h.region[off:int(off)+l]...)
		h.ret = append(h.ret, off)
	}
	if len(data) != n {
		return got, nil, nil, fmt.Errorf("homa: recvmsg: %d of %d bytes in bpages", len(data), n)
	}
	return got, data, from, nil
}

// shutdown wakes a blocked recvmsg; the socket is unusable afterwards.
func (h *homaSock) shutdown() {
	if h.closed.CompareAndSwap(false, true) {
		unix.Shutdown(h.fd, unix.SHUT_RDWR)
	}
}

func (h *homaSock) Close() error {
	h.shutdown()
	h.mu.Lock() // wait for a recvmsg in progress to return
	defer h.mu.Unlock()
	if h.region == nil {
		return nil
	}
	err := unix.Close(h.fd)
	unix.Munmap(h.region)
	h.region = nil
	return err
}

func homaSockaddr(addr string) (unix.Sockaddr, error) {
	ua, err := net.ResolveUDPAddr("udp", addr)
	if err != nil {
		return nil, fmt.Errorf("homa: address %q: %w", addr, err)
	}
	sa := &unix.SockaddrInet6{Port: ua.Port}
	if ua.IP != nil {
		copy(sa.Addr[:], ua.IP.To16()) // IPv4 as an IPv4-mapped address
	}
	return sa, nil
}

func sockaddrString(sa unix.Sockaddr) string {
	switch a := sa.(type) {
	case *unix.SockaddrInet6:
		return net.JoinHostPort(net.IP(a.Addr[:]).String(), fmt.Sprint(a.Port))
	case *unix.SockaddrInet4:
		return net.JoinHostPort(net.IP(a.Addr[:]).String(), fmt.Sprint(a.Port))
	}
	return "?"
}

// homaCaller is a client socket bound to one peer.
type homaCaller struct {
	h    *homaSock
	peer unix.Sockaddr
	mu   sync.Mutex
}

func dialHoma(addr string) (rpcCaller, error) {
	peer, err := homaSockaddr(addr)
	if err != nil {
		return nil, err
	}
	h, err := openHoma()
	if err != nil {
		return nil, err
	}
	return &homaCaller{h: h, peer: peer}, nil
}

func (c *homaCaller) Call(ctx context.Context, req []byte) ([]byte, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	id, err := c.h.send(c.peer, 0, req)
	if err != nil {
		return nil, err
	}
	// Homa itself gives up on an unreachable peer; a cancelled context
	// ends the wait by shutting the socket down.
	stop := context.AfterFunc(ctx, c.h.shutdown)
	defer stop()
	got, data, _, err := c.h.recv(id)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, err
	}
	if got != id {
		return nil, fmt.Errorf("homa: response to RPC %d while waiting for %d", got, id)
	}
	return data, nil
}

func (c *homaCaller) Close() error { return c.h.Close() }

// homaListener is a server socket.
type homaListener struct {
	h    *homaSock
	addr string
	wg   sync.WaitGroup
}

func listenHoma(addr string) (rpcListener, error) {
	sa, err := homaSockaddr(addr)
	if err != nil {
		return nil, err
	}
	h, err := openHoma()
	if err != nil {
		return nil, err
	}
	if err := unix.Bind(h.fd, sa); err != nil {
		h.Close()
		return nil, fmt.Errorf("homa: bind %s: %w", addr, err)
	}
	one := binary.NativeEndian.AppendUint32(nil, 1)
	// Kernels before SO_HOMA_SERVER made every bound socket a server.
	if err := setsockopt(h.fd, ipprotoHoma, soHomaServer, one); err != nil && !errors.Is(err, unix.ENOPROTOOPT) {
		h.Close()
		return nil, fmt.Errorf("homa: SO_HOMA_SERVER: %w", err)
	}
	// Homa's getsockname reports the port but not the bound address, so
	// the host is the one asked for.
	local := addr
	if got, err := unix.Getsockname(h.fd); err == nil {
		if _, port, err := net.SplitHostPort(sockaddrString(got)); err == nil {
			host, _, _ := net.SplitHostPort(addr)
			local = net.JoinHostPort(host, port)
		}
	}
	return &homaListener{h: h, addr: local}, nil
}

func (l *homaListener) Addr() string { return l.addr }

func (l *homaListener) Serve(handle func([]byte) []byte) error {
	for {
		id, req, from, err := l.h.recv(0)
		if err != nil {
			if l.h.closed.Load() {
				l.wg.Wait()
				return nil
			}
			if errors.Is(err, unix.EINTR) || errors.Is(err, unix.EAGAIN) {
				continue
			}
			// One failed RPC (a client that went away) ends nothing else.
			if errors.Is(err, unix.ETIMEDOUT) || errors.Is(err, unix.ENOTCONN) {
				continue
			}
			return err
		}
		l.wg.Add(1)
		go func() {
			defer l.wg.Done()
			if !l.h.closed.Load() {
				l.h.send(from, id, handle(req))
			}
		}()
	}
}

func (l *homaListener) Close() error { return l.h.Close() }
