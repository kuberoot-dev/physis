package identity

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"
)

// An identity session over a message transport. Homa carries messages, not
// a byte stream, so TLS cannot run on it; this is the smallest construction
// that gives the same guarantees as the TLS channel for our use:
//
//  1. hello: the caller sends its identity, the identity it wants, a fresh
//     X25519 key, a nonce and the time, signed with its identity key;
//  2. the callee checks the signature and the time, answers with its own
//     fresh X25519 key and a session number, signed with its identity key
//     over everything both sides sent; the caller checks that the answer
//     comes from the identity it wanted;
//  3. both derive one AES-256-GCM key with HKDF-SHA256 from the X25519
//     secret, salted with a hash of the whole exchange;
//  4. every chunk is one request and one response sealed under that key,
//     numbered: the number is the GCM nonce together with the direction, and
//     the callee refuses a number it has seen, so a recorded request cannot
//     be replayed.
//
// A peer that completes the hello holds the identity key it claims (it
// signed this exchange), the session key is known only to the two holders
// of the ephemeral keys, and the keys are forgotten with the session, so a
// later theft of an identity key does not open recorded sessions. Refusals
// by policy travel sealed, so they are authenticated; only the errors of
// the hello itself and "unknown session" are not, and those can only make
// the caller try again, as a dropped packet would.

// rpcCaller sends one request message to a fixed peer and waits for its
// response: the shape of a Homa client socket.
type rpcCaller interface {
	Call(ctx context.Context, req []byte) ([]byte, error)
	Close() error
}

// rpcListener delivers request messages to handle, which returns the
// response; handle may be called concurrently. Serve returns when the
// listener is closed.
type rpcListener interface {
	Serve(handle func(req []byte) []byte) error
	Addr() string
	Close() error
}

const (
	rpcVersion = 1
	// maxRPCData is the most data one response carries. Homa's largest
	// message is 1,000,000 bytes; the rest is room for the header.
	maxRPCData     = 960 << 10
	maxRPCSessions = 4096
	rpcSessionTTL  = 10 * time.Minute
	// rpcHelloSkew is how far the time in a hello may be from the callee's.
	rpcHelloSkew = 2 * time.Minute
)

// Message kinds.
const (
	rpcHello      = 'H'
	rpcHelloReply = 'h'
	rpcCall       = 'C'
	rpcCallReply  = 'c'
	rpcError      = 'E'
)

// Unsealed errors (rpcError).
const (
	rpcErrWrongIdentity = 1 + iota
	rpcErrNotProven
	rpcErrStale
	rpcErrUnknownSession
	rpcErrReplay
	rpcErrMalformed
)

// Sealed result codes of a call.
const (
	rpcOK = iota
	rpcNotFound
	rpcRefused
	rpcChanged
	rpcFailed
)

// ErrRPC is returned for a broken or refused message session.
var ErrRPC = errors.New("identity: message session")

type sid [16]byte

func gcm(key []byte) (cipher.AEAD, error) {
	b, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(b)
}

// sessionKey derives the AEAD of a session from both sides' contributions.
func sessionKey(secret []byte, caller, callee ID, ephCaller, ephCallee []byte, n Nonce, s sid) (cipher.AEAD, error) {
	salt := sha256.Sum256(message("rpc-transcript", caller[:], callee[:], ephCaller, ephCallee, n[:], s[:]))
	key, err := hkdf.Key(sha256.New, secret, salt[:], "physis/identity/v1 rpc session key", 32)
	if err != nil {
		return nil, err
	}
	return gcm(key)
}

// gcmNonce is the direction (0: request, 1: response) and the call number.
func gcmNonce(dir uint32, seq uint64) []byte {
	n := make([]byte, 12)
	binary.BigEndian.PutUint32(n, dir)
	binary.BigEndian.PutUint64(n[4:], seq)
	return n
}

// header is kind, session and number: the authenticated data of a call.
func header(kind byte, s sid, seq uint64) []byte {
	h := append([]byte{kind}, s[:]...)
	return binary.BigEndian.AppendUint64(h, seq)
}

const headerLen = 1 + 16 + 8

func rpcErr(code byte, msg string) []byte { return append([]byte{rpcError, code}, msg...) }

// reader reads the fields of a message; any short read marks it bad.
type reader struct {
	b   []byte
	bad bool
}

func (r *reader) take(n int) []byte {
	if r.bad || n < 0 || len(r.b) < n {
		r.bad = true
		return make([]byte, max(n, 0))
	}
	v := r.b[:n]
	r.b = r.b[n:]
	return v
}
func (r *reader) u8() byte     { return r.take(1)[0] }
func (r *reader) u16() int     { return int(binary.BigEndian.Uint16(r.take(2))) }
func (r *reader) u64() uint64  { return binary.BigEndian.Uint64(r.take(8)) }
func (r *reader) str() string  { return string(r.take(r.u16())) }
func (r *reader) id() (v ID)   { copy(v[:], r.take(len(v))); return }
func (r *reader) sid() (v sid) { copy(v[:], r.take(len(v))); return }
func (r *reader) rest() []byte { v := r.b; r.b = nil; return v }
func appendStr(b []byte, s string) []byte {
	return append(binary.BigEndian.AppendUint16(b, uint16(len(s))), s...)
}

// rpcSession is the caller's side.
type rpcSession struct {
	c    *Client
	call rpcCaller
	name string
	want ID

	mu   sync.Mutex
	sid  sid
	aead cipher.AEAD
	seq  uint64
}

// newRPCSession runs the hello with the identity want.
func newRPCSession(ctx context.Context, c *Client, call rpcCaller, name string, want ID) (*rpcSession, error) {
	eph, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	n, err := NewNonce()
	if err != nil {
		return nil, err
	}
	self := Of(c.Key)
	ephPub := eph.PublicKey().Bytes()
	ts := binary.BigEndian.AppendUint64(nil, uint64(time.Now().UnixNano()))
	req := []byte{rpcHello, rpcVersion}
	req = append(req, want[:]...)
	req = append(req, self[:]...)
	req = append(req, ephPub...)
	req = append(req, n[:]...)
	req = append(req, ts...)
	req = append(req, sign(c.Key, "rpc-hello", want[:], self[:], ephPub, n[:], ts)...)

	hctx, cancel := context.WithTimeout(ctx, c.DialTimeout)
	defer cancel()
	resp, err := call.Call(hctx, req)
	if err != nil {
		return nil, err
	}
	if err := unsealedError(resp); err != nil {
		return nil, err
	}
	r := &reader{b: resp}
	kind, callee, ephCallee, s, sig := r.u8(), r.id(), r.take(32), r.sid(), r.take(64)
	if r.bad || kind != rpcHelloReply || len(r.b) != 0 {
		return nil, fmt.Errorf("%w: malformed hello reply", ErrRPC)
	}
	if callee != want || !verify(want, "rpc-hello-reply", sig, self[:], want[:], ephPub, ephCallee, n[:], s[:]) {
		return nil, fmt.Errorf("%w: wanted %s, the answer is not signed by it", ErrWrongPeer, want.Short())
	}
	pub, err := ecdh.X25519().NewPublicKey(ephCallee)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrRPC, err)
	}
	secret, err := eph.ECDH(pub)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrRPC, err)
	}
	aead, err := sessionKey(secret, self, want, ephPub, ephCallee, n, s)
	if err != nil {
		return nil, err
	}
	return &rpcSession{c: c, call: call, name: name, want: want, sid: s, aead: aead}, nil
}

// unsealedError reads an rpcError message; nil for any other kind.
func unsealedError(resp []byte) error {
	if len(resp) < 2 || resp[0] != rpcError {
		return nil
	}
	msg := string(resp[2:])
	switch resp[1] {
	case rpcErrWrongIdentity:
		return fmt.Errorf("%w: %s", ErrWrongPeer, msg)
	default:
		return fmt.Errorf("%w: %s", ErrRPC, msg)
	}
}

func (s *rpcSession) via() string { return s.name }
func (s *rpcSession) close()      { s.call.Close() }

func (s *rpcSession) chunk(ctx context.Context, name string, offset int64, digest string) ([]byte, int64, string, error) {
	s.mu.Lock()
	s.seq++
	seq := s.seq
	s.mu.Unlock()
	want := min(s.c.ChunkSize, maxRPCData)
	var p []byte
	p = binary.BigEndian.AppendUint64(p, uint64(offset))
	p = binary.BigEndian.AppendUint64(p, uint64(want))
	p = appendStr(p, name)
	p = appendStr(p, digest)
	h := header(rpcCall, s.sid, seq)
	resp, err := s.call.Call(ctx, s.aead.Seal(h, gcmNonce(0, seq), p, h))
	if err != nil {
		return nil, 0, "", err
	}
	if err := unsealedError(resp); err != nil {
		return nil, 0, "", err
	}
	if len(resp) < headerLen || !bytes.Equal(resp[:headerLen], header(rpcCallReply, s.sid, seq)) {
		return nil, 0, "", fmt.Errorf("%w: answer to another call", ErrRPC)
	}
	plain, err := s.aead.Open(nil, gcmNonce(1, seq), resp[headerLen:], resp[:headerLen])
	if err != nil {
		return nil, 0, "", fmt.Errorf("%w: answer does not authenticate", ErrRPC)
	}
	r := &reader{b: plain}
	code, size, etag, msg := r.u8(), int64(r.u64()), r.str(), r.str()
	data := r.rest()
	if r.bad {
		return nil, 0, "", fmt.Errorf("%w: malformed answer", ErrRPC)
	}
	switch code {
	case rpcOK:
		if int64(len(data)) > want || offset+int64(len(data)) > size {
			return nil, 0, "", fmt.Errorf("%w: answer larger than asked", ErrRPC)
		}
		return data, size, etag, nil
	case rpcNotFound:
		return nil, 0, "", permanent{fmt.Errorf("%w: %s", ErrNoObject, name)}
	case rpcRefused:
		err := remoteError(msg)
		if !errors.Is(err, ErrRefused) {
			err = fmt.Errorf("%w: %s", ErrRefused, msg)
		}
		return nil, 0, "", permanent{err}
	case rpcChanged:
		return nil, 0, "", permanent{fmt.Errorf("%w: %s is %s, expected %s", ErrDigestMismatch, name, etag, digest)}
	default:
		return nil, 0, "", permanent{fmt.Errorf("identity: %s: %s", name, msg)}
	}
}

// rpcServer is the callee's side.
type rpcServer struct {
	s   *Server
	now func() time.Time

	mu       sync.Mutex
	sessions map[sid]*rpcPeer
}

type rpcPeer struct {
	id      ID
	aead    cipher.AEAD
	last    uint64
	expires time.Time
}

func newRPCServer(s *Server) *rpcServer {
	return &rpcServer{s: s, now: time.Now, sessions: map[sid]*rpcPeer{}}
}

// serveRPC answers the requests of a message listener.
func (s *Server) serveRPC(ln rpcListener) *rpcServer {
	r := newRPCServer(s)
	go func() {
		if err := ln.Serve(r.handle); err != nil {
			s.logf("identity: %s listener on %s stopped: %v", "rpc", ln.Addr(), err)
		}
	}()
	return r
}

func (r *rpcServer) handle(req []byte) []byte {
	if len(req) == 0 {
		return rpcErr(rpcErrMalformed, "empty message")
	}
	switch req[0] {
	case rpcHello:
		return r.hello(req)
	case rpcCall:
		return r.call(req)
	}
	return rpcErr(rpcErrMalformed, "unknown message kind")
}

func (r *rpcServer) hello(req []byte) []byte {
	self := Of(r.s.Key)
	rd := &reader{b: req}
	_, ver := rd.u8(), rd.u8()
	want, caller, ephCaller, n, ts, sig := rd.id(), rd.id(), rd.take(32), rd.take(32), rd.take(8), rd.take(64)
	if rd.bad || len(rd.b) != 0 || ver != rpcVersion {
		return rpcErr(rpcErrMalformed, "malformed hello")
	}
	if want != self {
		return rpcErr(rpcErrWrongIdentity, fmt.Sprintf("this is %s, not %s", self.Short(), want.Short()))
	}
	if !verify(caller, "rpc-hello", sig, want[:], caller[:], ephCaller, n, ts) {
		return rpcErr(rpcErrNotProven, ErrNotProven.Error())
	}
	now := r.now()
	at := time.Unix(0, int64(binary.BigEndian.Uint64(ts)))
	if d := now.Sub(at); d > rpcHelloSkew || d < -rpcHelloSkew {
		return rpcErr(rpcErrStale, "hello too old or from the future")
	}
	pub, err := ecdh.X25519().NewPublicKey(ephCaller)
	if err != nil {
		return rpcErr(rpcErrMalformed, "bad key")
	}
	eph, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return rpcErr(rpcErrMalformed, err.Error())
	}
	secret, err := eph.ECDH(pub)
	if err != nil {
		return rpcErr(rpcErrMalformed, "bad key")
	}
	var s sid
	if _, err := rand.Read(s[:]); err != nil {
		return rpcErr(rpcErrMalformed, err.Error())
	}
	var nonce Nonce
	copy(nonce[:], n)
	ephPub := eph.PublicKey().Bytes()
	aead, err := sessionKey(secret, caller, self, ephCaller, ephPub, nonce, s)
	if err != nil {
		return rpcErr(rpcErrMalformed, err.Error())
	}
	r.mu.Lock()
	r.sweep(now)
	r.sessions[s] = &rpcPeer{id: caller, aead: aead, expires: now.Add(rpcSessionTTL)}
	r.mu.Unlock()

	resp := []byte{rpcHelloReply}
	resp = append(resp, self[:]...)
	resp = append(resp, ephPub...)
	resp = append(resp, s[:]...)
	return append(resp, sign(r.s.Key, "rpc-hello-reply", caller[:], self[:], ephCaller, ephPub, n, s[:])...)
}

// sweep drops expired sessions and, over the limit, the ones closest to
// expiry. r.mu is held.
func (r *rpcServer) sweep(now time.Time) {
	for k, p := range r.sessions {
		if now.After(p.expires) {
			delete(r.sessions, k)
		}
	}
	for len(r.sessions) >= maxRPCSessions {
		var oldest sid
		var at time.Time
		for k, p := range r.sessions {
			if at.IsZero() || p.expires.Before(at) {
				oldest, at = k, p.expires
			}
		}
		delete(r.sessions, oldest)
	}
}

func (r *rpcServer) call(req []byte) []byte {
	if len(req) < headerLen {
		return rpcErr(rpcErrMalformed, "short call")
	}
	rd := &reader{b: req[1:headerLen]}
	s, seq := rd.sid(), rd.u64()
	r.mu.Lock()
	p, ok := r.sessions[s]
	if ok && r.now().After(p.expires) {
		delete(r.sessions, s)
		ok = false
	}
	r.mu.Unlock()
	if !ok {
		return rpcErr(rpcErrUnknownSession, "unknown or expired session")
	}
	plain, err := p.aead.Open(nil, gcmNonce(0, seq), req[headerLen:], req[:headerLen])
	if err != nil {
		return rpcErr(rpcErrMalformed, "call does not authenticate")
	}
	// Only an authentic call moves the counter, so garbage cannot advance
	// it; a number at or below the last one is a replay.
	r.mu.Lock()
	replay := seq <= p.last
	if !replay {
		p.last = seq
	}
	r.mu.Unlock()
	if replay {
		return rpcErr(rpcErrReplay, "call number already used")
	}
	rd = &reader{b: plain}
	offset, want, name, digest := int64(rd.u64()), int64(rd.u64()), rd.str(), rd.str()
	if rd.bad || len(rd.b) != 0 {
		return r.seal(p, s, seq, rpcFailed, 0, "", "malformed call", nil)
	}
	o, _, code, err := r.s.authorize(context.Background(), p.id, name)
	if err != nil {
		r.s.logf("identity: %s asked for %s over rpc: %v", p.id.Short(), name, err)
		c := byte(rpcRefused)
		if code == http.StatusNotFound {
			c = rpcNotFound
		}
		return r.seal(p, s, seq, c, 0, "", err.Error(), nil)
	}
	d, size := o.Digest(), o.Size()
	if digest != "" && digest != d {
		return r.seal(p, s, seq, rpcChanged, size, d, "changed", nil)
	}
	if offset < 0 || offset > size || (offset == size && size > 0) {
		return r.seal(p, s, seq, rpcFailed, size, d, "range not satisfiable", nil)
	}
	end := min(offset+min(max(want, 1), maxRPCData), size)
	data := make([]byte, end-offset)
	if err := o.readAt(data, offset); err != nil {
		return r.seal(p, s, seq, rpcFailed, size, d, err.Error(), nil)
	}
	return r.seal(p, s, seq, rpcOK, size, d, "", data)
}

func (r *rpcServer) seal(p *rpcPeer, s sid, seq uint64, code byte, size int64, etag, msg string, data []byte) []byte {
	plain := []byte{code}
	plain = binary.BigEndian.AppendUint64(plain, uint64(size))
	plain = appendStr(plain, etag)
	plain = appendStr(plain, msg)
	plain = append(plain, data...)
	h := header(rpcCallReply, s, seq)
	return p.aead.Seal(h, gcmNonce(1, seq), plain, h)
}
