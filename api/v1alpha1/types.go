// Package v1alpha1 defines the physis.kuberoot.dev API. The resources are
// served by an ordinary kube-apiserver as CRDs (principle P1: keep the
// contract) and are designed for machine callers first (P14).
package v1alpha1

import (
	"time"

	"github.com/kuberoot-dev/physis/pkg/plan"
	"github.com/kuberoot-dev/physis/pkg/receipt"
)

const (
	Group   = "physis.kuberoot.dev"
	Version = "v1alpha1"

	// AnnotationApproved marks a plan approved by a person when the mandate
	// requires approval.
	AnnotationApproved = Group + "/approved"
)

// SubstrateSpec describes a physical computing substrate. It replaces Node:
// a substrate need not be a computer with an operating system.
type SubstrateSpec struct {
	Physics      string `json:"physics"`
	Zone         string `json:"zone"`
	Operator     string `json:"operator"`
	Jurisdiction string `json:"jurisdiction"`
	Emulated     bool   `json:"emulated"`
	Slots        int    `json:"slots"`
	// Model parameters with provenance, for people and for any scheduler.
	Model []Parameter `json:"model"`
}

// Parameter is one model value and where it comes from.
type Parameter struct {
	Name   string  `json:"name"`
	Value  float64 `json:"value"`
	Lo     float64 `json:"lo,omitempty"`
	Hi     float64 `json:"hi,omitempty"`
	Source string  `json:"source"`
	Note   string  `json:"note,omitempty"`
}

// SubstrateStatus is written by the substrate's agent.
type SubstrateStatus struct {
	Agent     string    `json:"agent,omitempty"`
	Heartbeat time.Time `json:"heartbeat,omitempty"`
	PublicKey string    `json:"publicKey,omitempty"`
	// RetiredKeys are keys this substrate signed with before PublicKey:
	// receipts signed with them still verify, and a key change is recorded
	// rather than silent.
	RetiredKeys []string  `json:"retiredKeys,omitempty"`
	ChainSeq    uint64    `json:"chainSeq,omitempty"`
	ChainHead   string    `json:"chainHead,omitempty"`
	BusyUntil   time.Time `json:"busyUntil,omitempty"`
	Running     int       `json:"running,omitempty"`
	// Endpoints are where the identity behind PublicKey can be reached now
	// (package identity). They are hints, not trust: a caller authenticates
	// the key on every connection, so a stale or forged endpoint fails
	// closed. Empty when the agent serves nothing.
	Endpoints []Endpoint `json:"endpoints,omitempty"`
	// BoxKey is the X25519 public key (hex) that relayed messages to this
	// identity are sealed to, and BoxKeySignature (hex) is the identity
	// key's signature over it. Whoever can write the status can replace
	// the key but cannot sign the replacement, so a swapped key does not
	// verify and nothing is sealed to it.
	BoxKey          string `json:"boxKey,omitempty"`
	BoxKeySignature string `json:"boxKeySignature,omitempty"`
	// Prekeys are short-lived X25519 keys signed by the identity key,
	// published when the agent runs with -prekeys. A sender mixes the
	// freshest one into the sealing of a relayed message, and the agent
	// erases its private part when it expires, so a message sealed to it
	// cannot be opened afterwards even with the identity key (forward
	// secrecy, package identity).
	Prekeys []Prekey `json:"prekeys,omitempty"`
	// Holds are the content digests this substrate keeps in its chunk
	// store and serves, newest first (at most MaxHolds): it announces
	// itself as a holder of them, and the scheduler counts it among the
	// holders of a spec.data with that digest. Published only by agents
	// that serve their identity (-listen or -relay).
	Holds []string `json:"holds,omitempty"`
}

// Prekey is one published signed prekey.
type Prekey struct {
	// ID is the first 8 bytes of the SHA-256 of Key, hex.
	ID string `json:"id"`
	// Key is the X25519 public key, hex.
	Key string `json:"key"`
	// Expires is when the agent erases the private part; a sender uses a
	// prekey only for a message that expires before it.
	Expires time.Time `json:"expires"`
	// Signature (hex) is the identity key's over ID, Key and Expires.
	Signature string `json:"signature"`
}

// MaxHolds bounds status.holds.
const MaxHolds = 256

// Transports of an endpoint.
const (
	// TransportHTTPS is the agent's own listener: HTTP over TLS 1.3 with a
	// self-signed certificate whose key is the substrate's identity key.
	TransportHTTPS = "https"
	// TransportRelay means reachable through sealed messages kept as
	// Message objects by the API server: for agents behind NAT, or away
	// for a while.
	TransportRelay = "api-relay"
	// TransportQUIC is HTTP/3 over QUIC (UDP), TLS 1.3 keyed by the same
	// identity; preferred between sites (package identity, transport.go).
	TransportQUIC = "quic"
	// TransportMPTCP is the https listener with Multipath TCP enabled; it
	// also accepts plain TCP. Preferred when both ends have several paths.
	TransportMPTCP = "mptcp"
	// TransportHoma is the Homa kernel transport (Linux HomaModule) for
	// RPC inside a data centre, with an identity-keyed handshake.
	TransportHoma = "homa"
)

// Endpoint is one way to reach a substrate's identity.
type Endpoint struct {
	Transport string `json:"transport"`
	// Address is host:port for https; empty for api-relay.
	Address string `json:"address,omitempty"`
	// Paths is how many network paths the substrate has for this endpoint
	// (interfaces with a routable address); more than one makes Multipath
	// TCP worth choosing. Zero means unknown.
	Paths int `json:"paths,omitempty"`
}

// InstanceRef names the input of a problem. Exactly one field is set.
type InstanceRef struct {
	Gset   string       `json:"gset,omitempty"`
	Random *RandomGraph `json:"random,omitempty"`
	Digits *DigitsBatch `json:"digits,omitempty"`
}

type RandomGraph struct {
	N    int     `json:"n"`
	P    float64 `json:"p"`
	Seed uint64  `json:"seed"`
}

type DigitsBatch struct {
	Size   int `json:"size"`
	Offset int `json:"offset"`
}

// ProblemSpec is work stated as an outcome (P2).
type ProblemSpec struct {
	Class      string      `json:"class"`
	Instance   InstanceRef `json:"instance"`
	Quality    float64     `json:"quality"`
	Confidence float64     `json:"confidence,omitempty"`
	// Deadline is absolute; DeadlineSeconds is relative to creation.
	Deadline        *time.Time  `json:"deadline,omitempty"`
	DeadlineSeconds int64       `json:"deadlineSeconds,omitempty"`
	Deferrable      bool        `json:"deferrable,omitempty"`
	Policy          string      `json:"policy"`
	Budget          plan.Budget `json:"budget,omitempty"`
	Zones           []string    `json:"zones,omitempty"`
	Jurisdictions   []string    `json:"jurisdictions,omitempty"`
	DataZone        string      `json:"dataZone,omitempty"`
	DataBytes       float64     `json:"dataBytes,omitempty"`
	// Data names the input dataset by its content and the identity that
	// holds it. It is the successor of DataZone and DataBytes: when set,
	// those may be left empty, and if given they must agree with it (the
	// holder's zone, Data.Bytes).
	Data *DataRef `json:"data,omitempty"`
	// ReturnTo asks for the result to be moved back after the work: an
	// identity address (physis:...), or "holder" for the holder the data
	// came from. The planner prices the return as a step of the plan, and
	// the agent pushes the result's bytes (content-addressed by
	// result.resultDigest) to that identity through the mailbox.
	ReturnTo string `json:"returnTo,omitempty"`
	Mandate  string `json:"mandate,omitempty"`
	// Physics restricts the substrates to these physics (empty = any).
	Physics []string `json:"physics,omitempty"`
	// DryRun asks for a plan and its alternatives without running (P14).
	DryRun bool `json:"dryRun,omitempty"`
	// RequestID makes a submission idempotent: an agent that retries after
	// a timeout, under a new name, must not get the work run twice. Of the
	// problems in a namespace that carry the same RequestID, the scheduler
	// plans only the first created and rejects the others with reason code
	// Duplicate and status.duplicateOf naming it. Dry runs, and problems
	// rejected as Duplicate or RateLimited, do not hold a RequestID.
	RequestID string `json:"requestID,omitempty"`
	// AttestedLocation asks for substrates whose declared zone, and so the
	// jurisdiction of its territory, is attested by delay measurements
	// from trusted anchors (an Attestation, package locate), not only
	// declared. Others are dropped with reason code LocationNotAttested.
	AttestedLocation bool `json:"attestedLocation,omitempty"`
	// Submission is the submitter's signature over the problem (package
	// submit): the key of a person or of an agent the mandate delegates
	// to signs the namespace, this spec without the submission, and the
	// mandate's identity. Required when the scheduler or the agent runs
	// with -require-signed; checked whenever present.
	Submission *Submission `json:"submission,omitempty"`
}

// Submission is who asked for the work, provably.
type Submission struct {
	// Signer is the address (physis:...) of the key that signed.
	Signer string `json:"signer"`
	// Mandate is the identity of the mandate it was signed under,
	// "mandate:sha256:..." (the content address of spec.mandate's object).
	Mandate string `json:"mandate"`
	// Signature (base64) is the signer's over the workload identity.
	Signature string `json:"signature"`
}

// WorkloadIdentity is what the scheduler verified of a signed problem; the
// receipt records the same.
type WorkloadIdentity struct {
	// ID is the workload's identity, "workload:sha256:..." over the
	// namespace, the spec and the mandate's identity.
	ID      string `json:"id"`
	Signer  string `json:"signer"`
	Mandate string `json:"mandate"`
}

// DataRef names a dataset by what it is rather than where it is.
type DataRef struct {
	// Digest is the content address, "sha256:" and 64 lowercase hex
	// digits. The agent that uses the data checks the bytes against it
	// first; bytes that do not match fail the move, never the computation.
	Digest string `json:"digest"`
	// Bytes is the size of the dataset; the planner prices the move with it.
	Bytes int64 `json:"bytes"`
	// Holder is the identity address (physis:...) of the substrate that
	// holds the data. The planner learns its zone and jurisdiction by
	// resolving it; a move is a fetch from this identity, under its policy.
	Holder string `json:"holder,omitempty"`
	// Holders are more identities holding the same content (replicas).
	// Substrates that announce the digest in status.holds are holders as
	// well. For every candidate the planner moves the data from the
	// cheapest holder (by the request's policy, under the path's
	// jurisdiction) and lists the others as fallbacks.
	Holders []string `json:"holders,omitempty"`
	// Jurisdictions the data may be sent to, as the holder's policy states
	// them (empty: spec.jurisdictions). The planner orders no move the
	// holder would refuse; if the holder is stricter than declared, the
	// move fails with MoveRefused and the receiver is not planned again.
	Jurisdictions []string `json:"jurisdictions,omitempty"`
}

// Phases of a problem.
const (
	PhasePending = "Pending"
	PhasePlanned = "Planned"
	// PhaseZonePlanned: the global level chose the zone and the earliest
	// start; the site scheduler of that zone chooses the substrate.
	PhaseZonePlanned      = "ZonePlanned"
	PhaseAwaitingApproval = "AwaitingApproval"
	PhaseRunning          = "Running"
	PhaseSucceeded        = "Succeeded"
	PhaseRejected         = "Rejected"
	PhaseFailed           = "Failed"
)

// ProblemStatus carries the plan, the claim and the result.
type ProblemStatus struct {
	Phase      string           `json:"phase,omitempty"`
	Plan       *plan.Candidate  `json:"plan,omitempty"`
	Pareto     []plan.Candidate `json:"pareto,omitempty"`
	Candidates int              `json:"candidates,omitempty"`
	// FeasiblePhysics: every physics on which the outcome is reachable.
	FeasiblePhysics []string `json:"feasiblePhysics,omitempty"`
	Reasons         []string `json:"reasons,omitempty"`
	// ReasonCodes are the stable codes behind Reasons (package reason), for
	// machine callers: why the problem was refused or, when it was planned,
	// why the alternatives were dropped.
	ReasonCodes []string `json:"reasonCodes,omitempty"`
	// DuplicateOf names the problem holding the same spec.requestID when
	// this one was rejected as a duplicate.
	DuplicateOf string     `json:"duplicateOf,omitempty"`
	PlannedAt   *time.Time `json:"plannedAt,omitempty"`
	Replans     int        `json:"replans,omitempty"`
	// Zone and NotBefore are set by the global level when it delegates the
	// choice of substrate to a site; PlannedBy names the level that made the
	// current plan ("global", "site:<zone>" or empty for a single scheduler).
	Zone      string     `json:"zone,omitempty"`
	NotBefore *time.Time `json:"notBefore,omitempty"`
	PlannedBy string     `json:"plannedBy,omitempty"`
	// Claim: the substrate took the work. Replaces binding a pod to a node.
	ClaimedBy string     `json:"claimedBy,omitempty"`
	ClaimedAt *time.Time `json:"claimedAt,omitempty"`
	Result    *Result    `json:"result,omitempty"`
	Message   string     `json:"message,omitempty"`
	// MoveFailures are the moves of spec.data that failed, newest last.
	// The scheduler does not plan a move again to a receiver the holder
	// refused, gives up on data the holder serves corrupted, and gives up
	// after MaxMoveFailures.
	MoveFailures []MoveFailure `json:"moveFailures,omitempty"`
	// Workload is the identity of a signed problem, once the scheduler
	// verified its submission against the mandate.
	Workload *WorkloadIdentity `json:"workload,omitempty"`
}

// MaxMoveFailures is how many failed moves a problem survives before the
// scheduler rejects it.
const MaxMoveFailures = 3

// MoveFailure records one failed move.
type MoveFailure struct {
	// Substrate is the receiver that tried, Holder the identity it asked.
	Substrate string    `json:"substrate"`
	Holder    string    `json:"holder"`
	Code      string    `json:"code"`
	Message   string    `json:"message"`
	At        time.Time `json:"at"`
}

// Result of a finished problem.
type Result struct {
	Quality      float64 `json:"quality"`
	Value        float64 `json:"value"`
	ResultDigest string  `json:"resultDigest"`
	Receipt      string  `json:"receipt"`
	DeviceJoules float64 `json:"deviceJoules"`
	GCO2         float64 `json:"gco2"`
	EUR          float64 `json:"eur,omitempty"`
	// Effort is set when the agent ran another effort than planned (the
	// local level of planning raised it).
	Effort string `json:"effort,omitempty"`
	// MoveBytes and MoveSeconds are what moving spec.data really took (see
	// the receipt's move); the scheduler learns the link's speed from them.
	MoveBytes   int64   `json:"moveBytes,omitempty"`
	MoveSeconds float64 `json:"moveSeconds,omitempty"`
	// MoveVia is the transport the move went over (the receipt's
	// move.via): a move through the mailbox (api-relay) crosses the API
	// server, not the link, and teaches the link nothing.
	MoveVia string `json:"moveVia,omitempty"`
	// MoveLink is the link the data came over: the planned one, or a
	// fallback holder's.
	MoveLink string `json:"moveLink,omitempty"`
	// ReturnedTo is the identity the result was moved back to
	// (spec.returnTo), and ReturnDelivered whether it acknowledged it
	// before the agent reported.
	ReturnedTo      string `json:"returnedTo,omitempty"`
	ReturnDelivered bool   `json:"returnDelivered,omitempty"`
}

// ReturnToHolder in spec.returnTo names the holder the data came from.
const ReturnToHolder = "holder"

// ReceiptSpec is the signed record (P9); see package receipt.
type ReceiptSpec = receipt.Receipt

// LinkSpec is a network path between zones as an object with a price
// (design section 4.4): energy per byte, latency, bandwidth, and the
// jurisdictions the path crosses.
type LinkSpec struct {
	From              string   `json:"from"`
	To                string   `json:"to"`
	JPerByte          float64  `json:"jPerByte"`
	LatencySeconds    float64  `json:"latencySeconds,omitempty"`
	BytesPerSecond    float64  `json:"bytesPerSecond,omitempty"`
	PathJurisdictions []string `json:"pathJurisdictions,omitempty"`
	Source            string   `json:"source"`
	// Windows are the link's contact plan (link.go): when it carries data.
	// Empty means always. Disrupted, when set, is a stretch in which it
	// carries nothing whatever the plan says.
	Windows   []LinkWindow    `json:"windows,omitempty"`
	Disrupted *LinkDisruption `json:"disrupted,omitempty"`
}

// MessageSpec is one relayed message between identities (package identity):
// a request, a response, a part of a bundle or an acknowledgement. The
// payload is sealed to the recipient's box key and the signature is the
// sender's identity key over every other field, so the API server, and
// whoever can read or write the object, can drop or delay a message but can
// neither read nor change it.
type MessageSpec struct {
	// To and From are identity addresses (physis:...).
	To   string `json:"to"`
	From string `json:"from"`
	// Kind is request, response, bundle or ack.
	Kind string `json:"kind"`
	// Nonce (hex) ties a response to its request, and the parts of a
	// bundle to each other and to their acknowledgement.
	Nonce string `json:"nonce"`
	// Prekey (hex) names the recipient's signed prekey the payload was
	// also sealed to; empty when it was sealed to the box key alone.
	Prekey    string    `json:"prekey,omitempty"`
	Payload   []byte    `json:"payload"`
	Signature []byte    `json:"signature"`
	Expires   time.Time `json:"expires"`
}
