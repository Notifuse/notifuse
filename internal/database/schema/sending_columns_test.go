package schema

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

// Reading every row to check a constraint would hold a large workspace for nothing: the rows
// already there have an empty value, or one that the constraint before it accepted.
func TestSendingChecksDoNotReadTheRowsAlreadyThere(t *testing.T) {
	for _, statement := range SendingWorkspaceStatements() {
		if strings.Contains(statement, "ADD CONSTRAINT") {
			assert.True(t, strings.HasSuffix(statement, " NOT VALID"), statement)
		}
	}
}
