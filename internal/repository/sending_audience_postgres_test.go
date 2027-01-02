package repository

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/Notifuse/notifuse/internal/domain"
)

// Who receives a broadcast is checked against a real database in the integration tests. This one keeps
// what each kind of broadcast asks the database for.
func TestAudienceDependsOnTheBroadcast(t *testing.T) {
	for name, tt := range map[string]struct {
		commercial    bool
		list          string
		segments      []string
		asks, ignores []string
	}{
		"commercial":                          {true, "news", nil, []string{`cl.list_id = $1::text`, `cl.status <> 'unsubscribed'`}, []string{`contact_segments`, `bounced`, `complained`}},
		"a notice to a list":                  {false, "news", nil, []string{`cl.list_id = $1::text`}, []string{`unsubscribed`, `bounced`, `complained`}},
		"a notice to everyone":                {false, "", nil, []string{`$1::text = ''`, `l.is_double_optin AND cl.status = 'pending'`}, []string{`cl.list_id = $1`}},
		"segments":                            {true, "news", []string{"big"}, []string{`cs.segment_id = ANY($2::text[])`}, nil},
		"commercial whose list was forgotten": {true, "", nil, []string{`cl.list_id = $1::text`}, []string{`$1::text = ''`}},
	} {
		t.Run(name, func(t *testing.T) {
			query := copyAudienceSQL(domain.BroadcastState{Commercial: tt.commercial, Audience: domain.AudienceSettings{List: tt.list, Segments: tt.segments}})
			for _, text := range tt.asks {
				assert.Contains(t, query, text)
			}
			for _, text := range tt.ignores {
				assert.NotContains(t, query, text)
			}
		})
	}
}
