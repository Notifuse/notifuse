//go:build integration

package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/service/sending/decision"
)

const (
	testLease          = 90 * time.Second
	testDepartureLease = 10 * time.Minute
)

var testDeparture = domain.BroadcastDeparture{Timezone: "Europe/Paris", Within: 9 * time.Minute}

// testBroadcast is a broadcast written in SQL. Its zero value is a commercial one to the list "news",
// scheduled for now, with one variation.
type testBroadcast struct {
	id            string
	noCommercial  bool
	noList        bool
	segments      []string
	test          domain.BroadcastTestSettings
	templateID    string
	dueIn         time.Duration
	recipientFeed string
}

func (b *sendingBench) addList(id string, doubleOptin bool) {
	b.t.Helper()
	mustExec(b.t, b.db, `INSERT INTO lists (id, name, description, is_double_optin, is_public) VALUES ($1::text, $1::text, '', $2, true)`, id, doubleOptin)
}

func (b *sendingBench) addToList(contactID, listID string, status domain.ContactListStatus) {
	b.t.Helper()
	mustExec(b.t, b.db, `INSERT INTO contact_lists (contact_id, list_id, status) VALUES ($1, $2, $3)`, contactID, listID, status)
}

// addSubscribers adds count contacts to a list, and returns their ids.
func (b *sendingBench) addSubscribers(listID string, count int) []string {
	b.t.Helper()
	return queryStrings(b.t, b.db, fmt.Sprintf(`WITH added AS (INSERT INTO contacts (email, first_name) SELECT 'reader' || n || '@example.test', 'Reader ' || n FROM generate_series(1, %d) n RETURNING id),
		listed AS (INSERT INTO contact_lists (contact_id, list_id, status) SELECT id, '%s', 'active' FROM added)
		SELECT id FROM added`, count, listID))
}

func (b *sendingBench) addBroadcast(broadcast testBroadcast) string {
	b.t.Helper()
	if broadcast.id == "" {
		broadcast.id = "campaign"
	}
	if broadcast.templateID == "" {
		broadcast.templateID = "letter"
	}
	if broadcast.test.Variations == nil {
		broadcast.test.Variations = []domain.BroadcastVariation{{VariationName: "A", TemplateID: broadcast.templateID, SenderID: "main"}}
	}
	audience := domain.AudienceSettings{List: "news", Segments: broadcast.segments, ExcludeUnsubscribed: !broadcast.noCommercial}
	if broadcast.noList {
		audience.List = ""
	}
	feed := domain.DataFeedSettings{}
	if broadcast.recipientFeed != "" {
		feed.RecipientFeed = &domain.RecipientFeedSettings{Enabled: true, URL: broadcast.recipientFeed, Headers: []domain.DataFeedHeader{}}
	}
	mustExec(b.t, b.db, `INSERT INTO broadcasts (id, workspace_id, name, status, audience, schedule, test_settings, data_feed, commercial, scheduled_at, next_due_at, created_at, updated_at)
		VALUES ($1, $2, 'The letter', 'scheduled', $3, '{}', $4, $5, $6, clock_timestamp() + $7::interval, clock_timestamp() + $7::interval, now(), now())`,
		broadcast.id, b.id, audience, broadcast.test, feed, !broadcast.noCommercial, fmt.Sprintf("%d milliseconds", broadcast.dueIn.Milliseconds()))
	return broadcast.id
}

// twoVariations is an A/B test of the templates "letter" and "other".
func twoVariations(percent int) domain.BroadcastTestSettings {
	return domain.BroadcastTestSettings{Enabled: true, SamplePercentage: percent, TestDurationHours: 1, Variations: []domain.BroadcastVariation{
		{VariationName: "A", TemplateID: "letter", SenderID: "main"}, {VariationName: "B", TemplateID: "other", SenderID: "main"},
	}}
}

// hold takes the broadcast that is due, as the run of a server does.
func (b *sendingBench) hold() domain.BroadcastRun {
	b.t.Helper()
	run, err := b.repo.ClaimBroadcast(context.Background(), b.id, testLease, testDepartureLease)
	require.NoError(b.t, err)
	require.NotNil(b.t, run, "no broadcast is due")
	return *run
}

// depart starts the broadcast that is due, and returns the run that still holds it.
func (b *sendingBench) depart() domain.BroadcastRun {
	b.t.Helper()
	run := b.hold()
	require.NoError(b.t, b.repo.DepartBroadcast(context.Background(), b.id, run, testDeparture))
	return run
}

func (b *sendingBench) broadcastField(id, expression string) string {
	b.t.Helper()
	return queryString(b.t, b.db, `SELECT COALESCE((`+expression+`)::text, '') FROM broadcasts WHERE id = $1`, id)
}

// recipients are the addresses in the copy of the current departure.
func (b *sendingBench) recipients(id string) []string {
	b.t.Helper()
	return queryStrings(b.t, b.db, `SELECT c.email FROM broadcast_recipients r JOIN broadcasts b ON b.id = r.broadcast_id AND b.departure_seq = r.departure_seq
		JOIN contacts c ON c.id = r.contact_id WHERE r.broadcast_id = $1 ORDER BY c.email`, id)
}

// Requirements: SEND-015, SEND-161.
func TestBroadcastAudienceMatchesItsRules(t *testing.T) {
	b := newSendingBench(t)
	b.addTemplate("letter", domain.TemplateCategoryMarketing, `Hello`)
	b.addList("news", false)
	b.addList("confirmed", true)
	b.addList("gone", true)
	mustExec(t, b.db, `INSERT INTO segments (id, name, color, tree, timezone, version, status) SELECT s, s, 'blue', '{}', 'UTC', 1, 'active' FROM unnest(ARRAY['big', 'small', 'empty']) s`)

	// Each contact is named after what makes it special.
	add := func(name string, segments ...string) string {
		id := b.addContact(name+"@example.test", name).ID
		for _, segment := range segments {
			mustExec(t, b.db, `INSERT INTO contact_segments (contact_id, segment_id, version, matched_at, computed_at) VALUES ($1, $2, 1, now(), now())`, id, segment)
		}
		return id
	}
	for _, status := range []domain.ContactListStatus{"active", "pending", "unsubscribed", "bounced", "complained"} {
		b.addToList(add("news-"+string(status), "big"), "news", status)
		b.addToList(add("confirmed-"+string(status)), "confirmed", status)
	}
	both := add("in-both-segments", "big", "small")
	b.addToList(both, "news", "active")
	b.addToList(both, "confirmed", "pending")
	bounced := add("waiting-and-bounced")
	b.addToList(bounced, "news", "bounced")
	b.addToList(bounced, "confirmed", "pending")
	removed := add("removed", "big")
	b.addToList(removed, "news", "active")
	mustExec(t, b.db, `UPDATE contact_lists SET deleted_at = now() WHERE contact_id = $1`, removed)
	unlisted := add("unlisted", "small")
	b.addToList(unlisted, "gone", "pending")
	mustExec(t, b.db, `UPDATE lists SET deleted_at = now() WHERE id = 'gone'`)

	everyone := []string{
		"confirmed-active", "confirmed-bounced", "confirmed-complained", "confirmed-unsubscribed", "in-both-segments",
		"news-active", "news-bounced", "news-complained", "news-pending", "news-unsubscribed", "removed", "unlisted", "waiting-and-bounced",
	}
	for name, test := range map[string]struct {
		broadcast testBroadcast
		list      string
		want      []string
	}{
		"commercial": {testBroadcast{}, "news", []string{"in-both-segments", "news-active", "news-bounced", "news-complained", "news-pending", "waiting-and-bounced"}},
		"not commercial": {testBroadcast{noCommercial: true}, "news",
			[]string{"in-both-segments", "news-active", "news-bounced", "news-complained", "news-pending", "news-unsubscribed", "waiting-and-bounced"}},
		"double opt-in":                 {testBroadcast{}, "confirmed", []string{"confirmed-active", "confirmed-bounced", "confirmed-complained"}},
		"double opt-in, not commercial": {testBroadcast{noCommercial: true}, "confirmed", []string{"confirmed-active", "confirmed-bounced", "confirmed-complained", "confirmed-unsubscribed"}},
		"one segment":                   {testBroadcast{segments: []string{"small"}}, "news", []string{"in-both-segments"}},
		"two segments":                  {testBroadcast{segments: []string{"small", "big"}}, "news", []string{"in-both-segments", "news-active", "news-bounced", "news-complained", "news-pending"}},
		"an empty segment":              {testBroadcast{segments: []string{"empty"}}, "news", nil},
		"everyone":                      {testBroadcast{noCommercial: true, noList: true}, "", everyone},
		"everyone in a segment":         {testBroadcast{noCommercial: true, noList: true, segments: []string{"small"}}, "", []string{"in-both-segments", "unlisted"}},
	} {
		t.Run(name, func(t *testing.T) {
			b := *b
			b.t = t
			test.broadcast.id = "campaign-" + fmt.Sprint(len(name), name[0], name[len(name)-1])
			id := b.addBroadcast(test.broadcast)
			mustExec(t, b.db, `UPDATE broadcasts SET audience = jsonb_set(audience, '{list}', to_jsonb($2::text)) WHERE id = $1`, id, test.list)
			before := time.Now().Add(-time.Minute)
			run := b.depart()
			require.Equal(t, id, run.BroadcastID)

			want := make([]string, 0, len(test.want))
			for _, name := range test.want {
				want = append(want, name+"@example.test")
			}
			assert.ElementsMatch(t, want, b.recipients(id))
			assert.Equal(t, fmt.Sprint(len(want)), b.broadcastField(id, `audience_total`))
			assert.Equal(t, "processing:none:ready:1", b.broadcastField(id, `status || ':' || ab_phase || ':' || copy_state || ':' || departure_seq`))
			started, err := time.Parse(time.RFC3339Nano, b.broadcastField(id, `to_char(started_at AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"')`))
			require.NoError(t, err)
			assert.True(t, started.After(before))
			annotated := queryInt(t, b.db, `SELECT count(*) FROM outbox WHERE kind = 'broadcast_annotation' AND payload->>'broadcast_id' = $1 AND payload->>'timezone' = 'Europe/Paris'`, id)
			assert.Equal(t, min(len(want), 1), annotated, "a broadcast to nobody is not shown on the charts")
			mustExec(t, b.db, `UPDATE broadcasts SET next_due_at = NULL WHERE id = $1`, id)
		})
	}
}

// The ranks, the sample and its variations are computed in SQL: they are those of the rules.
func TestBroadcastSampleMatchesItsRules(t *testing.T) {
	b := newSendingBench(t)
	b.addTemplate("letter", domain.TemplateCategoryMarketing, `Hello`)
	b.addTemplate("other", domain.TemplateCategoryMarketing, `Good morning`)
	b.addList("news", false)
	audience := 0
	var orders [][]string
	for i, test := range []struct{ audience, percent, variations int }{
		{0, 50, 2}, {1, 50, 2}, {2, 50, 2}, {3, 1, 2}, {7, 50, 3}, {10, 100, 2}, {41, 33, 3}, {200, 1, 2}, {200, 10, 4}, {200, 100, 3},
	} {
		if test.audience > audience {
			mustExec(t, b.db, `WITH added AS (INSERT INTO contacts (email) SELECT 'reader' || n || '@example.test' FROM generate_series($1::int, $2::int) n RETURNING id)
				INSERT INTO contact_lists (contact_id, list_id, status) SELECT id, 'news', 'active' FROM added`, audience+1, test.audience)
			audience = test.audience
		}
		settings := twoVariations(test.percent)
		for len(settings.Variations) < test.variations {
			settings.Variations = append(settings.Variations, domain.BroadcastVariation{VariationName: "more", TemplateID: fmt.Sprint("more", len(settings.Variations))})
		}
		id := b.addBroadcast(testBroadcast{id: fmt.Sprint("campaign", i), test: settings})
		b.depart()

		size := decision.SampleSize(test.audience*test.percent/100, test.variations, test.audience)
		want := []string{}
		got := queryStrings(t, b.db, `SELECT recipient_rank || ':' || is_ab_sample || ':' || COALESCE(ab_variation_index, 0) FROM broadcast_recipients WHERE broadcast_id = $1 ORDER BY recipient_rank`, id)
		for rank := range test.audience {
			variation := 0
			if rank < size {
				variation = decision.VariationForRank(rank, test.variations)
			}
			want = append(want, fmt.Sprintf("%d:%t:%d", rank, rank < size, variation))
		}
		assert.Equal(t, want, got, "%+v", test)
		assert.Equal(t, "testing", b.broadcastField(id, `ab_phase`))
		if test.audience == 200 {
			orders = append(orders, queryStrings(t, b.db, `SELECT contact_id FROM broadcast_recipients WHERE broadcast_id = $1 ORDER BY recipient_rank`, id))
		}
		mustExec(t, b.db, `UPDATE broadcasts SET next_due_at = NULL WHERE id = $1`, id)
	}
	require.Len(t, orders, 3)
	assert.NotEqual(t, orders[0], orders[1], "each broadcast draws its own order")
	slices.Sort(orders[0])
	slices.Sort(orders[1])
	assert.Equal(t, orders[0], orders[1])
}

func TestBroadcastDepartureKeepsTheVersionOfEachTemplate(t *testing.T) {
	b := newSendingBench(t)
	b.addTemplate("letter", domain.TemplateCategoryMarketing, `Hello`)
	b.addList("news", false)
	b.addSubscribers("news", 3)
	letter, err := b.templates.GetTemplateByID(context.Background(), b.id, "letter", 0)
	require.NoError(t, err)
	require.NoError(t, b.templates.UpdateTemplate(context.Background(), b.id, letter, 0))
	id := b.addBroadcast(testBroadcast{test: twoVariations(50)}) // "other" does not exist
	b.depart()

	var variations []map[string]interface{}
	require.NoError(t, json.Unmarshal([]byte(b.broadcastField(id, `test_settings->'variations'`)), &variations))
	require.Len(t, variations, 2)
	assert.Equal(t, map[string]interface{}{"variation_name": "A", "template_id": "letter", "sender_id": "main", "template_version": 2.0}, variations[0])
	assert.Equal(t, map[string]interface{}{"variation_name": "B", "template_id": "other", "sender_id": "main", "template_version": nil}, variations[1])
	assert.Equal(t, "50", b.broadcastField(id, `test_settings->'sample_percentage'`), "the rest of the settings stays")
}
