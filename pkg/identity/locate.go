package identity

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	v1 "github.com/kuberoot-dev/physis/api/v1alpha1"
)

// Location challenges (package locate, docs/network.md "Location
// attestation"). An anchor measures how long a substrate takes to answer a
// fresh nonce with its identity key. The exchange runs on the direct
// channel, TLS 1.3 keyed by both identities, over a connection opened
// beforehand, so one exchange is one round trip and no handshake. The
// anchor signs its challenge (nonce bound to both identities), the
// substrate checks it came from the peer of the connection and signs the
// nonce bound to both identities and to the purpose "locate". Whoever does
// not hold the substrate's key cannot answer, so a proxy closer to the
// anchor can only relay the challenge to the key and back, which adds its
// distance to the delay: it can make the substrate look farther, never
// closer.

// locatePath is where the direct channel answers location challenges.
const locatePath = "/physis/v1/locate"

type locateChallenge struct {
	Nonce     Nonce  `json:"nonce"`
	Signature []byte `json:"signature"`
}

type locateAnswer struct {
	Signature []byte `json:"signature"`
}

// signLocateChallenge is the anchor's signature over a challenge.
func signLocateChallenge(c *Client, target ID, n Nonce) []byte {
	anchor := Of(c.Key)
	return sign(c.Key, "locate-challenge", anchor[:], target[:], n[:])
}

// AnswerLocate is the substrate's answer to anchor's location challenge:
// its signature over the nonce bound to both identities.
func AnswerLocate(priv ed25519.PrivateKey, anchor ID, n Nonce) []byte {
	me := Of(priv)
	return sign(priv, "locate", anchor[:], me[:], n[:])
}

// VerifyLocateAnswer checks that target answered anchor's location
// challenge n.
func VerifyLocateAnswer(target, anchor ID, n Nonce, sig []byte) error {
	if !verify(target, "locate", sig, anchor[:], target[:], n[:]) {
		return ErrNotProven
	}
	return nil
}

// answerLocate serves the substrate's side: any authenticated identity may
// ask, the answer reveals nothing but the fact of holding the key.
func (s *Server) answerLocate(w http.ResponseWriter, r *http.Request) {
	if r.TLS == nil || len(r.TLS.PeerCertificates) == 0 {
		http.Error(w, "an identity is required", http.StatusUnauthorized)
		return
	}
	anchor, err := peerID([][]byte{r.TLS.PeerCertificates[0].Raw})
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}
	var c locateChallenge
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&c); err != nil {
		http.Error(w, "bad challenge", http.StatusBadRequest)
		return
	}
	me := Of(s.Key)
	if !verify(anchor, "locate-challenge", c.Signature, anchor[:], me[:], c.Nonce[:]) {
		http.Error(w, "the challenge is not signed by the peer", http.StatusForbidden)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(locateAnswer{Signature: AnswerLocate(s.Key, anchor, c.Nonce)})
}

// Probe is the best of several location challenges to one identity.
type Probe struct {
	Target ID
	// Nonce and Answer are of the fastest challenge: the target's
	// signature over the nonce, which any verifier can check.
	Nonce  Nonce
	Answer []byte
	// RTT is the shortest round trip, Probes the number of challenges.
	RTT    time.Duration
	Probes int
	At     time.Time
}

// ErrNotLocatable is returned for an identity with no direct endpoint, or
// one that does not answer location challenges: the relay's delay says
// nothing about distance.
var ErrNotLocatable = errors.New("identity: no direct endpoint answering location challenges")

// Locate challenges an identity n times over one connection, after one
// challenge that opens it, and returns the fastest answer. Every answer
// must verify: one that does not (another key, another nonce, a replay of
// an earlier answer) fails the whole probe, since whoever sent it is not
// the identity or is not answering now.
func (c *Client) Locate(ctx context.Context, target ID, n int) (*Probe, error) {
	c.defaults()
	n = max(n, 1)
	rec, err := c.Resolver.Resolve(ctx, target)
	if err != nil {
		return nil, err
	}
	ep, ok := rec.Endpoint(v1.TransportHTTPS)
	if !ok {
		return nil, fmt.Errorf("%w: %s (substrate %s)", ErrNotLocatable, target.Short(), rec.Substrate)
	}
	tc, err := clientTLS(c.Key, target, c.Peers)
	if err != nil {
		return nil, err
	}
	tr := &http.Transport{TLSClientConfig: tc, ForceAttemptHTTP2: false, MaxIdleConnsPerHost: 1, ResponseHeaderTimeout: 10 * time.Second}
	defer tr.CloseIdleConnections()
	hc := &http.Client{Transport: tr}
	best := &Probe{Target: target, Probes: n}
	for i := 0; i <= n; i++ {
		nonce, err := NewNonce()
		if err != nil {
			return nil, err
		}
		body, _ := json.Marshal(locateChallenge{Nonce: nonce, Signature: signLocateChallenge(c, target, nonce)})
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://"+ep.Address+locatePath, bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		began := time.Now()
		resp, err := hc.Do(req)
		if err != nil {
			return nil, fmt.Errorf("identity: locate %s: %w", target.Short(), err)
		}
		var a locateAnswer
		err = json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&a)
		rtt := time.Since(began)
		resp.Body.Close()
		if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusMethodNotAllowed {
			return nil, fmt.Errorf("%w: %s answers %s", ErrNotLocatable, target.Short(), resp.Status)
		}
		if resp.StatusCode != http.StatusOK || err != nil {
			return nil, fmt.Errorf("identity: locate %s: %s %v", target.Short(), resp.Status, err)
		}
		if err := VerifyLocateAnswer(target, Of(c.Key), nonce, a.Signature); err != nil {
			return nil, fmt.Errorf("identity: locate %s: %w", target.Short(), err)
		}
		if i == 0 {
			continue // opened the connection: a handshake, not a round trip
		}
		if best.Answer == nil || rtt < best.RTT {
			best.Nonce, best.Answer, best.RTT, best.At = nonce, a.Signature, rtt, began.UTC()
		}
	}
	return best, nil
}
