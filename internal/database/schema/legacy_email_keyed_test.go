package schema

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// frozenEmailKeyedHashes holds the SHA-256 of every definition written for the schema
// keyed by email, as migrations up to 45 shipped it. A hash that changes means a shipped
// migration would install something else than what it shipped: write the change in the
// definition for the current schema (the same name followed by V46) instead.
var frozenEmailKeyedHashes = map[string]string{
	"ApplyMessageStatusToContactListsFunction":   "c80ecdce5ac7a8e3d565d12c8d5dd7f02ac97cdc0a8f9516d5cca0e9be60897f",
	"AutomationEnrollContactFunction":            "42d10c02e861bb41a3f75743cae75d6c448f8e6509a375cb08222fbb6bf5af97",
	"AutomationEnrollContactRelayFunction":       "e01649553974aac4f59e801bb5400613161230f95d47b750259bedcf768eef30",
	"AutomationEnrollContactWithTriggerFunction": "6c940ca5326b205d38370aa2e4b8d882bf1f213a59c004c4a5827ed51cd453c6",
	"ContactEngagementStatements":                "6dc67f145dea5a2609ba2b1c696802422439110148a8f4fdc9b24eeae975c276",
	"ContactOptOutStatements":                    "f2d42c4ecf3c469bffa77473e895be90d6ba64b105a573b9ccb14a7a7e1454d8",
	"ContactRetentionExpiresAtFunction":          "5e5c9944a80876c5b2beceea0bce5e65e9df576e71a986cd9322ec58ddb7538f",
	"DataRetentionStatements":                    "09567a5dc6fd2f4ef83c10e1e444b81c6a6bee8345b5f97a7449d3385c842a1a",
	"RestoreContactOptOutsFunction":              "b90cbbbd985cda432ac1da4434ef1346273cb731a088d78311576ef1687bbfa4",
	"RetentionExpiresWithinCondition":            "bd85f2b0070b74ae425cc419153eb718fc6d67667f0b7e5a1f4a16ae0f15a4b5",
	"TrackContactChangesFunction":                "a3c8c047532df3f70f773d3386165ec5e5bd937d794a85509cfe19d7c324bc75",
	"TrackContactListChangesFunction":            "e384db3dfe36d547c47a7cf48a9d3e375bc58bb89dfb9230c197d60b1c37b7dc",
	"TrackContactSegmentChangesFunction":         "ae4b3f20e3b869ccf68b70cb7fc7e44f0497b52540f8d8d6187d6724330c38da",
	"TrackMessageHistoryChangesFunction":         "97e8fa2990502059ac7c25ec0af4caaac4934a05e10cce16771c7629d28984ca",
	"WebAnalyticsTableDefinitions":               "0f07967c9272939c226cf1b7f209a6e81948e5626ea04c9cd5524a0935e2640e",
	"WebhookContactListsTriggerFunction":         "a76edc32970fa11b25b95d29f434e71b6d1d040c7056f5ab5b4df15a1ae46e2f",
	"WebhookContactSegmentsTriggerFunction":      "2440b4447579a334b9b831146422e2b02c867f40be4dcc72af58f35560f350dc",
	"WebhookContactsTriggerFunction":             "7dbad04ac5b54a693c1ea183ab604f4a2c042913e762c84772f12ec2ef6910bd",
	"WebhookCustomEventsTriggerFunction":         "9add78084cbf504dd97c0666e2a4e69daffadfcb9fc1657366cdca6f0228ab03",
	"WebhookMessageHistoryTriggerFunction":       "bf68efa9433c1957302ed9c6304a7ec9cddca1cedfcf26fd9818724b438f9b99",
}

func TestFrozenEmailKeyedDefinitionsKeepTheTextTheyShippedWith(t *testing.T) {
	definitions := FrozenEmailKeyedDefinitions()

	names := make([]string, 0, len(definitions))
	for name := range definitions {
		names = append(names, name)
	}
	sort.Strings(names)

	for _, name := range names {
		want, pinned := frozenEmailKeyedHashes[name]
		require.Truef(t, pinned, "%s is frozen but has no pinned hash", name)
		got := fmt.Sprintf("%x", sha256.Sum256([]byte(definitions[name])))
		assert.Equalf(t, want, got,
			"%s changed: migrations up to 45 install it on a schema keyed by email, so its text must stay as shipped", name)
	}
	for name := range frozenEmailKeyedHashes {
		_, listed := definitions[name]
		assert.Truef(t, listed, "%s has a pinned hash but is no longer listed as frozen", name)
	}
}

// frozenEmailKeyedNames are the Go names behind FrozenEmailKeyedDefinitions, as callers
// write them.
func frozenEmailKeyedNames() []string {
	names := make([]string, 0, len(frozenEmailKeyedHashes))
	for name := range frozenEmailKeyedHashes {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

var (
	schemaCall         = regexp.MustCompile(`schema\.(\w+)`)
	shippedMigrationRe = regexp.MustCompile(`^v(\d+)(_\w+)?\.go$`)
)

// A new workspace has the schema keyed by contacts.id: its initializer installs no
// definition written for the schema keyed by email.
func TestWorkspaceInitializerInstallsNoEmailKeyedDefinition(t *testing.T) {
	source, err := os.ReadFile(filepath.Join("..", "init.go"))
	require.NoError(t, err)

	called := map[string]bool{}
	for _, m := range schemaCall.FindAllStringSubmatch(string(source), -1) {
		called[m[1]] = true
	}
	require.NotEmpty(t, called, "init.go no longer calls the schema package: this test reads the wrong file")
	for _, name := range frozenEmailKeyedNames() {
		assert.Falsef(t, called[name], "init.go calls schema.%s, a definition for the schema keyed by email", name)
	}
}

// A migration up to 45 runs on a database still keyed by email: it installs no definition
// written for the schema keyed by contacts.id (the names ending in V46).
func TestMigrationsUpTo45InstallNoContactIDDefinition(t *testing.T) {
	dir := filepath.Join("..", "..", "migrations")
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)

	checked := 0
	for _, entry := range entries {
		m := shippedMigrationRe.FindStringSubmatch(entry.Name())
		if m == nil || strings.HasSuffix(entry.Name(), "_test.go") {
			continue
		}
		version, err := strconv.Atoi(m[1])
		require.NoError(t, err)
		if version > 45 {
			continue
		}
		checked++
		source, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		require.NoError(t, err)
		for _, call := range schemaCall.FindAllStringSubmatch(string(source), -1) {
			assert.Falsef(t, strings.HasSuffix(call[1], "V46"),
				"%s calls schema.%s, a definition for the schema keyed by contacts.id", entry.Name(), call[1])
		}
	}
	assert.Positive(t, checked, "no migration file was read: this test reads the wrong directory")
}
