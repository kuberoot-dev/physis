// Package reason defines the stable, machine-readable codes physis gives for
// refusing work or rejecting a way to run it (principle P14). The free-text
// reasons stay for people; an agent branches on the codes, which do not change
// when the wording does. A code names a cause, not a component: the same code
// is used whether the scheduler, the planner or a mandate found it.
package reason

// Codes. New codes may be added; existing ones are never renamed or reused.
const (
	// ZoneNotAllowed: the substrate's zone is outside the zones the problem
	// (or its mandate) allows.
	ZoneNotAllowed = "ZoneNotAllowed"
	// JurisdictionNotAllowed: the operator's jurisdiction, or one a data
	// path crosses, is outside the jurisdictions the problem allows.
	JurisdictionNotAllowed = "JurisdictionNotAllowed"
	// BudgetExceeded: the predicted energy, money or carbon is over the
	// problem's budget.
	BudgetExceeded = "BudgetExceeded"
	// QualityUnreachable: the learned lower bound on reaching the quality
	// target is below the requested confidence.
	QualityUnreachable = "QualityUnreachable"
	// DeadlineTooShort: the run would finish after the deadline.
	DeadlineTooShort = "DeadlineTooShort"
	// NoLink: the problem's data cannot reach the substrate's zone.
	NoLink = "NoLink"
	// GridUnavailable: no grid forecast for the substrate's zone, so its
	// carbon and price cannot be predicted.
	GridUnavailable = "GridUnavailable"
	// NoSubstrates: no live substrate could take the work at all.
	NoSubstrates = "NoSubstrates"
	// InvalidRequest: the problem itself cannot be resolved (unknown
	// instance, class or shape).
	InvalidRequest = "InvalidRequest"
	// MandateInvalid: the named mandate is missing, not signed by a trusted
	// person's key, or covers another namespace.
	MandateInvalid = "MandateInvalid"
	// MandateDenied: the mandate is valid but does not admit this plan
	// (expired, zone not delegated, daily budget spent).
	MandateDenied = "MandateDenied"
	// Duplicate: another problem in the namespace carries the same
	// spec.requestID; status.duplicateOf names it.
	Duplicate = "Duplicate"
	// RateLimited: the namespace submitted more new problems than the
	// scheduler admits per window; retry later, under a new name.
	RateLimited = "RateLimited"
	// DataUnavailable: the identity named as the holder of spec.data does
	// not resolve to a live substrate, or the receiver does not have the
	// data it was planned to hold.
	DataUnavailable = "DataUnavailable"
	// MoveRefused: the holder refused to send the data to the receiver
	// (its policy, by the receiver's authenticated identity).
	MoveRefused = "MoveRefused"
	// MoveFailed: the move did not complete (holder unreachable, transfer
	// broken, receiver unable to fetch).
	MoveFailed = "MoveFailed"
	// DataCorrupt: the bytes the holder served do not match spec.data's
	// digest; they were not used.
	DataCorrupt = "DataCorrupt"
	// NoContact: the link the data must cross is scheduled (contact
	// windows) or disrupted, and no window lets the data arrive in time
	// for the deadline.
	NoContact = "NoContact"
	// LocationNotAttested: the problem asks for an attested jurisdiction
	// and the substrate's declared zone is not attested by delay
	// measurements from trusted anchors (missing, stale, refuted or
	// inconclusive).
	LocationNotAttested = "LocationNotAttested"
	// SignatureMissing: signed submissions are required and the problem
	// carries none (spec.submission).
	SignatureMissing = "SignatureMissing"
	// SignatureInvalid: spec.submission does not verify: wrong signature,
	// malformed signer, a mandate identity that is not the named mandate's,
	// or no requestID to protect it from being replayed.
	SignatureInvalid = "SignatureInvalid"
	// SignerNotDelegated: the signature verifies, but its key is neither the
	// mandate's principal nor a delegate valid now, or no mandate is named.
	SignerNotDelegated = "SignerNotDelegated"
)

// Descriptions explains every code in one line, for tool schemas and docs.
var Descriptions = map[string]string{
	ZoneNotAllowed:         "the zone is outside the zones the problem or its mandate allows",
	JurisdictionNotAllowed: "the operator's jurisdiction or a data path's is outside the allowed jurisdictions",
	BudgetExceeded:         "predicted joules, euros or grams of CO2e exceed the budget",
	QualityUnreachable:     "the quality target cannot be reached with the requested confidence",
	DeadlineTooShort:       "the run would finish after the deadline",
	NoLink:                 "the problem's data has no allowed path to the substrate's zone",
	GridUnavailable:        "no grid forecast for the zone",
	NoSubstrates:           "no live substrate could take the work",
	InvalidRequest:         "the problem cannot be resolved (instance, class or shape)",
	MandateInvalid:         "the mandate is missing, wrongly signed or covers another namespace",
	MandateDenied:          "the mandate is valid but does not admit this plan",
	Duplicate:              "another problem in the namespace has the same requestID (see status.duplicateOf)",
	RateLimited:            "too many new problems from this namespace; retry later",
	DataUnavailable:        "the holder of the data is not a live substrate, or the data is not where it was planned",
	MoveRefused:            "the holder refused to send the data to the receiver",
	MoveFailed:             "moving the data to the receiver did not complete",
	DataCorrupt:            "the data served does not match its digest and was not used",
	NoContact:              "no contact window of the data's link lets the data arrive before the deadline",
	LocationNotAttested:    "the substrate's declared zone is not attested by delay measurements from trusted anchors",
	SignatureMissing:       "signed submissions are required and the problem has no spec.submission",
	SignatureInvalid:       "spec.submission does not verify against the problem and its mandate",
	SignerNotDelegated:     "the signer is not the mandate's principal or a delegate valid now",
}

// All lists the codes in a stable order.
func All() []string {
	return []string{ZoneNotAllowed, JurisdictionNotAllowed, BudgetExceeded, QualityUnreachable, DeadlineTooShort,
		NoLink, GridUnavailable, NoSubstrates, InvalidRequest, MandateInvalid, MandateDenied, Duplicate, RateLimited,
		DataUnavailable, MoveRefused, MoveFailed, DataCorrupt, NoContact, LocationNotAttested, SignatureMissing, SignatureInvalid, SignerNotDelegated}
}

// Add appends code to codes unless it is already there, keeping the order in
// which codes were first seen.
func Add(codes []string, code string) []string {
	for _, c := range codes {
		if c == code {
			return codes
		}
	}
	return append(codes, code)
}
