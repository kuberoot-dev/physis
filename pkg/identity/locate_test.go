package identity

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"testing"
	"time"

	v1 "github.com/kuberoot-dev/physis/api/v1alpha1"
)

// fakeTarget serves the target's identity on TLS (it holds the key) but
// answers location challenges with whatever answer gives.
func fakeTarget(t *testing.T, d *dir, a *agent, answer func(anchor ID, n Nonce) []byte) {
	t.Helper()
	cfg, err := serverTLS(a.key, nil)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+locatePath, func(w http.ResponseWriter, r *http.Request) {
		anchor, _ := peerID([][]byte{r.TLS.PeerCertificates[0].Raw})
		var c locateChallenge
		json.NewDecoder(r.Body).Decode(&c)
		json.NewEncoder(w).Encode(locateAnswer{Signature: answer(anchor, c.Nonce)})
	})
	srv := &http.Server{Handler: mux}
	go srv.Serve(tls.NewListener(ln, cfg))
	t.Cleanup(func() { srv.Close() })
	a.rec.Endpoints = []v1.Endpoint{{Transport: v1.TransportHTTPS, Address: ln.Addr().String()}}
	d.set(a.rec)
}

// TestLocateChallenge: an anchor measures a substrate over the identity
// channel; every answer verifies against the target's key and the nonce
// it was given. A target that does not answer challenges, one reachable
// only through the relay, one that replays an earlier answer and one whose
// answer is signed by another key all fail.
func TestLocateChallenge(t *testing.T) {
	d := newDir()
	anchor := startAgent(t, d, newKey(t), "anchor", "FR", "EU", "")
	target := startAgent(t, d, newKey(t), "target", "FR", "EU", "")
	target.srv.AnswerLocate = true
	target.listen(t, d, "127.0.0.1:0")
	c := anchor.client(d)
	p, err := c.Locate(context.Background(), target.rec.ID, 5)
	if err != nil {
		t.Fatal(err)
	}
	if p.Target != target.rec.ID || p.Probes != 5 || p.RTT <= 0 || p.RTT > time.Second || time.Since(p.At) > time.Minute {
		t.Fatalf("probe %+v", p)
	}
	if err := VerifyLocateAnswer(target.rec.ID, anchor.rec.ID, p.Nonce, p.Answer); err != nil {
		t.Fatal(err)
	}
	// The answer is bound to the anchor and to the nonce.
	other, _ := NewNonce()
	if VerifyLocateAnswer(target.rec.ID, anchor.rec.ID, other, p.Answer) == nil || VerifyLocateAnswer(target.rec.ID, Of(newKey(t)), p.Nonce, p.Answer) == nil {
		t.Fatal("an answer verified for another nonce or anchor")
	}
	t.Logf("localhost round trip %v: the target is within %.1f km of the anchor", p.RTT, float64(p.RTT)/float64(time.Millisecond)*199.86/2)

	// Not answering challenges (the default): not locatable.
	quiet := startAgent(t, d, newKey(t), "quiet", "FR", "EU", "127.0.0.1:0")
	if _, err := c.Locate(context.Background(), quiet.rec.ID, 3); !errors.Is(err, ErrNotLocatable) {
		t.Fatalf("quiet target: %v", err)
	}
	// Reachable only through the relay: delay through the API server says
	// nothing about distance.
	relayed := startAgent(t, d, newKey(t), "relayed", "FR", "EU", "")
	relayed.rec.Endpoints = []v1.Endpoint{{Transport: v1.TransportRelay}}
	d.set(relayed.rec)
	if _, err := c.Locate(context.Background(), relayed.rec.ID, 3); !errors.Is(err, ErrNotLocatable) {
		t.Fatalf("relay-only target: %v", err)
	}
	// A target that replays the answer to an earlier nonce.
	replayer := startAgent(t, d, newKey(t), "replayer", "FR", "EU", "")
	var first []byte
	fakeTarget(t, d, replayer, func(a ID, n Nonce) []byte {
		if first == nil {
			first = AnswerLocate(replayer.key, a, n)
		}
		return first
	})
	if _, err := c.Locate(context.Background(), replayer.rec.ID, 3); !errors.Is(err, ErrNotProven) {
		t.Fatalf("replayed answer: %v", err)
	}
	// A target whose answers are signed by another key (a proxy that holds
	// the TLS identity's connection but answers with its own key).
	proxyKey := newKey(t)
	forger := startAgent(t, d, newKey(t), "forger", "FR", "EU", "")
	fakeTarget(t, d, forger, func(a ID, n Nonce) []byte { return AnswerLocate(proxyKey, a, n) })
	if _, err := c.Locate(context.Background(), forger.rec.ID, 3); !errors.Is(err, ErrNotProven) {
		t.Fatalf("forged answer: %v", err)
	}
}

// The target answers only challenges signed by the peer of the connection.
func TestLocateChallengeMustBeSignedByPeer(t *testing.T) {
	d := newDir()
	anchor := startAgent(t, d, newKey(t), "anchor", "FR", "EU", "")
	target := startAgent(t, d, newKey(t), "target", "FR", "EU", "")
	target.srv.AnswerLocate = true
	target.listen(t, d, "127.0.0.1:0")
	tc, err := clientTLS(anchor.key, target.rec.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	hc := &http.Client{Transport: &http.Transport{TLSClientConfig: tc}}
	n, _ := NewNonce()
	someone := &Client{Key: newKey(t)}
	for name, sig := range map[string][]byte{
		"signed by another identity": signLocateChallenge(someone, target.rec.ID, n),
		"unsigned":                   nil,
		"for another target":         signLocateChallenge(&Client{Key: anchor.key}, Of(newKey(t)), n),
	} {
		body, _ := json.Marshal(locateChallenge{Nonce: n, Signature: sig})
		resp, err := hc.Post("https://"+target.rec.Endpoints[0].Address+locatePath, "application/json", bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Errorf("%s: %s", name, resp.Status)
		}
	}
}
