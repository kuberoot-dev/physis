// Package cas is a content-addressed store of large objects. An object is
// cut into chunks of a fixed size (the last one shorter); every chunk is
// kept once, under the SHA-256 of its bytes, and an object is a manifest:
// its digest (the SHA-256 of the whole content, the same digest spec.data
// names), its size, the chunk size, the hash of every chunk and the Merkle
// root over them. Objects are written and read as streams, one chunk at a
// time, so an object larger than memory is stored, served and moved with
// one chunk in memory. Every chunk is checked against its hash when it is
// written and again when it is read, so a chunk damaged on disk or in
// transit is detected where it is, not after the whole object.
//
// Chunks are named by their content, so a transfer resumes by itself: the
// chunks that arrived before a break are in the store, and the receiver
// asks only for the ones that are not.
package cas

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strings"
)

// DefaultChunkSize fits one chunk in one relayed message
// (identity.MaxRelayBytes), so the same manifest serves the direct channel
// and the mailbox.
const DefaultChunkSize = 256 << 10

// MaxChunkSize bounds the memory one chunk takes when it is read, written
// or checked.
const MaxChunkSize = 16 << 20

// Errors of the store.
var (
	// ErrCorrupt: bytes do not match the hash that names them.
	ErrCorrupt = errors.New("cas: chunk does not match its hash")
	// ErrDigestMismatch: chunks that each match the manifest do not make
	// the content its digest names.
	ErrDigestMismatch = errors.New("cas: content does not match its digest")
	// ErrNotFound: the store does not hold the object.
	ErrNotFound = errors.New("cas: no such object")
	// ErrIncomplete: some chunks of the manifest are not in the store.
	ErrIncomplete = errors.New("cas: chunks missing")
	// ErrBadManifest: the manifest does not describe an object.
	ErrBadManifest = errors.New("cas: malformed manifest")
)

// Manifest describes one object by content.
type Manifest struct {
	// Digest is "sha256:" and the hex SHA-256 of the whole content.
	Digest    string `json:"digest"`
	Size      int64  `json:"size"`
	ChunkSize int64  `json:"chunkSize"`
	// Chunks are the hex SHA-256 of every chunk, in order.
	Chunks []string `json:"chunks"`
	// Root is the hex Merkle root of the chunk hashes (MerkleRoot).
	Root string `json:"root"`
}

// Count is the number of chunks an object of size bytes has.
func Count(size, chunkSize int64) int {
	if size <= 0 {
		return 0
	}
	return int((size + chunkSize - 1) / chunkSize)
}

// ChunkLen is the length of chunk i.
func (m *Manifest) ChunkLen(i int) int64 {
	if i == len(m.Chunks)-1 {
		return m.Size - int64(i)*m.ChunkSize
	}
	return m.ChunkSize
}

// Check verifies that the manifest is well formed: a digest, a chunk size
// within bounds, as many chunk hashes as the size needs, each a hex
// SHA-256, and a root that is the Merkle root of them. It cannot check the
// digest: that needs the bytes (Store.Commit).
func (m *Manifest) Check() error {
	switch {
	case !IsDigest(m.Digest):
		return fmt.Errorf("%w: digest %q", ErrBadManifest, m.Digest)
	case m.ChunkSize <= 0 || m.ChunkSize > MaxChunkSize:
		return fmt.Errorf("%w: chunk size %d", ErrBadManifest, m.ChunkSize)
	case m.Size < 0 || len(m.Chunks) != Count(m.Size, m.ChunkSize):
		return fmt.Errorf("%w: %d chunks for %d bytes of %d", ErrBadManifest, len(m.Chunks), m.Size, m.ChunkSize)
	}
	for i, h := range m.Chunks {
		if !isHex64(h) {
			return fmt.Errorf("%w: chunk %d hash %q", ErrBadManifest, i, h)
		}
	}
	if r := MerkleRoot(m.Chunks); r != m.Root {
		return fmt.Errorf("%w: root %s, the chunks make %s", ErrBadManifest, m.Root, r)
	}
	return nil
}

// MerkleRoot is the root of a binary hash tree over the chunk hashes:
// a leaf is SHA-256(0x00 || chunk hash), a node SHA-256(0x01 || left ||
// right), an odd node is carried up unchanged. The prefixes keep a leaf
// from passing for a node. The root of no chunks is SHA-256(0x00).
func MerkleRoot(chunks []string) string {
	if len(chunks) == 0 {
		s := sha256.Sum256([]byte{0})
		return hex.EncodeToString(s[:])
	}
	level := make([][32]byte, len(chunks))
	for i, c := range chunks {
		b, _ := hex.DecodeString(c)
		level[i] = sha256.Sum256(append([]byte{0}, b...))
	}
	for len(level) > 1 {
		var next [][32]byte
		for i := 0; i < len(level); i += 2 {
			if i+1 == len(level) {
				next = append(next, level[i])
				continue
			}
			buf := make([]byte, 0, 65)
			buf = append(append(append(buf, 1), level[i][:]...), level[i+1][:]...)
			next = append(next, sha256.Sum256(buf))
		}
		level = next
	}
	return hex.EncodeToString(level[0][:])
}

// ManifestOf reads r to its end, one chunk at a time, and returns the
// manifest of its content. It holds one chunk in memory.
func ManifestOf(r io.Reader, chunkSize int64) (*Manifest, error) {
	return chunked(r, chunkSize, nil)
}

// chunked cuts r into chunks, hands each to put (when set) and returns the
// manifest.
func chunked(r io.Reader, chunkSize int64, put func(hash string, b []byte) error) (*Manifest, error) {
	if chunkSize <= 0 || chunkSize > MaxChunkSize {
		return nil, fmt.Errorf("%w: chunk size %d", ErrBadManifest, chunkSize)
	}
	whole := sha256.New()
	m := &Manifest{ChunkSize: chunkSize, Chunks: []string{}}
	buf := make([]byte, chunkSize)
	for {
		n, err := io.ReadFull(r, buf)
		if n > 0 {
			b := buf[:n]
			whole.Write(b)
			h := HashChunk(b)
			if put != nil {
				if err := put(h, b); err != nil {
					return nil, err
				}
			}
			m.Chunks = append(m.Chunks, h)
			m.Size += int64(n)
		}
		if err == io.EOF || err == io.ErrUnexpectedEOF {
			break
		}
		if err != nil {
			return nil, err
		}
	}
	m.Digest = "sha256:" + hex.EncodeToString(whole.Sum(nil))
	m.Root = MerkleRoot(m.Chunks)
	return m, nil
}

// HashChunk is the hex SHA-256 of a chunk.
func HashChunk(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// IsDigest reports whether s is "sha256:" and 64 lowercase hex digits.
func IsDigest(s string) bool {
	h, ok := strings.CutPrefix(s, "sha256:")
	return ok && isHex64(h)
}

func isHex64(h string) bool {
	if len(h) != 64 {
		return false
	}
	for _, c := range h {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}
