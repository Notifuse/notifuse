package decision

import "time"

// AdmissionRequest is what is known of a direct send when it arrives.
type AdmissionRequest struct {
	DemoMode bool
	// ConflictingIdentifiers tells whether the identifiers given name different contacts. It is
	// false for a caller that cannot write contacts: only its email is read (ResolveContact).
	ConflictingIdentifiers bool
	// AlreadyKnown tells whether an email holds the same external ID. One still to be sent, sent
	// or skipped does, and so does any email of the previous engine. One that failed, expired or
	// was cancelled in this engine does not: its key can be used again.
	AlreadyKnown bool
	// Waiting is how many direct emails wait to be sent, and Limit how many may.
	Waiting int
	Limit   int
}

// Admission is what to answer to a direct send.
type Admission string

const (
	AdmissionCreate         Admission = "create"
	AdmissionReturnExisting Admission = "return_existing"
	AdmissionRefuseDemo     Admission = "refuse_demo"
	AdmissionRefuseConflict Admission = "refuse_conflict"
	AdmissionRefuseBusy     Admission = "refuse_busy"
)

// Admit returns what to answer to a direct send. An email already known is returned even when
// the engine is full, so that a caller that retries learns that its first call worked.
func Admit(request AdmissionRequest) Admission {
	switch {
	case request.DemoMode:
		return AdmissionRefuseDemo
	case request.ConflictingIdentifiers:
		return AdmissionRefuseConflict
	case request.AlreadyKnown:
		return AdmissionReturnExisting
	case request.Waiting >= request.Limit:
		return AdmissionRefuseBusy
	}
	return AdmissionCreate
}

// ContactMatch is how the contact of a direct send is found.
type ContactMatch string

const (
	ContactMatchByEmail          ContactMatch = "email"
	ContactMatchByAllIdentifiers ContactMatch = "all_identifiers"
	ContactMatchRefused          ContactMatch = "refused"
)

// ContactRequest is what a direct send says of its contact.
type ContactRequest struct {
	// CanWriteContacts tells whether the caller is allowed to write contacts.
	CanWriteContacts bool
	HasEmail         bool
	// ConflictingIdentifiers tells whether the identifiers given name different contacts.
	ConflictingIdentifiers bool
}

// ResolveContact returns how the contact of a direct send is found, and whether the fields
// given are written on it. A caller that cannot write contacts names one by its email only,
// and writes nothing: its other identifiers are not read, so they cannot conflict.
func ResolveContact(request ContactRequest) (match ContactMatch, writesFields bool) {
	if !request.CanWriteContacts {
		if request.HasEmail {
			return ContactMatchByEmail, false
		}
		return ContactMatchRefused, false
	}
	if request.ConflictingIdentifiers {
		return ContactMatchRefused, false
	}
	return ContactMatchByAllIdentifiers, true
}

// RelaunchRequest is what is known of an email when a user asks to send it again.
type RelaunchRequest struct {
	// Accepted tells whether a provider is known to have taken the email.
	Accepted bool
	// Concluded tells whether no attempt can still be running.
	Concluded bool
	// HasInputs tells whether what the email was built from is still there, and recent enough.
	HasInputs bool
	// ExternalIDFree tells whether no other email holds its external ID, in the sense of
	// AdmissionRequest.AlreadyKnown.
	ExternalIDFree bool
	DemoMode       bool
	// Waiting is how many direct emails wait to be sent, and Limit how many may.
	Waiting int
	Limit   int
}

// RelaunchRefusal is why an email cannot be sent again.
type RelaunchRefusal string

const (
	RelaunchAllowed           RelaunchRefusal = ""
	RelaunchAlreadyAccepted   RelaunchRefusal = "already_accepted"
	RelaunchStillRunning      RelaunchRefusal = "still_running"
	RelaunchInputsGone        RelaunchRefusal = "inputs_gone"
	RelaunchExternalIDReused  RelaunchRefusal = "external_id_reused"
	RelaunchRefusedInDemoMode RelaunchRefusal = "demo_mode"
	RelaunchRefusedWhenBusy   RelaunchRefusal = "busy"
)

// CanRelaunch returns RelaunchAllowed, or the first reason not to send an email again.
func CanRelaunch(request RelaunchRequest) RelaunchRefusal {
	switch {
	case request.Accepted:
		return RelaunchAlreadyAccepted
	case !request.Concluded:
		return RelaunchStillRunning
	case !request.HasInputs:
		return RelaunchInputsGone
	case !request.ExternalIDFree:
		return RelaunchExternalIDReused
	case request.DemoMode:
		return RelaunchRefusedInDemoMode
	case request.Waiting >= request.Limit:
		return RelaunchRefusedWhenBusy
	}
	return RelaunchAllowed
}

// MaxABTestDuration is the longest an A/B test can last before its winner is chosen.
const MaxABTestDuration = 72 * time.Hour

// ValidABTest reports whether the settings of an A/B test are accepted.
func ValidABTest(samplePercent, variations int, duration time.Duration) bool {
	return samplePercent >= 1 && samplePercent <= 100 &&
		variations >= 2 &&
		duration > 0 && duration <= MaxABTestDuration
}

// SampleSize returns how many contacts take part in an A/B test: the size computed from the
// percentage, raised so that every variation has a contact, within the audience.
func SampleSize(computed, variations, audience int) int {
	return max(min(max(computed, variations), audience), 0)
}

// VariationForRank returns the variation, numbered from 1, that a contact of the sample gets.
// Ranks start at 0 and take each variation in turn. It returns 0, which is no variation, for a
// negative rank or when there is no variation to give.
func VariationForRank(rank, variations int) int {
	if rank < 0 || variations < 1 {
		return 0
	}
	return rank%variations + 1
}

// VariationResult is what a variation obtained: the opens or clicks counted, out of the emails
// that could be counted. Both are at most the size of an audience, an INTEGER in the database, so
// that their products fit.
type VariationResult struct {
	Hits    int64
	Tracked int64
}

// Beats reports whether a variation did better than the best one so far. The rates are compared
// as products, so nothing is rounded. A variation nothing was counted for beats none, and loses
// to any that was counted. On a tie the earlier variation stays.
func (challenger VariationResult) Beats(best VariationResult) bool {
	if challenger.Tracked <= 0 {
		return false
	}
	if best.Tracked <= 0 {
		return true
	}
	return challenger.Hits*best.Tracked > best.Hits*challenger.Tracked
}

// BroadcastField is a setting of a broadcast.
type BroadcastField string

const (
	BroadcastFieldName       BroadcastField = "name"
	BroadcastFieldTemplate   BroadcastField = "template"
	BroadcastFieldSubject    BroadcastField = "subject"
	BroadcastFieldPreheader  BroadcastField = "preheader"
	BroadcastFieldSender     BroadcastField = "sender"
	BroadcastFieldReplyTo    BroadcastField = "reply_to"
	BroadcastFieldDataFeed   BroadcastField = "data_feed"
	BroadcastFieldAudience   BroadcastField = "audience"
	BroadcastFieldCommercial BroadcastField = "commercial"
	BroadcastFieldTracking   BroadcastField = "tracking"
	BroadcastFieldABTest     BroadcastField = "ab_test"
)

// EditableWhilePaused reports whether a setting can change once a broadcast has started, while
// it is paused. What decides who receives the emails, and how they are counted, cannot; nor can
// a setting it does not know.
func EditableWhilePaused(field BroadcastField) bool {
	switch field {
	case BroadcastFieldName, BroadcastFieldTemplate, BroadcastFieldSubject, BroadcastFieldPreheader,
		BroadcastFieldSender, BroadcastFieldReplyTo, BroadcastFieldDataFeed:
		return true
	}
	return false
}
