package identity

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/kuberoot-dev/physis/pkg/plan"
)

// Object is a named piece of data a substrate holds, with the
// jurisdictions it may be sent to (normally those of the problem it
// belongs to; empty = any). Small objects are held whole in Data; a large
// one is read in place through Content (see LocalStore), and Data is nil.
type Object struct {
	Data          []byte
	Jurisdictions []string
	Content       Content
}

// Digest is the content address of the data.
func (o *Object) Digest() string {
	if o.Content != nil {
		return o.Content.Digest()
	}
	return Digest(o.Data)
}

// Digest returns sha256:<hex> of b.
func Digest(b []byte) string {
	s := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(s[:])
}

// IsDigest reports whether s is a content address as Digest writes it:
// "sha256:" and 64 lowercase hex digits.
func IsDigest(s string) bool {
	h, ok := strings.CutPrefix(s, "sha256:")
	if !ok || len(h) != 64 {
		return false
	}
	for _, c := range h {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// ErrNoObject is returned for a name the store does not hold.
var ErrNoObject = errors.New("identity: no such object")

// Store holds the objects a substrate serves. A name that is a digest
// (IsDigest) asks for content: an object stored under that name, or else
// any object with that content.
type Store interface {
	Get(name string) (*Object, error)
}

// MemStore is a Store in memory.
type MemStore struct {
	mu sync.Mutex
	m  map[string]*Object
}

// Put adds or replaces an object.
func (s *MemStore) Put(name string, o *Object) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.m == nil {
		s.m = map[string]*Object{}
	}
	s.m[name] = o
}

func (s *MemStore) Get(name string) (*Object, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if o, ok := s.m[name]; ok {
		return o, nil
	}
	if IsDigest(name) {
		for _, o := range s.m {
			if o.Digest() == name {
				return o, nil
			}
		}
	}
	return nil, ErrNoObject
}

// DirStore serves the regular files of one directory, every one under the
// same jurisdictions. Names are file names; paths are refused.
type DirStore struct {
	Dir           string
	Jurisdictions []string
}

func (s DirStore) Get(name string) (*Object, error) {
	if !ValidName(name) {
		return nil, ErrNoObject
	}
	b, err := os.ReadFile(filepath.Join(s.Dir, name))
	if err != nil {
		if !IsDigest(name) {
			return nil, ErrNoObject
		}
		if b, err = s.byContent(name); err != nil {
			return nil, ErrNoObject
		}
	}
	return &Object{Data: b, Jurisdictions: s.Jurisdictions}, nil
}

// digests caches the digest of a file by path, size and modification
// time, so that asking for content does not hash the directory on every
// ranged request.
var digests sync.Map // path -> fileDigest

type fileDigest struct {
	size   int64
	mod    time.Time
	digest string
}

// byContent finds the file of the directory whose content is digest.
func (s DirStore) byContent(digest string) ([]byte, error) {
	entries, err := os.ReadDir(s.Dir)
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		info, err := e.Info()
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		p := filepath.Join(s.Dir, e.Name())
		if c, ok := digests.Load(p); ok {
			if fd := c.(fileDigest); fd.size == info.Size() && fd.mod.Equal(info.ModTime()) && fd.digest != digest {
				continue
			}
		}
		b, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		d := Digest(b)
		digests.Store(p, fileDigest{size: info.Size(), mod: info.ModTime(), digest: d})
		if d == digest {
			return b, nil
		}
	}
	return nil, ErrNoObject
}

// Put stores data under its digest, so the substrate holds it by content
// from now on. The file is written whole or not at all.
func (s DirStore) Put(data []byte) (string, error) {
	d := Digest(data)
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		return "", err
	}
	tmp, err := os.CreateTemp(s.Dir, ".incoming-*")
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return "", err
	}
	if err := tmp.Close(); err != nil {
		return "", err
	}
	return d, os.Rename(tmp.Name(), filepath.Join(s.Dir, d))
}

// ValidName says whether name can name an object: a file name, not a path.
func ValidName(name string) bool {
	return name != "" && name != "." && name != ".." && !strings.ContainsAny(name, `/\`) && len(name) <= 253
}

// Server serves a substrate's objects to other identities.
type Server struct {
	Key      ed25519.PrivateKey
	Zone     string // the zone of the substrate, the start of every path
	Store    Store
	Resolver *Resolver
	// Links returns the declared links; nil means none are declared. An
	// error refuses the transfer: an unknown network is not an open one.
	Links func(ctx context.Context) ([]plan.Link, error)
	// Logf, when set, records every decision.
	Logf func(format string, args ...any)
	// AnswerLocate makes the direct channel answer location challenges
	// (locate.go), so that anchors can attest this substrate's zone.
	AnswerLocate bool
	// Attested, when set, must accept the receiver too: it requires the
	// receiver's declared zone to be attested (package locate), so data is
	// sent only where delay measurements put the receiver.
	Attested func(ctx context.Context, to Record) error
	// Peers, when set, also accepts callers that present a chain other
	// than a self-signed identity certificate, such as an X.509-SVID, and
	// maps it to their identity (package svid).
	Peers PeerMapper
	// Prekeys, when set, holds this identity's signed prekeys: relayed
	// messages sealed to one of them open only while it is kept.
	Prekeys *PrekeyStore
	// Stream bounds the chunked streams through the mailbox (stream.go).
	Stream  StreamLimits
	streams streamTable
}

// PeerOf reads the identity of the caller of a request on the direct
// channel.
func (s *Server) PeerOf(cs *tls.ConnectionState) (ID, error) {
	if cs == nil || len(cs.PeerCertificates) == 0 {
		return ID{}, errors.New("identity: peer presented no certificate")
	}
	raw := make([][]byte, len(cs.PeerCertificates))
	for i, c := range cs.PeerCertificates {
		raw[i] = c.Raw
	}
	return peerOfChain(raw, s.Peers)
}

func (s *Server) logf(format string, args ...any) {
	if s.Logf != nil {
		s.Logf(format, args...)
	}
}

// Path of an object on the direct channel.
const objectPath = "/physis/v1/objects/"

// authorize finds an object and decides whether peer may have it. It
// returns the peer's record whenever the peer resolves, refused or not, so
// that a refusal can be sealed to it.
func (s *Server) authorize(ctx context.Context, peer ID, name string) (*Object, Record, int, error) {
	to, err := s.Resolver.Resolve(ctx, peer)
	if err != nil {
		// Only registered substrates receive data: an identity with no
		// substrate has no jurisdiction to check.
		return nil, Record{}, http.StatusForbidden, fmt.Errorf("%w: %v", ErrRefused, err)
	}
	o, err := s.Store.Get(name)
	if err != nil {
		return nil, to, http.StatusNotFound, err
	}
	var links []plan.Link
	if s.Links != nil {
		if links, err = s.Links(ctx); err != nil {
			return nil, to, http.StatusForbidden, fmt.Errorf("%w: links unknown: %v", ErrRefused, err)
		}
	}
	if err := AllowSend(o.Jurisdictions, links, Record{ID: Of(s.Key), Zone: s.Zone}, to); err != nil {
		return nil, to, http.StatusForbidden, err
	}
	if s.Attested != nil {
		if err := s.Attested(ctx, to); err != nil {
			return nil, to, http.StatusForbidden, fmt.Errorf("%w: %v", ErrRefused, err)
		}
	}
	return o, to, http.StatusOK, nil
}

// Handler serves GET /physis/v1/objects/{name} to authenticated peers. It
// supports byte ranges, so a transfer that breaks resumes where it stopped;
// the ETag is the content digest, so a resumed range is from the same bytes.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	if s.AnswerLocate {
		mux.HandleFunc("POST "+locatePath, s.answerLocate)
	}
	mux.HandleFunc("GET "+objectPath+"{name}", func(w http.ResponseWriter, r *http.Request) {
		if r.TLS == nil || len(r.TLS.PeerCertificates) == 0 {
			http.Error(w, "an identity is required", http.StatusUnauthorized)
			return
		}
		peer, err := s.PeerOf(r.TLS)
		if err != nil {
			http.Error(w, err.Error(), http.StatusUnauthorized)
			return
		}
		name := r.PathValue("name")
		o, _, code, err := s.authorize(r.Context(), peer, name)
		if err != nil {
			s.logf("identity: %s asked for %s: %v", peer.Short(), name, err)
			http.Error(w, err.Error(), code)
			return
		}
		d := o.Digest()
		w.Header().Set("ETag", `"`+d+`"`)
		w.Header().Set("Content-Type", "application/octet-stream")
		http.ServeContent(w, r, "", time.Time{}, o.Reader())
	})
	mux.HandleFunc("GET "+manifestPath+"{name}", s.serveManifest)
	return mux
}

// Listener is a running direct endpoint.
type Listener struct {
	srv *http.Server
	ln  net.Listener
	// Accepted connections, plain TCP and Multipath TCP (Conns).
	tcp, mptcp atomic.Int64
}

// Addr is the address the listener is bound to.
func (l *Listener) Addr() string { return l.ln.Addr().String() }

// Close stops the listener and drops its connections.
func (l *Listener) Close() error { return l.srv.Close() }

// Start serves the direct channel on addr (host:port; port 0 picks one).
func (s *Server) Start(addr string) (*Listener, error) {
	return s.startTCP(addr, false)
}

// startTCP listens on TCP, with Multipath TCP enabled on the socket when
// multipath is set (StartMPTCP).
func (s *Server) startTCP(addr string, multipath bool) (*Listener, error) {
	cfg, err := serverTLS(s.Key, s.Peers)
	if err != nil {
		return nil, err
	}
	var lc net.ListenConfig
	lc.SetMultipathTCP(multipath)
	ln, err := lc.Listen(context.Background(), "tcp", addr)
	if err != nil {
		return nil, err
	}
	l := &Listener{ln: ln}
	l.srv = &http.Server{Handler: s.Handler(), ReadHeaderTimeout: 10 * time.Second,
		ErrorLog: log.New(discard{}, "", 0), ConnState: l.count}
	go l.srv.Serve(tls.NewListener(ln, cfg))
	return l, nil
}

// discard silences the TLS handshake errors of peers that are refused,
// which are expected (a caller hitting a stale endpoint, a scanner).
type discard struct{}

func (discard) Write(p []byte) (int, error) { return len(p), nil }
