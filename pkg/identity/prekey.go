package identity

import (
	"crypto/ecdh"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	v1 "github.com/kuberoot-dev/physis/api/v1alpha1"
)

// Forward secrecy for relayed messages, after the signed prekeys of
// Signal's X3DH. Sealing to the box key alone (seal.go) has none: the box
// key is derived from the identity key, so whoever later obtains the
// identity key opens every message ever sealed to it that they kept.
//
// With prekeys the recipient also publishes short-lived X25519 keys, each
// signed by its identity key together with the time it expires, and keeps
// their private parts only until then. The sender picks the freshest
// published prekey that outlives the message, and the sealing key is
// derived from two agreements, ephemeral with box key and ephemeral with
// prekey, so opening needs both the identity key and the prekey's private
// part. Once that part is erased, the message is closed for good, to the
// recipient and to anyone who takes its identity key later; the sender's
// ephemeral key was never stored at all.
//
// The prekey a message was sealed to is named in the message's header, so
// it is signed with the rest, and is in the derivation and the
// authenticated data.

// PrekeyID names a prekey: the first 8 bytes of the SHA-256 of its public
// key.
type PrekeyID [8]byte

// IsZero says whether no prekey is named.
func (p PrekeyID) IsZero() bool { return p == PrekeyID{} }

// String is the hex form used in status.prekeys and Message objects.
func (p PrekeyID) String() string { return hex.EncodeToString(p[:]) }

// ParsePrekeyID reads the hex form; the empty string is the zero ID.
func ParsePrekeyID(s string) (PrekeyID, error) {
	var p PrekeyID
	if s == "" {
		return p, nil
	}
	b, err := hex.DecodeString(s)
	if err != nil || len(b) != len(p) {
		return p, fmt.Errorf("identity: malformed prekey id %q", s)
	}
	copy(p[:], b)
	return p, nil
}

func prekeyIDOf(pub *ecdh.PublicKey) PrekeyID {
	var p PrekeyID
	h := sha256.Sum256(pub.Bytes())
	copy(p[:], h[:])
	return p
}

// Prekey is a published prekey whose signature verified.
type Prekey struct {
	ID      PrekeyID
	Public  *ecdh.PublicKey
	Expires time.Time
}

func prekeyParts(id ID, p PrekeyID, pub []byte, expires time.Time) [][]byte {
	return [][]byte{id[:], p[:], pub, binary.BigEndian.AppendUint64(nil, uint64(expires.Unix()))}
}

// SignPrekey is the published form of a prekey of priv's identity.
func SignPrekey(priv ed25519.PrivateKey, pub *ecdh.PublicKey, expires time.Time) v1.Prekey {
	expires = time.Unix(expires.Unix(), 0).UTC()
	p := prekeyIDOf(pub)
	sig := sign(priv, "prekey", prekeyParts(Of(priv), p, pub.Bytes(), expires)...)
	return v1.Prekey{ID: p.String(), Key: hex.EncodeToString(pub.Bytes()), Expires: expires, Signature: hex.EncodeToString(sig)}
}

// VerifyPrekeys keeps the published prekeys that id signed, whose ID is
// the hash of their key, and that have not expired at now. Whoever can
// write the status can remove prekeys but cannot add one.
func VerifyPrekeys(id ID, ps []v1.Prekey, now time.Time) []Prekey {
	var out []Prekey
	for _, x := range ps {
		pub, err := hex.DecodeString(x.Key)
		if err != nil {
			continue
		}
		k, err := ecdh.X25519().NewPublicKey(pub)
		if err != nil {
			continue
		}
		p, err := ParsePrekeyID(x.ID)
		if err != nil || p != prekeyIDOf(k) {
			continue
		}
		sig, err := hex.DecodeString(x.Signature)
		if err != nil || !verify(id, "prekey", sig, prekeyParts(id, p, pub, x.Expires)...) {
			continue
		}
		if !now.Before(x.Expires) {
			continue
		}
		out = append(out, Prekey{ID: p, Public: k, Expires: x.Expires})
	}
	return out
}

// choosePrekey is the prekey a message that expires at until is sealed
// to: of those that outlive it, the one published last (latest expiry).
// None when the recipient publishes none, or none outlives the message.
func choosePrekey(ps []Prekey, until time.Time) *Prekey {
	var best *Prekey
	for i := range ps {
		p := &ps[i]
		if p.Expires.Before(until) {
			continue
		}
		if best == nil || p.Expires.After(best.Expires) {
			best = p
		}
	}
	return best
}

// ErrPrekeyGone is returned for a message sealed to a prekey whose private
// part is not kept: never held here, or erased after it expired.
var ErrPrekeyGone = errors.New("identity: the prekey this message was sealed to is erased")

// PrekeyStore keeps the private parts of an identity's prekeys, in memory
// and, when Dir is set, in files there so that a restarted agent still
// opens what was sealed to its live prekeys. It erases each one when it
// expires: from then on, a message sealed to it does not open.
type PrekeyStore struct {
	// Dir keeps one file per prekey (empty: memory only).
	Dir string
	// Lifetime of a new prekey (default 48 h). A new one is made when the
	// freshest has less than half its lifetime left, so a published prekey
	// always outlives a message of up to Lifetime/2.
	Lifetime time.Duration
	// Now, when set, is the clock.
	Now func() time.Time

	mu     sync.Mutex
	loaded bool
	keys   map[PrekeyID]*storedPrekey
}

type storedPrekey struct {
	priv    *ecdh.PrivateKey
	expires time.Time
}

func (s *PrekeyStore) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *PrekeyStore) lifetime() time.Duration {
	if s.Lifetime > 0 {
		return s.Lifetime
	}
	return 48 * time.Hour
}

// File layout: 32 bytes of private key, then the expiry as 8 bytes of
// Unix seconds.
const prekeyFileLen = 40

func (s *PrekeyStore) loadLocked() error {
	if s.loaded {
		return nil
	}
	s.keys = map[PrekeyID]*storedPrekey{}
	s.loaded = true
	if s.Dir == "" {
		return nil
	}
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		return err
	}
	entries, err := os.ReadDir(s.Dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		n, ok := strings.CutSuffix(e.Name(), ".prekey")
		if !ok {
			continue
		}
		b, err := os.ReadFile(filepath.Join(s.Dir, e.Name()))
		if err != nil || len(b) != prekeyFileLen {
			continue
		}
		k, err := ecdh.X25519().NewPrivateKey(b[:32])
		if err != nil {
			continue
		}
		p := prekeyIDOf(k.PublicKey())
		if p.String() != n {
			continue
		}
		s.keys[p] = &storedPrekey{priv: k, expires: time.Unix(int64(binary.BigEndian.Uint64(b[32:])), 0).UTC()}
	}
	return nil
}

func (s *PrekeyStore) path(p PrekeyID) string { return filepath.Join(s.Dir, p.String()+".prekey") }

// eraseLocked forgets the prekeys expired at now and overwrites their
// files before removing them. On a copy-on-write or wear-levelled disk the
// overwrite is not a guarantee that the old blocks are gone; memory and
// the file system are what the prototype controls.
func (s *PrekeyStore) eraseLocked(now time.Time) int {
	n := 0
	for p, k := range s.keys {
		if now.Before(k.expires) {
			continue
		}
		delete(s.keys, p)
		n++
		if s.Dir != "" {
			if f, err := os.OpenFile(s.path(p), os.O_WRONLY, 0); err == nil {
				f.Write(make([]byte, prekeyFileLen))
				f.Sync()
				f.Close()
			}
			os.Remove(s.path(p))
		}
	}
	return n
}

// Erase forgets every expired prekey and returns how many there were.
func (s *PrekeyStore) Erase() (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.loadLocked(); err != nil {
		return 0, err
	}
	return s.eraseLocked(s.now()), nil
}

// Rotate erases expired prekeys, makes a new one when the freshest has
// less than half its lifetime left, and returns the published form of the
// prekeys kept, freshest first. An agent calls it with every heartbeat.
func (s *PrekeyStore) Rotate(priv ed25519.PrivateKey) ([]v1.Prekey, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.loadLocked(); err != nil {
		return nil, err
	}
	now := s.now()
	s.eraseLocked(now)
	var freshest time.Time
	for _, k := range s.keys {
		if k.expires.After(freshest) {
			freshest = k.expires
		}
	}
	if freshest.Sub(now) < s.lifetime()/2 {
		k, err := ecdh.X25519().GenerateKey(rand.Reader)
		if err != nil {
			return nil, err
		}
		exp := time.Unix(now.Add(s.lifetime()).Unix(), 0).UTC()
		p := prekeyIDOf(k.PublicKey())
		if s.Dir != "" {
			b := binary.BigEndian.AppendUint64(append([]byte(nil), k.Bytes()...), uint64(exp.Unix()))
			tmp := s.path(p) + ".tmp"
			if err := os.WriteFile(tmp, b, 0o600); err != nil {
				return nil, err
			}
			if err := os.Rename(tmp, s.path(p)); err != nil {
				return nil, err
			}
		}
		s.keys[p] = &storedPrekey{priv: k, expires: exp}
	}
	var out []v1.Prekey
	for _, k := range s.keys {
		out = append(out, SignPrekey(priv, k.priv.PublicKey(), k.expires))
	}
	slices.SortFunc(out, func(a, b v1.Prekey) int { return b.Expires.Compare(a.Expires) })
	return out, nil
}

// private returns the private part of a prekey while it is kept. A prekey
// past its expiry is erased here, before it could open anything.
func (s *PrekeyStore) private(p PrekeyID) (*ecdh.PrivateKey, error) {
	if s == nil {
		return nil, ErrPrekeyGone
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.loadLocked(); err != nil {
		return nil, err
	}
	s.eraseLocked(s.now())
	k, ok := s.keys[p]
	if !ok {
		return nil, ErrPrekeyGone
	}
	return k.priv, nil
}

// Len is the number of prekeys kept.
func (s *PrekeyStore) Len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.loadLocked()
	return len(s.keys)
}
