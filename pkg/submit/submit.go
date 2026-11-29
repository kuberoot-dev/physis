// Package submit gives the work itself an identity and a signature. A
// substrate's identity is its key; a problem's is the content address of
// what was asked: its namespace, its spec and the identity of the mandate
// it was asked under. The key of the person who signed the mandate, or of
// an agent the mandate delegates to, signs that address, so the chain from
// a person to a result is a chain of signatures:
//
//	principal key  --signs-->  mandate (its identity: mandate:sha256:...)
//	   names delegate keys        |
//	delegate key   --signs-->  workload (workload:sha256:..., over the spec,
//	                              which names the dataset by its digest)
//	substrate key  --signs-->  receipt (records workload, signer, mandate)
//
// The scheduler and the agent check the signature against the mandate
// before planning and before running; the receipt records the workload
// identity, the signer and the signature, so a receipt alone shows which
// identity asked for the result and can be checked offline.
package submit

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	v1 "github.com/kuberoot-dev/physis/api/v1alpha1"
	"github.com/kuberoot-dev/physis/pkg/identity"
	"github.com/kuberoot-dev/physis/pkg/mandate"
	"github.com/kuberoot-dev/physis/pkg/reason"
)

// purpose separates these signatures from every other the keys make.
const purpose = "problem"

// WorkloadID is the identity of the work: "workload:sha256:" and the hash
// of the namespace, the spec without its submission, and the mandate's
// identity, each with its length. The spec is the JSON of
// v1alpha1.ProblemSpec, which encoding/json writes in field order, so the
// scheduler, the agent and the submitter derive the same bytes from the
// same object; it names the dataset by its digest (spec.data), so the
// workload identity binds the data too.
func WorkloadID(namespace string, spec *v1.ProblemSpec, mandateID string) (string, error) {
	c := *spec
	c.Submission = nil
	b, err := json.Marshal(&c)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	for _, p := range [][]byte{[]byte("physis/workload/v1"), []byte(namespace), b, []byte(mandateID)} {
		h.Write(binary.BigEndian.AppendUint32(nil, uint32(len(p))))
		h.Write(p)
	}
	return "workload:sha256:" + hex.EncodeToString(h.Sum(nil)), nil
}

// Sign signs the problem with priv under the mandate m and sets
// spec.submission. A signed problem should carry a requestID: a copy of it
// replayed under another name is then refused as a duplicate.
func Sign(priv ed25519.PrivateKey, namespace string, spec *v1.ProblemSpec, m *mandate.Mandate) error {
	w, err := WorkloadID(namespace, spec, m.ID())
	if err != nil {
		return err
	}
	spec.Submission = &v1.Submission{Signer: identity.Of(priv).String(), Mandate: m.ID(),
		Signature: base64.StdEncoding.EncodeToString(identity.SignFor(priv, purpose, []byte(w)))}
	return nil
}

// VerifySignature checks that signer signed the workload w: what a holder
// of a receipt can check offline.
func VerifySignature(w, signer, signature string) error {
	id, err := identity.Parse(signer)
	if err != nil {
		return err
	}
	sig, err := base64.StdEncoding.DecodeString(signature)
	if err != nil || !identity.VerifyFor(id, purpose, sig, []byte(w)) {
		return errors.New("the signature does not verify")
	}
	return nil
}

// Error is a refusal with its reason code.
type Error struct {
	Code string
	Msg  string
}

func (e *Error) Error() string { return e.Msg }

func refuse(code, format string, args ...any) *Error {
	return &Error{Code: code, Msg: fmt.Sprintf(format, args...)}
}

// Verify checks a problem's submission against its mandate, which the
// caller has fetched by spec.mandate and verified against the trusted
// principals (nil when the problem names none). With required, a problem
// without a submission is refused; one with a submission is always
// checked, since a claim that does not hold must not pass. It returns the
// workload identity, or nil for an unsigned problem that may run.
func Verify(namespace string, spec *v1.ProblemSpec, m *mandate.Mandate, required bool, now time.Time) (*v1.WorkloadIdentity, *Error) {
	s := spec.Submission
	if s == nil {
		if required {
			return nil, refuse(reason.SignatureMissing, "signed submissions are required: spec.submission is missing")
		}
		return nil, nil
	}
	signer, err := identity.Parse(s.Signer)
	if err != nil {
		return nil, refuse(reason.SignatureInvalid, "spec.submission.signer: %v", err)
	}
	if m == nil {
		return nil, refuse(reason.SignerNotDelegated, "a signed problem must name the mandate that delegates to its signer")
	}
	if s.Mandate != m.ID() {
		return nil, refuse(reason.SignatureInvalid, "signed under mandate %s, but %s is %s", short(s.Mandate), spec.Mandate, short(m.ID()))
	}
	if spec.RequestID == "" {
		return nil, refuse(reason.SignatureInvalid, "a signed problem must carry a requestID, so that a replayed copy is refused as a duplicate")
	}
	w, err := WorkloadID(namespace, spec, m.ID())
	if err != nil {
		return nil, refuse(reason.SignatureInvalid, "%v", err)
	}
	if err := VerifySignature(w, s.Signer, s.Signature); err != nil {
		return nil, refuse(reason.SignatureInvalid, "spec.submission: %v for %s", err, signer.Short())
	}
	if ok, why := m.Delegated(signer.PublicKey(), signer.String(), now); !ok {
		return nil, refuse(reason.SignerNotDelegated, "%s", why)
	}
	return &v1.WorkloadIdentity{ID: w, Signer: s.Signer, Mandate: s.Mandate}, nil
}

func short(s string) string {
	if len(s) > 27 {
		return s[:27]
	}
	return s
}
