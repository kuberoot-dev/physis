package locate

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/kuberoot-dev/physis/pkg/identity"
)

// Anchor is a substrate (or a bare landmark running an agent) whose
// position is known. It is declared by a person, an operator registered
// with the control plane as a principal, who signs the declaration with
// their key, as mandates are signed (package mandate): the position of an
// anchor is the one thing in an attestation that is taken on trust, so it
// is a person's signed statement, not something an agent says about
// itself.
type Anchor struct {
	Name string `json:"name"`
	// Identity is the anchor's identity address: its measurements are
	// signed with that key.
	Identity string  `json:"identity"`
	Lat      float64 `json:"lat"`
	Lon      float64 `json:"lon"`
	// UncertaintyKm is how far the anchor may be from the declared point;
	// it is added to every disc the anchor measures.
	UncertaintyKm float64   `json:"uncertaintyKm"`
	NotAfter      time.Time `json:"notAfter"`
	Principal     string    `json:"principal"`
	Key           string    `json:"key"`
	Signature     string    `json:"signature,omitempty"`
}

// Position is the declared point.
func (a *Anchor) Position() Point { return Point{a.Lat, a.Lon} }

func (a *Anchor) body() []byte {
	c := *a
	c.Signature = ""
	b, _ := json.Marshal(&c)
	return append([]byte("physis/locate/v1/anchor\x00"), b...)
}

// Sign signs the declaration with the principal's key.
func (a *Anchor) Sign(priv ed25519.PrivateKey) {
	a.Key = hex.EncodeToString(priv.Public().(ed25519.PublicKey))
	a.Signature = base64.StdEncoding.EncodeToString(ed25519.Sign(priv, a.body()))
}

// Verify checks the declaration: a trusted principal's key signed it, it
// has not expired, and its fields make sense.
func (a *Anchor) Verify(trustedKeys map[string]string, now time.Time) error {
	want, ok := trustedKeys[a.Principal]
	if !ok {
		return fmt.Errorf("anchor %s: principal %q is not trusted", a.Name, a.Principal)
	}
	if want != a.Key {
		return fmt.Errorf("anchor %s: signed by a key that is not %s's", a.Name, a.Principal)
	}
	pub, err := hex.DecodeString(a.Key)
	if err != nil || len(pub) != ed25519.PublicKeySize {
		return fmt.Errorf("anchor %s: malformed key", a.Name)
	}
	sig, err := base64.StdEncoding.DecodeString(a.Signature)
	if err != nil || !ed25519.Verify(pub, a.body(), sig) {
		return fmt.Errorf("anchor %s: bad signature", a.Name)
	}
	if _, err := identity.Parse(a.Identity); err != nil {
		return fmt.Errorf("anchor %s: %w", a.Name, err)
	}
	if !(a.Lat >= -90 && a.Lat <= 90 && a.Lon >= -180 && a.Lon <= 180) || !(a.UncertaintyKm >= 0) || math.IsInf(a.UncertaintyKm, 0) {
		return fmt.Errorf("anchor %s: position %g,%g ±%g km is not a position", a.Name, a.Lat, a.Lon, a.UncertaintyKm)
	}
	if !now.Before(a.NotAfter) {
		return fmt.Errorf("anchor %s: the declaration expired at %s", a.Name, a.NotAfter.Format(time.RFC3339))
	}
	return nil
}

// Measurement is what an anchor saw: the target answered its nonce, with
// the target's signature as evidence, in RTT at the fastest of Probes
// challenges. The anchor signs it, so a measurement can be stored
// anywhere (an Attestation object) and checked by anyone who trusts the
// anchor.
type Measurement struct {
	Anchor    identity.ID
	Target    identity.ID
	Nonce     identity.Nonce
	Answer    []byte
	RTT       time.Duration
	Probes    int
	At        time.Time
	Signature []byte
}

func (m *Measurement) body() []byte {
	b := []byte("physis/locate/v1/measurement\x00")
	b = append(b, m.Anchor[:]...)
	b = append(b, m.Target[:]...)
	b = append(b, m.Nonce[:]...)
	b = binary.BigEndian.AppendUint32(b, uint32(len(m.Answer)))
	b = append(b, m.Answer...)
	b = binary.BigEndian.AppendUint64(b, uint64(m.RTT))
	b = binary.BigEndian.AppendUint64(b, uint64(m.Probes))
	return binary.BigEndian.AppendUint64(b, uint64(m.At.UnixNano()))
}

// FromProbe is the measurement an anchor signs from its probe.
func FromProbe(anchor ed25519.PrivateKey, p *identity.Probe) *Measurement {
	m := &Measurement{Anchor: identity.Of(anchor), Target: p.Target, Nonce: p.Nonce, Answer: p.Answer, RTT: p.RTT, Probes: p.Probes, At: p.At.UTC()}
	m.Signature = ed25519.Sign(anchor, m.body())
	return m
}

// Errors of a measurement that does not verify.
var (
	ErrForged = errors.New("locate: measurement not signed by its anchor")
	ErrAnswer = errors.New("locate: the target did not answer this nonce with its key")
)

// Verify checks the anchor's signature and the target's answer.
func (m *Measurement) Verify() error {
	if len(m.Signature) != ed25519.SignatureSize || !ed25519.Verify(m.Anchor.PublicKey(), m.body(), m.Signature) {
		return ErrForged
	}
	if identity.VerifyLocateAnswer(m.Target, m.Anchor, m.Nonce, m.Answer) != nil {
		return ErrAnswer
	}
	if m.RTT <= 0 || m.Probes < 1 {
		return fmt.Errorf("locate: measurement with rtt %v over %d probes", m.RTT, m.Probes)
	}
	return nil
}

// Disc is where the measurement puts the target: within the distance light
// in fibre covers in half the round trip, plus the anchor's uncertainty.
func (m *Measurement) Disc(a *Anchor) Disc {
	return Disc{Center: a.Position(), RadiusKm: MaxDistanceKm(float64(m.RTT)/float64(time.Millisecond)) + a.UncertaintyKm}
}
