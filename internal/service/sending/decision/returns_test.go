package decision

import (
	"testing"
	"time"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/stretchr/testify/assert"
)

func TestNextDeliveryState(t *testing.T) {
	const (
		none, soft       = domain.DeliveryStateNone, domain.DeliveryStateSoftBounced
		delivered, hard  = domain.DeliveryStateDelivered, domain.DeliveryStateHardBounced
		complained       = domain.DeliveryStateComplained
		empty, something = domain.DeliveryState(""), domain.DeliveryState("something_else")
	)
	states := []domain.DeliveryState{empty, none, soft, delivered, hard, complained, something}
	// One row per current state, one column per reported state.
	want := map[domain.DeliveryState][]domain.DeliveryState{
		empty:      {empty, empty, soft, delivered, hard, complained, empty},
		none:       {none, none, soft, delivered, hard, complained, none},
		soft:       {soft, soft, soft, delivered, hard, complained, soft},
		delivered:  {delivered, delivered, delivered, delivered, hard, complained, delivered},
		hard:       {hard, hard, hard, hard, hard, complained, hard},
		complained: {complained, complained, complained, complained, complained, complained, complained},
		something:  {empty, none, soft, delivered, hard, complained, something},
	}
	for _, current := range states {
		for i, reported := range states {
			assert.Equal(t, want[current][i], NextDeliveryState(current, reported), "current %q, reported %q", current, reported)
		}
	}
}

func TestReportedDeliveryState(t *testing.T) {
	want := map[domain.SendReturnKind]domain.DeliveryState{
		domain.SendReturnKindDelivered:   domain.DeliveryStateDelivered,
		domain.SendReturnKindSoftBounce:  domain.DeliveryStateSoftBounced,
		domain.SendReturnKindHardBounce:  domain.DeliveryStateHardBounced,
		domain.SendReturnKindComplaint:   domain.DeliveryStateComplained,
		domain.SendReturnKindOtherBounce: "",
		domain.SendReturnKindUnsubscribe: "",
		domain.SendReturnKindOpen:        "",
		domain.SendReturnKindClick:       "",
		domain.SendReturnKindReply:       "",
		domain.SendReturnKindAutoReply:   "",
		"":                               "",
		"something_else":                 "",
	}
	for kind, state := range want {
		assert.Equal(t, state, ReportedDeliveryState(kind), "%q", kind)
	}
}

// The flags are delivered, bounced and complained.
func TestPreviousEngineDeliveryState(t *testing.T) {
	forEachFlags(t, []flagRow[domain.DeliveryState]{
		{"--y", domain.DeliveryStateComplained},
		{"-yn", domain.DeliveryStateHardBounced},
		{"ynn", domain.DeliveryStateDelivered},
		{"nnn", domain.DeliveryStateNone},
	}, func(t *testing.T, flags []bool, want domain.DeliveryState) {
		assert.Equal(t, want, PreviousEngineDeliveryState(flags[0], flags[1], flags[2]))
	})
}

// The flags are signed and tracked.
//
// Requirements: SEND-003.
func TestProvesAcceptance(t *testing.T) {
	always := []flagRow[bool]{{"--", true}}
	never := []flagRow[bool]{{"--", false}}
	tests := map[domain.SendReturnKind][]flagRow[bool]{
		domain.SendReturnKindDelivered:   always,
		domain.SendReturnKindSoftBounce:  always,
		domain.SendReturnKindHardBounce:  always,
		domain.SendReturnKindOtherBounce: always,
		domain.SendReturnKindComplaint:   always,
		domain.SendReturnKindReply:       always,
		domain.SendReturnKindAutoReply:   always,
		domain.SendReturnKindUnsubscribe: {{"y-", true}, {"n-", false}},
		domain.SendReturnKindOpen:        {{"-y", true}, {"-n", false}},
		domain.SendReturnKindClick:       {{"y-", true}, {"ny", true}, {"nn", false}},
		"":                               never,
		"something_else":                 never,
	}
	for kind, rows := range tests {
		t.Run(string(kind), func(t *testing.T) {
			forEachFlags(t, rows, func(t *testing.T, flags []bool, want bool) {
				assert.Equal(t, want, ProvesAcceptance(AcceptanceClue{Kind: kind, Signed: flags[0], Tracked: flags[1]}))
			})
		})
	}
}

func TestEventTime(t *testing.T) {
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	tests := map[string]struct {
		reported time.Time
		at       time.Time
		believed bool
	}{
		"in the past":           {now.Add(-48 * time.Hour), now.Add(-48 * time.Hour), true},
		"now":                   {now, now, true},
		"a little ahead":        {now.Add(time.Second), now, true},
		"at the bound":          {now.Add(5 * time.Minute), now, true},
		"just beyond the bound": {now.Add(5*time.Minute + time.Nanosecond), now, false},
		"far ahead":             {now.Add(24 * time.Hour), now, false},
		"no date":               {time.Time{}, now, false},
		"a Unix time of zero":   {time.Unix(0, 0), now, false},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			at, believed := EventTime(tt.reported, now)
			assert.True(t, tt.at.Equal(at), "%s", at)
			assert.Equal(t, tt.believed, believed)
		})
	}
}

func TestRefusalAgainstALaterChoice(t *testing.T) {
	at := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	before, after := at.Add(-time.Microsecond), at.Add(time.Microsecond)

	assert.True(t, Suppresses(at, nil))
	assert.True(t, Suppresses(at, &before))
	assert.False(t, Suppresses(at, &at), "at the same instant the lift wins")
	assert.False(t, Suppresses(at, &after))

	assert.True(t, Unsubscribes(at, nil))
	assert.True(t, Unsubscribes(at, &before))
	assert.True(t, Unsubscribes(at, &at), "at the same instant the refusal wins")
	assert.False(t, Unsubscribes(at, &after))
}

func TestRecountLiftsSoftBlock(t *testing.T) {
	at := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	for _, origin := range []domain.SuppressionOrigin{domain.SuppressionOriginProviderWebhook, domain.SuppressionOriginProviderAPIRefusal, domain.SuppressionOriginSMTPRcptRefusal,
		domain.SuppressionOriginSoftBounceThreshold, domain.SuppressionOriginMigration, "", "unknown"} {
		for left := 0; left <= softBounceThreshold+1; left++ {
			enough := left >= 5
			assert.Equal(t, !enough && origin != domain.SuppressionOriginMigration, RecountLiftsSoftBlock(origin, at.Add(-time.Second), at, left), "%q, earlier, %d left", origin, left)
			assert.Equal(t, !enough, RecountLiftsSoftBlock(origin, at, at, left), "%q, then, %d left", origin, left)
			assert.Equal(t, !enough, RecountLiftsSoftBlock(origin, at.Add(time.Second), at, left), "%q, later, %d left", origin, left)
		}
	}
}

func TestDeliveryLiftsSoftBlock(t *testing.T) {
	at := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	assert.True(t, DeliveryLiftsSoftBlock(domain.SendRoleTransactional, at.Add(time.Second), at))
	assert.True(t, DeliveryLiftsSoftBlock(domain.SendRoleTransactional, at, at))
	assert.False(t, DeliveryLiftsSoftBlock(domain.SendRoleTransactional, at.Add(-time.Second), at))
	for _, role := range []domain.SendRole{domain.SendRoleMarketing, "", "something_else"} {
		assert.False(t, DeliveryLiftsSoftBlock(role, at.Add(time.Second), at), "%q", role)
	}
}

func TestClassifyBounce(t *testing.T) {
	const hard, soft, other = domain.SendReturnKindHardBounce, domain.SendReturnKindSoftBounce, domain.SendReturnKindOtherBounce
	sendGrid := func(kind, category, reason string) domain.BounceInput {
		return domain.BounceInput{Provider: domain.EmailProviderKindSendGrid, Type: kind, Subtype: category, Diagnostic: reason}
	}
	mailgun := func(category, reason string) domain.BounceInput {
		return domain.BounceInput{Provider: domain.EmailProviderKindMailgun, Type: "Failed", Subtype: category, Diagnostic: reason}
	}
	tests := []struct {
		bounce domain.BounceInput
		want   domain.SendReturnKind
	}{
		{sendGrid("bounce", "Invalid Address", "550 5.1.1 unknown"), hard},
		{sendGrid("bounce", "", ""), hard},
		{sendGrid("bounce", "Content", "550 spam"), other},
		{sendGrid("blocked", "Content", ""), other},
		{sendGrid("blocked", "Reputation", ""), other},
		{sendGrid("blocked", " frequency/volume ", ""), other},
		{sendGrid("blocked", "", ""), soft},
		{sendGrid("blocked", "Mailbox Unavailable", ""), soft},
		{sendGrid("dropped", "Dropped", "Unsubscribed Address"), other},
		{sendGrid("dropped", "Dropped", "Group Unsubscribe"), other},
		{sendGrid("dropped", "Dropped", "Spam Reporting Address"), other},
		{sendGrid("dropped", "Dropped", "Invalid SMTPAPI header"), other},
		{sendGrid("dropped", "Dropped", "Invalid Template"), other},
		{sendGrid("dropped", "Dropped", "Template Render Failure"), other},
		{sendGrid("dropped", "Dropped", "Domain is not allowed"), other},
		{sendGrid("dropped", "Dropped", "Expired"), other},
		{sendGrid("dropped", "Dropped", "BOUNCED ADDRESS"), soft},
		{sendGrid("dropped", "Dropped", "a reason nobody documented"), soft},
		{sendGrid("dropped", "Dropped", ""), soft},
		{sendGrid("blocked", "", "Expired"), soft},

		{mailgun("HardBounce", "suppress-unsubscribe"), other},
		{mailgun("HardBounce", "Suppress-Complaint"), other},
		{mailgun("HardBounce", "suppress-bounce"), hard},
		{mailgun("HardBounce", "bounce"), hard},
		{mailgun("SoftBounce", "generic"), soft},

		// The reasons of a provider mean nothing at another one.
		{domain.BounceInput{Provider: domain.EmailProviderKindSMTP, Type: "Bounce", Subtype: "hardbounce", Diagnostic: "suppress-unsubscribe"}, hard},
		{domain.BounceInput{Provider: domain.EmailProviderKindSES, Type: "Permanent", Subtype: "content"}, hard},
		{domain.BounceInput{Provider: domain.EmailProviderKindSES, Type: "Transient", Subtype: "ContentRejected"}, other},
		{domain.BounceInput{Provider: domain.EmailProviderKindPostmark, Type: "AutoResponder"}, other},
		{domain.BounceInput{}, soft},
	}
	for _, tt := range tests {
		assert.Equal(t, tt.want, ClassifyBounce(tt.bounce), "%+v", tt.bounce)
	}
}

func TestRoleOfEmail(t *testing.T) {
	const marketing, transactional = domain.SendRoleMarketing, domain.SendRoleTransactional
	for source, want := range map[domain.SendSource]domain.SendRole{
		domain.SendSourceBroadcast: marketing, domain.SendSourceAutomation: marketing, domain.SendSourceTransactional: transactional,
		domain.SendSourceSMTPRelay: transactional, domain.SendSourceAuthHook: transactional, domain.SendSourceDoubleOptin: transactional,
	} {
		assert.Equal(t, want, RoleOfEmail(source, false), source)
		assert.Equal(t, want, RoleOfEmail(source, true), source)
	}
	assert.Equal(t, transactional, RoleOfEmail("", true))
	assert.Equal(t, marketing, RoleOfEmail("", false))
}

func TestCountsSoftBounce(t *testing.T) {
	for state, want := range map[domain.DeliveryState]bool{
		"": true, domain.DeliveryStateNone: true, domain.DeliveryStateSoftBounced: true,
		domain.DeliveryStateDelivered: false, domain.DeliveryStateHardBounced: false, domain.DeliveryStateComplained: false, "unknown": false,
	} {
		assert.Equal(t, want, CountsSoftBounce(state), "%q", state)
	}
}

func TestPassingFailure(t *testing.T) {
	for _, state := range []string{"", "0", "08006", "40001", "40P01", "53300", "55P03", "57014", "57P01", "58030"} {
		assert.True(t, PassingFailure(state), "%q", state)
	}
	for _, state := range []string{"22001", "23505", "42P01", "P0001", "XX000", "42", "25006"} {
		assert.False(t, PassingFailure(state), "%q", state)
	}
}
