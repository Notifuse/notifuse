package sending

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"go.opencensus.io/tag"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/pkg/logger"
)

const (
	// DeliveryBudget bounds the work of one delivery, its wait included: a provider that gets no
	// answer gives up after 10 to 30 seconds.
	DeliveryBudget = 10 * time.Second

	// maxWaitingDeliveries is how many deliveries of a workspace wait for their turn on a server.
	maxWaitingDeliveries = 100
	// returnConnections is the share of the connections of a workspace that deliveries take.
	returnConnections = 3
)

// Returns applies what the providers deliver.
type Returns struct {
	store       ReturnStore
	sameAddress func(stored, reported string) bool
	logger      logger.Logger
	gates       gates
	discarded   atomic.Int64
}

var _ domain.SendReturns = (*Returns)(nil)

// NewReturns returns a Returns. sameAddress tells whether an address that a provider reports is
// the one an email was sent to, and connections is how many a workspace has on this server.
func NewReturns(store ReturnStore, sameAddress func(stored, reported string) bool, connections int, logger logger.Logger) *Returns {
	return &Returns{store: store, sameAddress: sameAddress, logger: logger,
		gates: gates{places: max(connections/returnConnections, 1), waiting: maxWaitingDeliveries, holds: connections >= returnConnections, open: map[string]*gate{}}}
}

// Discarded returns how many events were left out since the start, because writing them fails each
// time.
func (r *Returns) Discarded() int64 { return r.discarded.Load() }

// Receive applies the events of a delivery in the order they came, each in its own transaction. It
// goes on after a failure while ctx allows it.
func (r *Returns) Receive(ctx context.Context, delivery domain.SendDelivery) (err error) {
	if len(delivery.Events) == 0 {
		return nil
	}
	place, err := r.gates.enter(ctx, delivery.WorkspaceID)
	if err != nil {
		return err
	}
	defer func() { place.leave(err != nil) }()
	if ctx, err = place.connect(ctx, r.store); err != nil {
		return err
	}

	events, err := r.attach(ctx, delivery)
	if err != nil {
		return err
	}
	if events, err = r.leaveOutKnown(ctx, delivery.WorkspaceID, events); err != nil {
		return err
	}
	var retry, reused error
	for _, event := range events {
		if ctx.Err() != nil {
			retry = domain.ErrSendReturnRetry
			break
		}
		err := r.apply(ctx, delivery, event)
		switch {
		case err == nil:
		case errors.Is(err, domain.ErrSendReturnTokenReused):
			reused = domain.ErrSendReturnTokenReused
		case errors.Is(err, domain.ErrSendReturnRetry) || ctx.Err() != nil:
			retry = domain.ErrSendReturnRetry
		default:
			r.discard(delivery, event, err)
		}
	}
	if retry != nil {
		return retry
	}
	return reused
}

// returnedEvent is an event with the list of the email it is about.
type returnedEvent struct {
	domain.SendReturn
	listID string
}

// attach keeps the events that name an email of the workspace and one of its addresses, which they
// then have as its history does.
func (r *Returns) attach(ctx context.Context, delivery domain.SendDelivery) ([]returnedEvent, error) {
	var ids []string
	for _, event := range delivery.Events {
		if event.MessageID != "" && event.Address != "" {
			ids = append(ids, event.MessageID)
		}
	}
	if len(ids) == 0 {
		return nil, nil
	}
	slices.Sort(ids)
	emails, err := r.store.ReturnedEmails(ctx, delivery.WorkspaceID, slices.Compact(ids))
	if err != nil {
		return nil, fmt.Errorf("the emails of a delivery could not be read: %w", domain.ErrSendReturnRetry)
	}
	var events []returnedEvent
	for _, event := range delivery.Events {
		email, ok := emails[event.MessageID]
		if !ok || event.Address == "" {
			continue
		}
		event.Copy = false
		if r.sameAddress(email.Address, event.Address) {
			event.Address = email.Address
		} else {
			at := slices.IndexFunc(email.Copies, func(copied string) bool { return r.sameAddress(copied, event.Address) })
			if at < 0 {
				continue
			}
			event.Address, event.Copy = email.Copies[at], true
		}
		if event.Kind == domain.SendReturnKindUnsubscribe && (event.Copy || email.ListID == "") {
			continue
		}
		if event.Copy && delivery.Provider == domain.EmailProviderKindSMTP {
			// Its event has no identifier of its own, and the one made for it leaves the address out.
			event.EventID = domain.ProviderEventID(event.IntegrationID, domain.WebhookSourceSMTP, domain.EmailEventType(event.Kind),
				event.EventID, domain.NormalizeEmail(event.Address))
		}
		events = append(events, returnedEvent{SendReturn: event, listID: email.ListID})
	}
	return events, nil
}

// leaveOutKnown lets a long delivery that comes again start where it stopped. An event signed by a
// token stays: its token has to be used up, even when the event is known.
func (r *Returns) leaveOutKnown(ctx context.Context, workspaceID string, events []returnedEvent) ([]returnedEvent, error) {
	if len(events) < 2 {
		return events, nil
	}
	ids := make([]string, len(events))
	for i, event := range events {
		ids[i] = event.EventID
	}
	known, err := r.store.KnownReturns(ctx, workspaceID, ids)
	if err != nil {
		return nil, fmt.Errorf("the events applied before could not be read: %w", domain.ErrSendReturnRetry)
	}
	return slices.DeleteFunc(events, func(event returnedEvent) bool { return event.TokenID == "" && known[event.EventID] }), nil
}

func (r *Returns) apply(ctx context.Context, delivery domain.SendDelivery, event returnedEvent) error {
	if event.Kind == domain.SendReturnKindUnsubscribe {
		done, err := r.store.Unsubscribe(ctx, delivery.WorkspaceID, domain.SendUnsubscribe{
			Address: event.Address, ListIDs: []string{event.listID}, MessageID: event.MessageID, EventID: event.EventID, TokenID: event.TokenID, At: event.At,
		})
		if err == nil && done.KeptAside != nil {
			r.logger.WithField("workspace_id", delivery.WorkspaceID).WithField("message_id", event.MessageID).
				Error(fmt.Sprintf("Unsubscribe kept beside the list, which could not be written: %v", done.KeptAside))
		}
		return err
	}
	_, err := r.store.ApplyReturn(ctx, delivery.WorkspaceID, event.SendReturn)
	return err
}

// discard leaves out an event that fails each time. The text of the error is left out as well: it
// can hold an address.
func (r *Returns) discard(delivery domain.SendDelivery, event returnedEvent, err error) {
	r.discarded.Add(1)
	code := "unknown"
	var refused *domain.SendReturnError
	if errors.As(err, &refused) {
		code = strings.TrimSpace(refused.Code + " " + refused.Name)
	}
	count(eventsDiscarded, 1, tag.Upsert(workspaceTag, delivery.WorkspaceID), tag.Upsert(reasonTag, code))
	r.logger.WithField("workspace_id", delivery.WorkspaceID).
		WithField("integration_id", delivery.IntegrationID).
		WithField("provider", string(delivery.Provider)).
		WithField("kind", string(event.Kind)).
		WithField("code", code).
		Error("Left out an event that cannot be written")
}

// gates lets a few deliveries of each workspace in at a time. Each place holds a connection, which
// goes from one delivery to the next while some wait: the emails that leave want connections by the
// dozen, and a delivery that waited among them each time would fall behind.
type gates struct {
	places, waiting int
	// holds tells that a place holds a connection. With one or two in all, a long delivery would
	// leave too few to record in time that a provider took an email, which would then leave twice.
	holds bool

	mu   sync.Mutex
	open map[string]*gate
}

type gate struct {
	// places holds the free ones, each with its connection, or nil when it has none.
	places chan *held
	// users is how many deliveries are in or wait.
	users int
}

// held is a connection kept by a place.
type held struct {
	hold    func(context.Context) context.Context
	release func()
}

// turn is the place of one delivery.
type turn struct {
	gates       *gates
	entry       *gate
	workspaceID string
	held        *held
}

// enter waits for a place until ctx ends. It returns domain.ErrSendReturnRetry when there is none,
// at once when too many wait already.
func (g *gates) enter(ctx context.Context, workspaceID string) (*turn, error) {
	g.mu.Lock()
	entry := g.open[workspaceID]
	if entry == nil {
		entry = &gate{places: make(chan *held, g.places)}
		for range g.places {
			entry.places <- nil
		}
		g.open[workspaceID] = entry
	}
	if entry.users >= g.places+g.waiting {
		g.mu.Unlock()
		return nil, fmt.Errorf("too many deliveries wait: %w", domain.ErrSendReturnRetry)
	}
	entry.users++
	g.mu.Unlock()

	select {
	case kept := <-entry.places:
		return &turn{gates: g, entry: entry, workspaceID: workspaceID, held: kept}, nil
	case <-ctx.Done():
		g.quit(entry, workspaceID, nil)
		return nil, fmt.Errorf("no place came free in time: %w", domain.ErrSendReturnRetry)
	}
}

// connect returns a context whose reads and writes use the connection of the place, if it holds one.
func (t *turn) connect(ctx context.Context, store ReturnStore) (context.Context, error) {
	if !t.gates.holds {
		return ctx, nil
	}
	if t.held == nil {
		hold, release, err := store.HoldConnection(ctx, t.workspaceID)
		if err != nil {
			return nil, fmt.Errorf("no connection came free: %w", domain.ErrSendReturnRetry)
		}
		t.held = &held{hold: hold, release: release}
	}
	return t.held.hold(ctx), nil
}

// leave gives the place to the next delivery, with its connection unless this one failed: it may
// be broken.
func (t *turn) leave(failed bool) {
	kept := t.held
	if kept != nil && failed {
		kept.release()
		kept = nil
	}
	t.gates.quit(t.entry, t.workspaceID, func() { t.entry.places <- kept })
}

// quit counts a delivery out, once giveBack has freed its place, if it had one. A free place keeps
// no connection when no delivery waits for it.
func (g *gates) quit(entry *gate, workspaceID string, giveBack func()) {
	var unused []*held
	defer func() {
		for _, kept := range unused {
			kept.release()
		}
	}()
	g.mu.Lock()
	defer g.mu.Unlock()
	if giveBack != nil {
		giveBack()
	}
	entry.users--
	if entry.users == 0 {
		delete(g.open, workspaceID)
	}
	if entry.users > g.places-len(entry.places) {
		return
	}
	for range len(entry.places) {
		if kept := <-entry.places; kept != nil {
			unused = append(unused, kept)
		}
		entry.places <- nil
	}
}
