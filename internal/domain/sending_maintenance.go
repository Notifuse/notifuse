package domain

// SendPurge is a table of the sending engine whose rows go once nothing needs them any more.
type SendPurge string

const (
	// SendPurgeInputs are what the emails that are over were built from.
	SendPurgeInputs SendPurge = "send_request_inputs"
	// SendPurgeEffects are the side effects that were carried out.
	SendPurgeEffects SendPurge = "outbox"
	// SendPurgeProviderEvents are the events no provider will send again.
	SendPurgeProviderEvents SendPurge = "provider_events"
	// SendPurgeCapBuckets are the hours that no cap counts any more.
	SendPurgeCapBuckets SendPurge = "integration_cap_buckets"
	// SendPurgeAddresses are the addresses nothing is known of any more.
	SendPurgeAddresses SendPurge = "address_states"
	// SendPurgeCopies are the audiences of the broadcasts that are over, and SendPurgeStrayCopies those
	// that belong to no broadcast, or to a departure it gave up.
	SendPurgeCopies      SendPurge = "broadcast_recipients"
	SendPurgeStrayCopies SendPurge = "stray_broadcast_recipients"
)

// SendPurges are all of them.
var SendPurges = []SendPurge{SendPurgeInputs, SendPurgeEffects, SendPurgeProviderEvents, SendPurgeCapBuckets, SendPurgeAddresses, SendPurgeCopies, SendPurgeStrayCopies}
