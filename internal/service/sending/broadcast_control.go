package sending

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"time"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/service/sending/decision"
	"github.com/Notifuse/notifuse/pkg/logger"
)

// errBroadcastChanged ends a change prepared from settings that another one replaced meanwhile.
var errBroadcastChanged = errors.New("the broadcast was changed meanwhile")

// changeTries is how many times a change starts again for that reason.
const changeTries = 3

// BroadcastControl does what the users ask of the broadcasts.
type BroadcastControl struct {
	store      BroadcastControlStore
	workspaces Workspaces
	templates  Templates
	feeds      GlobalFeeds
	hints      Hints
	logger     logger.Logger
}

// NewBroadcastControl returns a BroadcastControl.
func NewBroadcastControl(store BroadcastControlStore, workspaces Workspaces, templates Templates, feeds GlobalFeeds, hints Hints, logger logger.Logger) *BroadcastControl {
	return &BroadcastControl{store: store, workspaces: workspaces, templates: templates, feeds: feeds, hints: hints, logger: logger}
}

func refused(reason domain.BroadcastRefusal) error {
	return &domain.ErrBroadcastActionRefused{Reason: reason}
}

// allows returns what accepts an action, or refuses it.
func allows(action decision.BroadcastAction) func(domain.BroadcastStanding) error {
	return func(standing domain.BroadcastStanding) error {
		if reason := decision.AllowsBroadcastAction(action, standing); reason != "" {
			return refused(reason)
		}
		return nil
	}
}

// done tells the workers about an action. One that is not told finds the broadcast a minute later.
func (c *BroadcastControl) done(ctx context.Context, workspaceID string, err error) error {
	if err != nil {
		return err
	}
	if err := c.hints.WorkAdded(context.WithoutCancel(ctx), workspaceID, domain.SendRoleMarketing); err != nil {
		c.logger.WithFields(map[string]interface{}{"workspace_id": workspaceID, "error": err.Error()}).
			Warn("Failed to announce a broadcast, the periodic visit will find it")
	}
	return nil
}

// Schedule plans when a broadcast starts: at once when at is zero.
func (c *BroadcastControl) Schedule(ctx context.Context, workspaceID, broadcastID string, at time.Time) error {
	err := c.change(ctx, workspaceID, broadcastID, func(_ domain.BroadcastStanding, settings domain.BroadcastSettings) domain.BroadcastSettings {
		return settings
	},
		decision.BroadcastActionSchedule, func(change domain.BroadcastChange) error {
			return c.store.ScheduleBroadcast(ctx, workspaceID, broadcastID, at, change)
		})
	return c.done(ctx, workspaceID, err)
}

// BroadcastEdit holds the settings to change. A nil one stays as it is.
type BroadcastEdit struct {
	Name         *string
	Commercial   *bool
	Audience     *domain.AudienceSettings
	Test         *domain.BroadcastTestSettings
	UTM          *domain.UTMParameters
	DataFeed     *domain.DataFeedSettings
	TrackingMode *string
}

// Edit changes the settings of a broadcast. Once it started, only its name and its content can change.
func (c *BroadcastControl) Edit(ctx context.Context, workspaceID, broadcastID string, edit BroadcastEdit) error {
	err := c.change(ctx, workspaceID, broadcastID, func(_ domain.BroadcastStanding, settings domain.BroadcastSettings) domain.BroadcastSettings {
		return edit.apply(settings)
	},
		decision.BroadcastActionEdit, func(change domain.BroadcastChange) error {
			return c.store.EditBroadcast(ctx, workspaceID, broadcastID, change)
		})
	return c.done(ctx, workspaceID, err)
}

func (e BroadcastEdit) apply(settings domain.BroadcastSettings) domain.BroadcastSettings {
	list := settings.Audience.List
	if e.Name != nil {
		settings.Name = *e.Name
	}
	if e.Commercial != nil {
		settings.Commercial = *e.Commercial
	}
	if e.Audience != nil {
		settings.Audience = *e.Audience
	}
	if e.Test != nil {
		if len(e.Test.Variations) == len(settings.Test.Variations) {
			for i, variation := range settings.Test.Variations {
				if settings.Winner != "" && variation.TemplateID == settings.Winner {
					settings.Winner = e.Test.Variations[i].TemplateID // the winner is a variation, whatever its template
					break
				}
			}
		}
		settings.Test = *e.Test
	}
	if e.UTM != nil {
		settings.UTM = e.UTM
	}
	if e.DataFeed != nil {
		// What the global feed answered is not a setting: it stays as long as the feed does.
		feed := *e.DataFeed
		feed.GlobalFeedData, feed.GlobalFeedFetchedAt = nil, nil
		if before := settings.DataFeed; before != nil && reflect.DeepEqual(before.GlobalFeed, feed.GlobalFeed) {
			feed.GlobalFeedData, feed.GlobalFeedFetchedAt = before.GlobalFeedData, before.GlobalFeedFetchedAt
		}
		settings.DataFeed = &feed
	}
	if e.TrackingMode != nil {
		settings.TrackingMode = *e.TrackingMode
	}
	if settings.DataFeed != nil && settings.Audience.List != list { // the feed was asked about another list
		feed := *settings.DataFeed
		feed.GlobalFeedData, feed.GlobalFeedFetchedAt = nil, nil
		settings.DataFeed = &feed
	}
	return settings
}

// change schedules, edits or resumes a broadcast. What it needs from outside the database is read before the
// transaction, which checks that it is still what the broadcast asks for.
func (c *BroadcastControl) change(ctx context.Context, workspaceID, broadcastID string, apply func(domain.BroadcastStanding, domain.BroadcastSettings) domain.BroadcastSettings, action decision.BroadcastAction, write func(domain.BroadcastChange) error) error {
	workspace, err := c.workspaces.GetByID(ctx, workspaceID)
	if err != nil {
		return err
	}
	for try := 1; ; try++ {
		if err = c.changeOnce(ctx, workspace, broadcastID, apply, action, write); !errors.Is(err, errBroadcastChanged) || try == changeTries {
			return err
		}
	}
}

func (c *BroadcastControl) changeOnce(ctx context.Context, workspace *domain.Workspace, broadcastID string, apply func(domain.BroadcastStanding, domain.BroadcastSettings) domain.BroadcastSettings, action decision.BroadcastAction, write func(domain.BroadcastChange) error) error {
	standing, before, err := c.store.ReadBroadcast(ctx, workspace.ID, broadcastID)
	if err != nil {
		return err
	}
	after := apply(standing, before)
	if err := checkChange(workspace, action, standing, before, after); err != nil {
		return err
	}
	if starts(action, standing) {
		if err := checkTemplateSenders(ctx, workspace, after, c.templates); err != nil {
			return err
		}
	}
	var answer map[string]interface{}
	var fetchedAt time.Time
	fetched := false
	if c.needsGlobalFeed(action, standing, after) {
		listName, err := c.store.ListName(ctx, workspace.ID, after.Audience.List)
		if err != nil {
			return err
		}
		answer, err = c.feeds.FetchGlobal(ctx, after.DataFeed.GlobalFeed, &domain.GlobalFeedRequestPayload{
			Broadcast: domain.GlobalFeedBroadcast{ID: broadcastID, Name: after.Name},
			List:      domain.GlobalFeedList{ID: after.Audience.List, Name: listName},
			Workspace: domain.GlobalFeedWorkspace{ID: workspace.ID, Name: workspace.Name},
		})
		if err != nil {
			return fmt.Errorf("failed to fetch global feed: %w", err)
		}
		fetched, fetchedAt = true, time.Now().UTC()
	}
	started := standing.Copied
	return write(func(standing domain.BroadcastStanding, stored domain.BroadcastSettings) (domain.BroadcastSettings, error) {
		now := apply(standing, stored)
		if action == decision.BroadcastActionResume && standing.Copied != started {
			return now, errBroadcastChanged // what a start needs was not looked at, or for nothing
		}
		if err := checkChange(workspace, action, standing, stored, now); err != nil {
			return now, err
		}
		if starts(action, standing) && !reflect.DeepEqual(now.Test.Variations, after.Test.Variations) {
			return now, errBroadcastChanged // the senders of other templates were looked at
		}
		switch {
		case fetched && (now.DataFeed == nil || !reflect.DeepEqual(now.DataFeed.GlobalFeed, after.DataFeed.GlobalFeed) || now.Audience.List != after.Audience.List),
			!fetched && c.needsGlobalFeed(action, standing, now):
			return now, errBroadcastChanged
		case fetched:
			feed := *now.DataFeed
			feed.GlobalFeedData, feed.GlobalFeedFetchedAt = answer, &fetchedAt
			now.DataFeed = &feed
		}
		return now, nil
	})
}

// starts reports whether an action makes a broadcast leave that never did: what could not be sent is refused.
func starts(action decision.BroadcastAction, standing domain.BroadcastStanding) bool {
	return action == decision.BroadcastActionSchedule || action == decision.BroadcastActionResume && !standing.Copied
}

// checkTemplateSenders refuses a broadcast that would be paused at its first email: a variation leaves the
// sender to its template, which names one that the integration no longer has, or none while the integration has
// no default one. A template that cannot be read refuses nothing.
func checkTemplateSenders(ctx context.Context, workspace *domain.Workspace, settings domain.BroadcastSettings, templates Templates) error {
	provider := &workspace.SendChain(domain.SendRoleMarketing)[0].EmailProvider
	for _, variation := range settings.Test.Variations {
		if variation.SenderID != "" {
			continue
		}
		template, err := templates.GetTemplateByID(ctx, workspace.ID, variation.TemplateID, 0)
		if err != nil || template.Email == nil {
			continue
		}
		senders := []string{template.Email.SenderID}
		for _, translation := range template.Translations {
			if translation.Email != nil {
				senders = append(senders, translation.Email.SenderID)
			}
		}
		for _, sender := range senders {
			if _, err := provider.ResolveSender(sender, ""); err != nil {
				return domain.NewValidationError(fmt.Sprintf("the marketing email integration has no sender for template %s: choose one in the broadcast or in the template", variation.TemplateID))
			}
		}
	}
	return nil
}

// needsGlobalFeed reports whether the global feed has to be read: each time the broadcast is scheduled, when an
// edit changes the feed of one that already was, and when one that never started is resumed without its answer.
func (c *BroadcastControl) needsGlobalFeed(action decision.BroadcastAction, standing domain.BroadcastStanding, settings domain.BroadcastSettings) bool {
	feed := settings.DataFeed
	if feed == nil || feed.GlobalFeed == nil || !feed.GlobalFeed.Enabled {
		return false
	}
	if action == decision.BroadcastActionSchedule {
		return true
	}
	return feed.GlobalFeedFetchedAt == nil && standing.Status != domain.BroadcastStatusDraft && (action == decision.BroadcastActionEdit || starts(action, standing))
}

// checkChange refuses a change that the broadcast does not allow, or that could not be sent.
func checkChange(workspace *domain.Workspace, action decision.BroadcastAction, standing domain.BroadcastStanding, before, after domain.BroadcastSettings) error {
	if err := allows(action)(standing); err != nil {
		return err
	}
	if action == decision.BroadcastActionResume && standing.Copied {
		return nil // it goes on with the settings it left with
	}
	if standing.Copied {
		for _, field := range changedFields(before, after) {
			if !decision.EditableWhilePaused(field) {
				return refused(domain.BroadcastRefusalFrozen)
			}
		}
	}
	if action == decision.BroadcastActionEdit && standing.Status == domain.BroadcastStatusDraft {
		return nil
	}
	if starts(action, standing) && !canSend(workspace) {
		return refused(domain.BroadcastRefusalNoIntegration)
	}
	return checkSettings(workspace, after)
}

// changedFields returns the settings that differ.
func changedFields(before, after domain.BroadcastSettings) []decision.BroadcastField {
	var changed []decision.BroadcastField
	add := func(field decision.BroadcastField, differs bool) {
		if differs {
			changed = append(changed, field)
		}
	}
	add(decision.BroadcastFieldName, before.Name != after.Name)
	add(decision.BroadcastFieldCommercial, before.Commercial != after.Commercial)
	add(decision.BroadcastFieldAudience, before.Audience.List != after.Audience.List || before.Audience.ExcludeUnsubscribed != after.Audience.ExcludeUnsubscribed ||
		!sameTexts(before.Audience.Segments, after.Audience.Segments))
	add(decision.BroadcastFieldTracking, before.TrackingMode != after.TrackingMode || !reflect.DeepEqual(before.UTM, after.UTM))
	add(decision.BroadcastFieldDataFeed, !reflect.DeepEqual(before.DataFeed, after.DataFeed))
	add(decision.BroadcastFieldABTest, !reflect.DeepEqual(testWithoutContent(before.Test), testWithoutContent(after.Test)))
	if len(before.Test.Variations) == len(after.Test.Variations) {
		for i := range before.Test.Variations {
			add(decision.BroadcastFieldTemplate, before.Test.Variations[i].TemplateID != after.Test.Variations[i].TemplateID)
			add(decision.BroadcastFieldSender, before.Test.Variations[i].SenderID != after.Test.Variations[i].SenderID)
		}
	}
	return changed
}

func sameTexts(a, b []string) bool {
	return len(a) == len(b) && (len(a) == 0 || reflect.DeepEqual(a, b))
}

// testWithoutContent keeps of a test what decides who receives which variation, and when.
func testWithoutContent(test domain.BroadcastTestSettings) domain.BroadcastTestSettings {
	test.Variations = make([]domain.BroadcastVariation, len(test.Variations))
	return test
}

// CheckScheduled refuses the settings of a broadcast that was scheduled without the engine, as scheduling it
// would. A workspace without a marketing integration refuses no sender: the broadcast waits for one.
func CheckScheduled(ctx context.Context, workspace *domain.Workspace, settings domain.BroadcastSettings, templates Templates) error {
	if len(workspace.SendChain(domain.SendRoleMarketing)) > 0 {
		if err := checkSettings(workspace, settings); err != nil {
			return err
		}
		return checkTemplateSenders(ctx, workspace, settings, templates)
	}
	variations := make([]domain.BroadcastVariation, len(settings.Test.Variations))
	for i, variation := range settings.Test.Variations {
		variation.SenderID = ""
		variations[i] = variation
	}
	settings.Test.Variations = variations
	return checkSettings(workspace, settings)
}

// checkSettings refuses settings that could not be sent.
func checkSettings(workspace *domain.Workspace, settings domain.BroadcastSettings) error {
	variations := settings.Test.Variations
	if len(variations) == 0 {
		return domain.NewValidationError("the broadcast has no template")
	}
	seen := map[string]bool{}
	for _, variation := range variations {
		if variation.TemplateID == "" || seen[variation.TemplateID] {
			return domain.NewValidationError("each variation needs a template of its own")
		}
		seen[variation.TemplateID] = true
	}
	if settings.Commercial && settings.Audience.List == "" {
		return domain.NewValidationError("a commercial broadcast needs a list")
	}
	if settings.Test.Enabled && !decision.ValidABTest(settings.Test.SamplePercentage, len(variations), testDuration(settings.Test)) {
		return domain.NewValidationError("the A/B test needs two variations or more, a sample from 1 to 100 percent, and at most 72 hours")
	}
	if settings.Test.Enabled && settings.Test.TestDurationHours < 0 {
		return domain.NewValidationError("the duration of the A/B test cannot be negative")
	}
	if test := settings.Test; test.Enabled && test.AutoSendWinner && (test.TestDurationHours == 0 ||
		test.AutoSendWinnerMetric != domain.TestWinnerMetricOpenRate && test.AutoSendWinnerMetric != domain.TestWinnerMetricClickRate) {
		return domain.NewValidationError("an automatic winner needs a test duration, and to be chosen by open rate or click rate")
	}
	var provider *domain.EmailProvider
	if chain := workspace.SendChain(domain.SendRoleMarketing); len(chain) > 0 {
		provider = &chain[0].EmailProvider
	}
	return domain.CheckVariationSenders(provider, variations)
}

// Draft makes a broadcast a draft again, as long as none of its emails exists.
func (c *BroadcastControl) Draft(ctx context.Context, workspaceID, broadcastID string) error {
	return c.done(ctx, workspaceID, c.store.DraftBroadcast(ctx, workspaceID, broadcastID, allows(decision.BroadcastActionDraft)))
}

// Pause stops a broadcast until it is resumed.
func (c *BroadcastControl) Pause(ctx context.Context, workspaceID, broadcastID string) error {
	return c.done(ctx, workspaceID, c.store.PauseBroadcast(ctx, workspaceID, broadcastID, allows(decision.BroadcastActionPause)))
}

// Resume makes a paused broadcast go on. One that never started is scheduled again at its date, at once when
// that is past, and is refused what a schedule is.
func (c *BroadcastControl) Resume(ctx context.Context, workspaceID, broadcastID string) error {
	err := c.change(ctx, workspaceID, broadcastID, func(_ domain.BroadcastStanding, settings domain.BroadcastSettings) domain.BroadcastSettings {
		return settings
	},
		decision.BroadcastActionResume, func(change domain.BroadcastChange) error {
			return c.store.ResumeBroadcast(ctx, workspaceID, broadcastID, decision.Lifetime(domain.SendSourceBroadcast, 0), change)
		})
	return c.done(ctx, workspaceID, err)
}

// Cancel stops a broadcast for good.
func (c *BroadcastControl) Cancel(ctx context.Context, workspaceID, broadcastID string) error {
	return c.done(ctx, workspaceID, c.store.CancelBroadcast(ctx, workspaceID, broadcastID, allows(decision.BroadcastActionCancel)))
}

// Relaunch sends again the emails of a broadcast that failed or expired, and those it never sent.
func (c *BroadcastControl) Relaunch(ctx context.Context, workspaceID, broadcastID string) error {
	unfinished, err := c.store.BroadcastUnfinished(ctx, workspaceID, broadcastID)
	if err != nil {
		return err
	}
	return c.done(ctx, workspaceID, c.store.RelaunchBroadcast(ctx, workspaceID, broadcastID, decision.Lifetime(domain.SendSourceBroadcast, 0),
		func(standing domain.BroadcastStanding) error {
			standing.Unfinished = unfinished
			return allows(decision.BroadcastActionRelaunch)(standing)
		}))
}

// ChooseWinner chooses the variation everyone else receives.
func (c *BroadcastControl) ChooseWinner(ctx context.Context, workspaceID, broadcastID, templateID string) error {
	return c.done(ctx, workspaceID, c.store.ChooseBroadcastWinner(ctx, workspaceID, broadcastID, templateID, allows(decision.BroadcastActionChooseWinner)))
}

// Delete removes a broadcast that is over, or that never started.
func (c *BroadcastControl) Delete(ctx context.Context, workspaceID, broadcastID string) error {
	return c.done(ctx, workspaceID, c.store.DeleteBroadcast(ctx, workspaceID, broadcastID, allows(decision.BroadcastActionDelete)))
}
