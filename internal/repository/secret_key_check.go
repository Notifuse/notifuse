package repository

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"github.com/Notifuse/notifuse/config"
)

// SecretKeyOpensStoredData reports whether key opens the data stored under the instance key: the
// key of at least one workspace or, when none is stored, at least one encrypted setting or,
// when none is stored either, at least one active authenticator secret.
// Nothing stored opens with any key. refusal says what the key does not open, for an
// error that starts with the variable.
func SecretKeyOpensStoredData(ctx context.Context, db *sql.DB, key string) (opens bool, refusal string, err error) {
	opens, examined, err := SecretKeyOpensAWorkspace(ctx, db, key)
	if err != nil || examined > 1 {
		return opens, fmt.Sprintf("opens none of the %d workspaces stored in the database", examined), err
	}
	if examined == 1 {
		return opens, "does not open the workspace stored in the database", nil
	}
	opens, tried, err := SecretKeyOpensASetting(ctx, db, key)
	if err != nil || len(tried) > 0 {
		return opens, fmt.Sprintf("opens none of the system settings stored in the database (%s), and no "+
			"workspace is stored", strings.Join(tried, ", ")), err
	}
	// No workspace and no encrypted setting: the authenticator secrets of two-factor
	// authentication are then the data under the key.
	opens, examined, err = SecretKeyOpensAUserTOTP(ctx, db, key)
	if examined == 1 {
		return opens, "does not open the authenticator secret stored in the database, and no workspace or " +
			"encrypted system setting is stored", err
	}
	return opens, fmt.Sprintf("opens none of the %d authenticator secrets stored in the database, and no "+
		"workspace or encrypted system setting is stored", examined), err
}

// CheckSecretKey refuses a single key that opens none of the stored workspace
// keys, as every workspace load would fail on it, or, with no workspace, none of the
// encrypted settings, which would be dropped, or, with neither, none of the authenticator
// secrets, which would lock out every enrolled person. A single key is used as written, so this
// is also where quotes or a newline kept around the key show.
func CheckSecretKey(ctx context.Context, db *sql.DB, key, variable string) error {
	opens, refusal, err := SecretKeyOpensStoredData(ctx, db, key)
	if err != nil {
		return fmt.Errorf("failed to check %s against the stored data: %w", variable, err)
	}
	if opens {
		return nil
	}
	hint, err := SecretKeyHint(ctx, db, key, variable)
	if err != nil {
		return err
	}
	if hint != "" {
		return fmt.Errorf("%s %s, but %s", variable, refusal, hint)
	}
	return fmt.Errorf("%s %s, so Notifuse cannot read its data. %s", variable, refusal,
		config.StoredDataRemedy(variable))
}

// SecretKeyHint tries the other forms config.KeyHint names for key against the stored data,
// stopping at the first database failure, which it returns as one.
func SecretKeyHint(ctx context.Context, db *sql.DB, key, variable string) (string, error) {
	var probeErr error
	hint := config.KeyHint(key, variable, func(candidate string) bool {
		if probeErr != nil {
			return false
		}
		opens, _, err := SecretKeyOpensStoredData(ctx, db, candidate)
		probeErr = err
		return err == nil && opens
	})
	if probeErr != nil {
		return "", fmt.Errorf("failed to check %s against the stored data: %w", variable, probeErr)
	}
	return hint, nil
}
