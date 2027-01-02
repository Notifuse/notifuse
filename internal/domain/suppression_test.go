package domain

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSuppressionCausesAreAllListed(t *testing.T) {
	assert.Equal(t, declaredStringConstants(t, "SuppressionCause"), sortedCopy(texts(SuppressionCauses)), "a cause that is not listed cannot be lifted")
}

func TestSuppressionRequests(t *testing.T) {
	read := SuppressionsRequest{WorkspaceID: "ws1", Email: " Ada@Example.com "}
	require.NoError(t, read.Validate())
	assert.Equal(t, "ada@example.com", read.Email)
	for _, cause := range SuppressionCauses {
		lift := LiftSuppressionRequest{SuppressionsRequest: SuppressionsRequest{WorkspaceID: "ws1", Email: "Ada@example.com"}, Cause: cause}
		require.NoError(t, lift.Validate())
		assert.Equal(t, "ada@example.com", lift.Email)
	}

	for message, request := range map[string]LiftSuppressionRequest{
		"workspace_id is required": {SuppressionsRequest: SuppressionsRequest{Email: "ada@example.com"}, Cause: SuppressionCauseComplaint},
		"email is required":        {SuppressionsRequest: SuppressionsRequest{WorkspaceID: "ws1", Email: " "}, Cause: SuppressionCauseComplaint},
		"invalid email format":     {SuppressionsRequest: SuppressionsRequest{WorkspaceID: "ws1", Email: "ada"}, Cause: SuppressionCauseComplaint},
		"cause must be one of hard_bounce, complaint, soft_bounce": {SuppressionsRequest: SuppressionsRequest{WorkspaceID: "ws1", Email: "ada@example.com"}, Cause: "unsubscribed"},
	} {
		err := request.Validate()
		assert.ErrorAs(t, err, &ValidationError{}, message)
		assert.ErrorContains(t, err, message)
	}
}
