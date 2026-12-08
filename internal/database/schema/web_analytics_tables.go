package schema

import (
	"fmt"
	"regexp"
	"time"
)

// Web analytics workspace tables. All three are declaratively partitioned by
// session_date (monthly ranges); the parent DDL below is shared by the
// new-workspace initializer (internal/database/init.go) and the v38 migration
// so the two paths cannot drift. Monthly partitions are created by
// WebAnalyticsPartitionDDL — at workspace init, by the maintenance worker, and
// on demand by the repository when an insert misses its partition.

// Each browser tab is a disjoint writer under one shared session_id, identified
// by tab_id in the child tables' primary keys. Tabs share a session id (it lives
// in localStorage) but keep their own cumulative action list and their own beat
// counter (both live in sessionStorage), so without tab_id in the key two tabs
// both number their pages from 1 and silently overwrite each other's rows —
// arbitrated only by a race between two unrelated counters. A cross-domain
// adoption is the same case: sessionStorage is origin-scoped, so the adopting
// origin naturally mints its own tab_id and becomes another disjoint writer.
//
// tab_id is BIGINT rather than a UUID because it only has to be unique among one
// session's tabs, and web_pages is the highest-volume partitioned table. DEFAULT 0
// is what keeps a payload from an SDK that does not send one behaving exactly as
// it does today.

// WebAnalyticsTableNames lists the partitioned parent tables.
var WebAnalyticsTableNames = []string{"web_sessions", "web_pages", "web_goals"}

// WebAnalyticsPartitionFillfactor leaves headroom for HOT updates on the
// upsert-heavy current month; none of the frequently-updated columns has a
// B-tree index (updated_at has a BRIN one, which PostgreSQL 16 and later
// update without giving up HOT), so updates stay on-page. Cold partitions keep 15% padding, which is
// the accepted cost of not rewriting them.
const WebAnalyticsPartitionFillfactor = 85

// WebSessionsUpdatedAtIndexName is the index the live views read: they ask for the sessions
// that sent a signal in the last minutes (updated_at), which no other index serves, so each
// poll would read the whole of the current month's partition.
//
// BRIN rather than B-tree: every heartbeat rewrites updated_at, and a B-tree on it would turn
// each of those updates into a non-HOT one that writes every index of the row, where a BRIN
// index (a summarizing index) leaves them HOT. Rows sit in the order sessions start, and a
// session's last signal follows its start by minutes, so the block ranges stay narrow.
const WebSessionsUpdatedAtIndexName = "idx_web_sessions_updated_at_brin"

// WebSessionsUpdatedAtIndex creates WebSessionsUpdatedAtIndexName on the partitioned parent,
// which builds it on every partition and on each one created later. A new workspace runs it on
// empty tables.
const WebSessionsUpdatedAtIndex = `CREATE INDEX IF NOT EXISTS ` + WebSessionsUpdatedAtIndexName + ` ON web_sessions USING BRIN (updated_at)`

// WebSessionsUpdatedAtParentIndex creates WebSessionsUpdatedAtIndexName on the parent alone
// (ON ONLY), for a workspace whose partitions already hold sessions: it reads no partition and
// the index stays invalid, so the planner ignores it, until each existing partition has its
// own index attached (WebSessionsUpdatedAtPartitionIndex). A partition created afterwards gets
// its index at creation.
const WebSessionsUpdatedAtParentIndex = `CREATE INDEX IF NOT EXISTS ` + WebSessionsUpdatedAtIndexName + ` ON ONLY web_sessions USING BRIN (updated_at)`

// WebSessionsUpdatedAtPartitionIndexName names the index of one web_sessions partition that
// is attached to WebSessionsUpdatedAtIndexName.
func WebSessionsUpdatedAtPartitionIndexName(partition string) string {
	return partition + "_updated_at_brin"
}

// webAnalyticsAttributionColumns is the session-attribution column block shared
// verbatim by web_sessions and web_goals (goals carry a denormalized snapshot
// so goal reports never join the sessions table).
//
// contact_email lives here rather than on web_sessions alone so goal reports can
// answer "which contact converted" without a join. It replaces the opaque
// user_id: identity is now a verified contact address, never a customer-supplied
// string, so there is nothing left for a second column to hold.
const webAnalyticsAttributionColumns = `
	referrer TEXT NOT NULL DEFAULT '',
	referrer_domain TEXT NOT NULL DEFAULT '',
	referrer_path TEXT NOT NULL DEFAULT '',
	is_direct BOOLEAN NOT NULL DEFAULT FALSE,
	landing_page TEXT NOT NULL DEFAULT '',
	landing_domain TEXT NOT NULL DEFAULT '',
	landing_path TEXT NOT NULL DEFAULT '',
	utm_source TEXT NOT NULL DEFAULT '',
	utm_medium TEXT NOT NULL DEFAULT '',
	utm_campaign TEXT NOT NULL DEFAULT '',
	utm_term TEXT NOT NULL DEFAULT '',
	utm_content TEXT NOT NULL DEFAULT '',
	utm_id TEXT NOT NULL DEFAULT '',
	utm_id_from TEXT NOT NULL DEFAULT '',
	channel TEXT NOT NULL DEFAULT '',
	channel_group TEXT NOT NULL DEFAULT '',
	custom_1 TEXT NOT NULL DEFAULT '',
	custom_2 TEXT NOT NULL DEFAULT '',
	custom_3 TEXT NOT NULL DEFAULT '',
	custom_4 TEXT NOT NULL DEFAULT '',
	custom_5 TEXT NOT NULL DEFAULT '',
	custom_6 TEXT NOT NULL DEFAULT '',
	custom_7 TEXT NOT NULL DEFAULT '',
	custom_8 TEXT NOT NULL DEFAULT '',
	custom_9 TEXT NOT NULL DEFAULT '',
	custom_10 TEXT NOT NULL DEFAULT '',
	screen_width SMALLINT NOT NULL DEFAULT 0,
	screen_height SMALLINT NOT NULL DEFAULT 0,
	viewport_width SMALLINT NOT NULL DEFAULT 0,
	viewport_height SMALLINT NOT NULL DEFAULT 0,
	device TEXT NOT NULL DEFAULT '',
	browser TEXT NOT NULL DEFAULT '',
	browser_type TEXT NOT NULL DEFAULT '',
	os TEXT NOT NULL DEFAULT '',
	user_agent TEXT NOT NULL DEFAULT '',
	connection_type TEXT NOT NULL DEFAULT '',
	language TEXT NOT NULL DEFAULT '',
	timezone TEXT NOT NULL DEFAULT '',
	country TEXT NOT NULL DEFAULT '',
	region TEXT NOT NULL DEFAULT '',
	city TEXT NOT NULL DEFAULT '',
	latitude REAL,
	longitude REAL,
	contact_email TEXT,`

// WebAnalyticsTableDefinitions returns the DDL creating the three partitioned
// parents and their (cascading) indexes. Idempotent; PostgreSQL 16+ syntax
// only, because AlloyDB Omni is the supported floor.
func WebAnalyticsTableDefinitions() []string {
	return []string{
		`CREATE TABLE IF NOT EXISTS web_sessions (
	session_date DATE NOT NULL,
	id UUID NOT NULL,
	beat_seq BIGINT NOT NULL DEFAULT 0,
	created_at TIMESTAMPTZ NOT NULL,
	updated_at TIMESTAMPTZ NOT NULL,
	duration_ms INTEGER NOT NULL DEFAULT 0,
	pageview_count SMALLINT NOT NULL DEFAULT 1,
	median_page_duration_ms INTEGER NOT NULL DEFAULT 0,
	max_scroll SMALLINT NOT NULL DEFAULT 0,
	goal_count SMALLINT NOT NULL DEFAULT 0,
	goal_value REAL NOT NULL DEFAULT 0,
	exit_path TEXT NOT NULL DEFAULT '',` +
			webAnalyticsAttributionColumns + `
	sdk_version TEXT NOT NULL DEFAULT '',
	PRIMARY KEY (session_date, id)
) PARTITION BY RANGE (session_date)`,

		`CREATE INDEX IF NOT EXISTS idx_web_sessions_created_at_brin ON web_sessions USING BRIN (created_at)`,
		`CREATE INDEX IF NOT EXISTS idx_web_sessions_contact_email ON web_sessions (contact_email) WHERE contact_email IS NOT NULL`,
		WebSessionsUpdatedAtIndex,

		`CREATE TABLE IF NOT EXISTS web_pages (
	session_date DATE NOT NULL,
	session_id UUID NOT NULL,
	tab_id BIGINT NOT NULL DEFAULT 0,
	page_number SMALLINT NOT NULL,
	beat_seq BIGINT NOT NULL DEFAULT 0,
	path TEXT NOT NULL DEFAULT '',
	entered_at TIMESTAMPTZ NOT NULL,
	exited_at TIMESTAMPTZ NOT NULL,
	duration_ms INTEGER NOT NULL DEFAULT 0,
	max_scroll SMALLINT NOT NULL DEFAULT 0,
	is_landing BOOLEAN NOT NULL DEFAULT FALSE,
	is_exit BOOLEAN NOT NULL DEFAULT FALSE,
	entry_type TEXT NOT NULL DEFAULT 'navigation',
	contact_email TEXT,
	PRIMARY KEY (session_date, session_id, tab_id, page_number)
) PARTITION BY RANGE (session_date)`,

		`CREATE INDEX IF NOT EXISTS idx_web_pages_entered_at_brin ON web_pages USING BRIN (entered_at)`,
		`CREATE INDEX IF NOT EXISTS idx_web_pages_contact_email ON web_pages (contact_email) WHERE contact_email IS NOT NULL`,

		`CREATE TABLE IF NOT EXISTS web_goals (
	session_date DATE NOT NULL,
	session_id UUID NOT NULL,
	tab_id BIGINT NOT NULL DEFAULT 0,
	goal_name TEXT NOT NULL,
	client_ts_ms BIGINT NOT NULL,
	beat_seq BIGINT NOT NULL DEFAULT 0,
	goal_at TIMESTAMPTZ NOT NULL,
	goal_value REAL NOT NULL DEFAULT 0,
	goal_type TEXT NOT NULL DEFAULT '',
	path TEXT NOT NULL DEFAULT '',
	page_number SMALLINT NOT NULL DEFAULT 1,
	properties JSONB,` +
			webAnalyticsAttributionColumns + `
	PRIMARY KEY (session_date, session_id, tab_id, goal_name, client_ts_ms)
) PARTITION BY RANGE (session_date)`,

		`CREATE INDEX IF NOT EXISTS idx_web_goals_goal_at_brin ON web_goals USING BRIN (goal_at)`,
		`CREATE INDEX IF NOT EXISTS idx_web_goals_contact_email ON web_goals (contact_email) WHERE contact_email IS NOT NULL`,
	}
}

// WebAnalyticsContactIDIndexesV46 are the indexes on the contact a visit belongs to, created
// on the partitioned parents, which builds them on every partition. A new workspace and the
// contact identity part of v46 run the same statements.
func WebAnalyticsContactIDIndexesV46() []string {
	return []string{
		`CREATE INDEX IF NOT EXISTS idx_web_sessions_contact_id ON web_sessions (contact_id) WHERE contact_id IS NOT NULL`,
		`CREATE INDEX IF NOT EXISTS idx_web_pages_contact_id ON web_pages (contact_id) WHERE contact_id IS NOT NULL`,
		`CREATE INDEX IF NOT EXISTS idx_web_goals_contact_id ON web_goals (contact_id) WHERE contact_id IS NOT NULL`,
	}
}

// WebAnalyticsTableDefinitionsV46 returns the DDL creating the three partitioned parents and
// their (cascading) indexes on the schema keyed by contacts.id: the tables of
// WebAnalyticsTableDefinitions, each with the id of the contact beside the address it had at
// the time of the visit. Idempotent; PostgreSQL 16+ syntax only.
func WebAnalyticsTableDefinitionsV46() []string {
	statements := []string{
		`CREATE TABLE IF NOT EXISTS web_sessions (
	session_date DATE NOT NULL,
	id UUID NOT NULL,
	beat_seq BIGINT NOT NULL DEFAULT 0,
	created_at TIMESTAMPTZ NOT NULL,
	updated_at TIMESTAMPTZ NOT NULL,
	duration_ms INTEGER NOT NULL DEFAULT 0,
	pageview_count SMALLINT NOT NULL DEFAULT 1,
	median_page_duration_ms INTEGER NOT NULL DEFAULT 0,
	max_scroll SMALLINT NOT NULL DEFAULT 0,
	goal_count SMALLINT NOT NULL DEFAULT 0,
	goal_value REAL NOT NULL DEFAULT 0,
	exit_path TEXT NOT NULL DEFAULT '',` +
			webAnalyticsAttributionColumns + `
	contact_id UUID,
	sdk_version TEXT NOT NULL DEFAULT '',
	PRIMARY KEY (session_date, id)
) PARTITION BY RANGE (session_date)`,

		`CREATE INDEX IF NOT EXISTS idx_web_sessions_created_at_brin ON web_sessions USING BRIN (created_at)`,
		`CREATE INDEX IF NOT EXISTS idx_web_sessions_contact_email ON web_sessions (contact_email) WHERE contact_email IS NOT NULL`,
		WebSessionsUpdatedAtIndex,

		`CREATE TABLE IF NOT EXISTS web_pages (
	session_date DATE NOT NULL,
	session_id UUID NOT NULL,
	tab_id BIGINT NOT NULL DEFAULT 0,
	page_number SMALLINT NOT NULL,
	beat_seq BIGINT NOT NULL DEFAULT 0,
	path TEXT NOT NULL DEFAULT '',
	entered_at TIMESTAMPTZ NOT NULL,
	exited_at TIMESTAMPTZ NOT NULL,
	duration_ms INTEGER NOT NULL DEFAULT 0,
	max_scroll SMALLINT NOT NULL DEFAULT 0,
	is_landing BOOLEAN NOT NULL DEFAULT FALSE,
	is_exit BOOLEAN NOT NULL DEFAULT FALSE,
	entry_type TEXT NOT NULL DEFAULT 'navigation',
	contact_email TEXT,
	contact_id UUID,
	PRIMARY KEY (session_date, session_id, tab_id, page_number)
) PARTITION BY RANGE (session_date)`,

		`CREATE INDEX IF NOT EXISTS idx_web_pages_entered_at_brin ON web_pages USING BRIN (entered_at)`,
		`CREATE INDEX IF NOT EXISTS idx_web_pages_contact_email ON web_pages (contact_email) WHERE contact_email IS NOT NULL`,

		`CREATE TABLE IF NOT EXISTS web_goals (
	session_date DATE NOT NULL,
	session_id UUID NOT NULL,
	tab_id BIGINT NOT NULL DEFAULT 0,
	goal_name TEXT NOT NULL,
	client_ts_ms BIGINT NOT NULL,
	beat_seq BIGINT NOT NULL DEFAULT 0,
	goal_at TIMESTAMPTZ NOT NULL,
	goal_value REAL NOT NULL DEFAULT 0,
	goal_type TEXT NOT NULL DEFAULT '',
	path TEXT NOT NULL DEFAULT '',
	page_number SMALLINT NOT NULL DEFAULT 1,
	properties JSONB,` +
			webAnalyticsAttributionColumns + `
	contact_id UUID,
	PRIMARY KEY (session_date, session_id, tab_id, goal_name, client_ts_ms)
) PARTITION BY RANGE (session_date)`,

		`CREATE INDEX IF NOT EXISTS idx_web_goals_goal_at_brin ON web_goals USING BRIN (goal_at)`,
		`CREATE INDEX IF NOT EXISTS idx_web_goals_contact_email ON web_goals (contact_email) WHERE contact_email IS NOT NULL`,
	}
	return append(statements, WebAnalyticsContactIDIndexesV46()...)
}

var webAnalyticsPartitionNameRe = regexp.MustCompile(`^(web_sessions|web_pages|web_goals)_y(\d{4})m(\d{2})$`)

// WebAnalyticsPartitionName returns the monthly partition name for a parent
// table, e.g. web_sessions_y2026m08.
func WebAnalyticsPartitionName(table string, month time.Time) string {
	return fmt.Sprintf("%s_y%dm%02d", table, month.Year(), int(month.Month()))
}

// ParseWebAnalyticsPartitionName validates a partition name and returns its
// parent table and the first day of its month. Doubles as the identifier
// whitelist before a name from the catalog is interpolated into DDL.
func ParseWebAnalyticsPartitionName(name string) (table string, month time.Time, ok bool) {
	m := webAnalyticsPartitionNameRe.FindStringSubmatch(name)
	if m == nil {
		return "", time.Time{}, false
	}
	var year, mon int
	_, _ = fmt.Sscanf(m[2], "%d", &year)
	_, _ = fmt.Sscanf(m[3], "%d", &mon)
	if mon < 1 || mon > 12 {
		return "", time.Time{}, false
	}
	return m[1], time.Date(year, time.Month(mon), 1, 0, 0, 0, 0, time.UTC), true
}

// WebAnalyticsCurrentAndNextMonth returns the first day, in UTC, of the month holding now
// and of the month after it: the partitions a new workspace starts with. It steps from
// the first of the month, since on the 31st now.AddDate(0, 1, 0) can skip a shorter
// month (January 31 plus one month is March 3).
func WebAnalyticsCurrentAndNextMonth(now time.Time) []time.Time {
	utc := now.UTC()
	current := time.Date(utc.Year(), utc.Month(), 1, 0, 0, 0, 0, time.UTC)
	return []time.Time{current, current.AddDate(0, 1, 0)}
}

// WebAnalyticsPartitionDDL returns the idempotent CREATE statement for one
// monthly partition, with the HOT-friendly fillfactor applied per partition
// (the partitioned parent has no storage, so WITH on the parent would be
// ineffective).
//
// The fillfactor is deliberately mild. A far lower one (50) was considered for
// the heartbeat update pattern and rejected: a partition is updated only while
// its month is current, but it is scanned by dashboards forever, and halving
// page density doubles that scan cost permanently. Reserving a little headroom
// buys most of the HOT benefit without paying for it on every later read.
func WebAnalyticsPartitionDDL(table string, month time.Time) string {
	from := time.Date(month.Year(), month.Month(), 1, 0, 0, 0, 0, time.UTC)
	to := from.AddDate(0, 1, 0)
	return fmt.Sprintf(
		`CREATE TABLE IF NOT EXISTS %s PARTITION OF %s FOR VALUES FROM ('%s') TO ('%s') WITH (fillfactor = %d)`,
		WebAnalyticsPartitionName(table, month), table,
		from.Format("2006-01-02"), to.Format("2006-01-02"),
		WebAnalyticsPartitionFillfactor,
	)
}
