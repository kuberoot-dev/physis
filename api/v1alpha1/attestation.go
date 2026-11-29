package v1alpha1

import "time"

// AttestationSpec holds the evidence about where one substrate is: the
// signed delay measurements anchors made of it (package locate). There is
// one Attestation per substrate, named after it. It is a resource of its
// own, not a condition in the Substrate's status, for two reasons: the
// substrate's agent rewrites its whole status with every heartbeat, which
// would erase what others wrote there; and the writers are the anchors,
// several of them, each keeping its own latest measurement, not the
// substrate being attested.
type AttestationSpec struct {
	Substrate string `json:"substrate"`
	// Identity is the substrate's identity address when measured; a
	// substrate that changed its key is measured again.
	Identity     string              `json:"identity"`
	Measurements []MeasurementRecord `json:"measurements,omitempty"`
}

// MeasurementRecord is one anchor's signed measurement: the target
// answered the anchor's nonce with its identity key (Answer) within
// RTTNanoseconds, the fastest of Probes challenges at At. Signature is the
// anchor's identity key over every other field.
type MeasurementRecord struct {
	Anchor         string    `json:"anchor"`
	Target         string    `json:"target"`
	Nonce          string    `json:"nonce"`
	Answer         []byte    `json:"answer"`
	RTTNanoseconds int64     `json:"rttNanoseconds"`
	Probes         int       `json:"probes"`
	At             time.Time `json:"at"`
	Signature      []byte    `json:"signature"`
}

// AttestationStatus is the verdict the last anchor to write computed from
// the measurements. It is for people: whoever relies on an attestation
// (the scheduler, a sending agent) checks the measurements itself against
// the anchors it trusts and never reads this.
type AttestationStatus struct {
	Status       string    `json:"status,omitempty"`
	Zone         string    `json:"zone,omitempty"`
	Jurisdiction string    `json:"jurisdiction,omitempty"`
	Anchors      []string  `json:"anchors,omitempty"`
	Confidence   float64   `json:"confidence,omitempty"`
	MarginKm     float64   `json:"marginKm,omitempty"`
	AttestedAt   time.Time `json:"attestedAt,omitzero"`
	Expires      time.Time `json:"expires,omitzero"`
	Reasons      []string  `json:"reasons,omitempty"`
	CheckedBy    string    `json:"checkedBy,omitempty"`
	CheckedAt    time.Time `json:"checkedAt,omitzero"`
}
