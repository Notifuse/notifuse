package schema

import "strings"

// FrozenEmailKeyedDefinitions lists the definitions written for the schema in which a
// contact is keyed by its email address, as it stood before 46.0. Migrations up to 45
// install them on databases that still have that schema, so their text must never
// change: a migration that already shipped keeps installing exactly what it shipped.
//
// The definitions for the current schema, keyed by contacts.id, carry other names (the
// same name followed by V46) and are the only ones a new workspace and the contact
// identity part of v46 use. Two tests hold the line: one pins the text of every entry
// here by its hash, the other checks which side of the line each caller stands on.
func FrozenEmailKeyedDefinitions() map[string]string {
	join := func(statements []string) string { return strings.Join(statements, ";\n") }
	return map[string]string{
		"TrackContactChangesFunction":                TrackContactChangesFunction(),
		"TrackContactListChangesFunction":            TrackContactListChangesFunction(),
		"TrackContactSegmentChangesFunction":         TrackContactSegmentChangesFunction(),
		"TrackMessageHistoryChangesFunction":         TrackMessageHistoryChangesFunction(),
		"ApplyMessageStatusToContactListsFunction":   ApplyMessageStatusToContactListsFunction(),
		"WebhookContactsTriggerFunction":             WebhookContactsTriggerFunction(),
		"WebhookContactListsTriggerFunction":         WebhookContactListsTriggerFunction(),
		"WebhookContactSegmentsTriggerFunction":      WebhookContactSegmentsTriggerFunction(),
		"WebhookMessageHistoryTriggerFunction":       WebhookMessageHistoryTriggerFunction(),
		"WebhookCustomEventsTriggerFunction":         WebhookCustomEventsTriggerFunction(),
		"AutomationEnrollContactFunction":            AutomationEnrollContactFunction(),
		"AutomationEnrollContactWithTriggerFunction": AutomationEnrollContactWithTriggerFunction(),
		"AutomationEnrollContactRelayFunction":       AutomationEnrollContactRelayFunction(),
		"ContactOptOutStatements":                    join(ContactOptOutStatements()),
		"RestoreContactOptOutsFunction":              RestoreContactOptOutsFunction(),
		"ContactEngagementStatements":                join(ContactEngagementStatements()),
		"DataRetentionStatements":                    join(DataRetentionStatements()),
		"ContactRetentionExpiresAtFunction":          ContactRetentionExpiresAtFunction(),
		"RetentionExpiresWithinCondition":            RetentionExpiresWithinCondition("c", "$1"),
		"WebAnalyticsTableDefinitions":               join(WebAnalyticsTableDefinitions()),
	}
}
