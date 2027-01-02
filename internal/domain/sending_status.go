package domain

import (
	"context"
	"time"
)

//go:generate mockgen -destination mocks/mock_sending_status_service.go -package mocks github.com/Notifuse/notifuse/internal/domain SendingStatusService
//go:generate mockgen -destination mocks/mock_sending_status_store.go -package mocks github.com/Notifuse/notifuse/internal/domain SendingStatusStore

// SendingStatus is how the email integrations of a workspace do now.
type SendingStatus struct {
	// Integrations holds every email integration, by ID.
	Integrations map[string]IntegrationSendingStatus `json:"integrations"`
	// Chains holds the roles that have an integration to send with.
	Chains map[SendRole]SendChainStatus `json:"chains"`
}

// IntegrationSendingStatus is what an integration sent, and why it takes no email if it is stopped.
type IntegrationSendingStatus struct {
	// Stopped is empty for an integration that takes emails.
	Stopped DeferReason `json:"stopped,omitempty"`
	// Until is when it is tried again, if that is known.
	Until *time.Time `json:"until,omitempty"`
	// Sent24h and SentMonth are counted for its caps, by the hour.
	Sent24h   int64 `json:"sent_24h"`
	SentMonth int64 `json:"sent_month"`
}

// SendChainStatus tells whether any integration of a role can send.
type SendChainStatus struct {
	Down bool `json:"down"`
	// DownSince is absent until the engine noticed that the chain is down.
	DownSince *time.Time `json:"down_since,omitempty"`
}

// SendingStatusStore reads what the servers share about the integrations of a workspace.
type SendingStatusStore interface {
	// IntegrationStates leaves out the integrations that were never used.
	IntegrationStates(ctx context.Context, workspaceID string, integrationIDs []string) (map[string]IntegrationState, error)
	// IntegrationUsage counts what was sent in the last 24 hours, and since monthStart.
	IntegrationUsage(ctx context.Context, workspaceID string, integrationIDs []string, monthStart time.Time) (map[string]IntegrationUsage, error)
	// ChainsDownSince returns the roles that are known to have nothing to send with, and since when.
	ChainsDownSince(ctx context.Context, workspaceID string) (map[SendRole]time.Time, error)
}

// SendingStatusService tells how the email integrations of a workspace do.
type SendingStatusService interface {
	GetSendingStatus(ctx context.Context, workspaceID string) (SendingStatus, error)
}
