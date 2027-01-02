package sending

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
)

// fakeFeeds answers the global feed, and keeps what it was asked.
type fakeFeeds struct {
	calls  []domain.GlobalFeedRequestPayload
	answer map[string]interface{}
	err    error
	during func()
}

func (f *fakeFeeds) FetchGlobal(_ context.Context, _ *domain.GlobalFeedSettings, payload *domain.GlobalFeedRequestPayload) (map[string]interface{}, error) {
	f.calls = append(f.calls, *payload)
	if f.during != nil {
		f.during()
	}
	return f.answer, f.err
}

// fakeTemplates holds templates by their id.
type fakeTemplates map[string]*domain.Template

func (f fakeTemplates) GetTemplateByID(_ context.Context, _, id string, _ int64) (*domain.Template, error) {
	if template := f[id]; template != nil {
		return template, nil
	}
	return nil, &domain.ErrTemplateNotFound{Message: id}
}

// controlled is a broadcast in memory behind a mocked store, with the actions on it.
type controlled struct {
	*BroadcastControl
	store     *MockBroadcastControlStore
	hints     *MockHints
	feeds     *fakeFeeds
	templates fakeTemplates
	standing  domain.BroadcastStanding
	settings  domain.BroadcastSettings
	written   int
	// resumes lets the broadcast be resumed.
	resumes func()
}

func newControlled(t *testing.T, workspace *domain.Workspace, status domain.BroadcastStatus) *controlled {
	ctrl := gomock.NewController(t)
	c := &controlled{store: NewMockBroadcastControlStore(ctrl), hints: NewMockHints(ctrl), feeds: &fakeFeeds{answer: map[string]interface{}{"offer": "ten"}}, templates: fakeTemplates{}}
	c.standing = domain.BroadcastStanding{Status: status}
	c.settings = domain.BroadcastSettings{Name: "The letter", Commercial: true, Audience: domain.AudienceSettings{List: "news"},
		Test: domain.BroadcastTestSettings{Variations: []domain.BroadcastVariation{{VariationName: "A", TemplateID: "letter", SenderID: "sender-first"}}}}
	c.BroadcastControl = NewBroadcastControl(c.store, fakeWorkspaces{testWorkspace: workspace}, c.templates, c.feeds, c.hints, testLogger())
	c.store.EXPECT().ReadBroadcast(gomock.Any(), testWorkspace, "campaign").DoAndReturn(func(context.Context, string, string) (domain.BroadcastStanding, domain.BroadcastSettings, error) {
		return c.standing, c.settings, nil
	}).AnyTimes()
	c.store.EXPECT().ListName(gomock.Any(), testWorkspace, gomock.Any()).DoAndReturn(func(_ context.Context, _, id string) (string, error) {
		return "The list " + id, nil
	}).AnyTimes()
	write := func(change domain.BroadcastChange) error {
		changed, err := change(c.standing, c.settings)
		if err == nil {
			c.settings = changed
			c.written++
		}
		return err
	}
	c.store.EXPECT().ScheduleBroadcast(gomock.Any(), testWorkspace, "campaign", gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ context.Context, _, _ string, _ time.Time, change domain.BroadcastChange) error {
			return write(change)
		}).AnyTimes()
	resume := func(_ context.Context, _, _ string, _ time.Duration, change domain.BroadcastChange) error {
		return write(change)
	}
	if status == domain.BroadcastStatusPaused {
		c.standing.Dated = true
	}
	c.resumes = func() {
		c.store.EXPECT().ResumeBroadcast(gomock.Any(), testWorkspace, "campaign", gomock.Any(), gomock.Any()).DoAndReturn(resume).AnyTimes()
	}
	c.store.EXPECT().EditBroadcast(gomock.Any(), testWorkspace, "campaign", gomock.Any()).
		DoAndReturn(func(_ context.Context, _, _ string, change domain.BroadcastChange) error { return write(change) }).AnyTimes()
	return c
}

func (c *controlled) announces(times int) {
	c.hints.EXPECT().WorkAdded(gomock.Any(), testWorkspace, domain.SendRoleMarketing).Return(errors.New("system database away")).Times(times)
}

func one() *domain.Workspace {
	return workspaceWith(emailIntegration("first", domain.EmailProviderKindSMTP))
}

func requireActionRefused(t *testing.T, err error, reason domain.BroadcastRefusal) {
	t.Helper()
	var refused *domain.ErrBroadcastActionRefused
	require.ErrorAs(t, err, &refused)
	assert.Equal(t, reason, refused.Reason)
}

func TestActionsAskTheStoreThenTellTheWorkers(t *testing.T) {
	type decided = func(domain.BroadcastStanding) error
	allowed := func(t *testing.T, decide decided, at, notAt domain.BroadcastStanding) error {
		t.Helper()
		assert.Error(t, decide(notAt))
		return decide(at)
	}
	at := func(status domain.BroadcastStatus) domain.BroadcastStanding {
		return domain.BroadcastStanding{Status: status}
	}
	draft, scheduled, paused := at(domain.BroadcastStatusDraft), at(domain.BroadcastStatusScheduled), at(domain.BroadcastStatusPaused)
	paused.Dated = true
	sampling := domain.BroadcastStanding{Status: domain.BroadcastStatusSending, Phase: domain.BroadcastABPhaseTesting}
	validity := 6 * 24 * time.Hour
	ctx := context.Background()
	for name, tt := range map[string]struct {
		expect func(*controlled, *testing.T)
		run    func(*controlled) error
	}{
		"draft": {func(c *controlled, t *testing.T) {
			c.store.EXPECT().DraftBroadcast(gomock.Any(), testWorkspace, "campaign", gomock.Any()).DoAndReturn(func(_ context.Context, _, _ string, decide decided) error {
				return allowed(t, decide, scheduled, draft)
			})
		}, func(c *controlled) error { return c.Draft(ctx, testWorkspace, "campaign") }},
		"pause": {func(c *controlled, t *testing.T) {
			c.store.EXPECT().PauseBroadcast(gomock.Any(), testWorkspace, "campaign", gomock.Any()).DoAndReturn(func(_ context.Context, _, _ string, decide decided) error {
				return allowed(t, decide, scheduled, draft)
			})
		}, func(c *controlled) error { return c.Pause(ctx, testWorkspace, "campaign") }},
		"resume": {func(c *controlled, t *testing.T) {
			c.standing = paused
			c.store.EXPECT().ResumeBroadcast(gomock.Any(), testWorkspace, "campaign", validity, gomock.Any()).
				DoAndReturn(func(_ context.Context, _, _ string, _ time.Duration, change domain.BroadcastChange) error {
					return allowed(t, func(standing domain.BroadcastStanding) error {
						_, err := change(standing, c.settings)
						return err
					}, paused, draft)
				})
		}, func(c *controlled) error { return c.Resume(ctx, testWorkspace, "campaign") }},
		"cancel": {func(c *controlled, t *testing.T) {
			c.store.EXPECT().CancelBroadcast(gomock.Any(), testWorkspace, "campaign", gomock.Any()).DoAndReturn(func(_ context.Context, _, _ string, decide decided) error { return allowed(t, decide, paused, draft) })
		}, func(c *controlled) error { return c.Cancel(ctx, testWorkspace, "campaign") }},
		"relaunch": {func(c *controlled, t *testing.T) {
			c.store.EXPECT().BroadcastUnfinished(gomock.Any(), testWorkspace, "campaign").Return(7, nil)
			c.store.EXPECT().RelaunchBroadcast(gomock.Any(), testWorkspace, "campaign", validity, gomock.Any()).
				DoAndReturn(func(_ context.Context, _, _ string, _ time.Duration, decide decided) error {
					return allowed(t, decide, domain.BroadcastStanding{Status: domain.BroadcastStatusCompleted, Copied: true}, paused)
				})
		}, func(c *controlled) error {
			unfinished, err := c.Relaunch(ctx, testWorkspace, "campaign")
			assert.Equal(t, 7, unfinished)
			return err
		}},
		"winner": {func(c *controlled, t *testing.T) {
			c.store.EXPECT().ChooseBroadcastWinner(gomock.Any(), testWorkspace, "campaign", "other", gomock.Any()).
				DoAndReturn(func(_ context.Context, _, _, _ string, decide decided) error {
					return allowed(t, decide, sampling, paused)
				})
		}, func(c *controlled) error { return c.ChooseWinner(ctx, testWorkspace, "campaign", "other") }},
		"delete": {func(c *controlled, t *testing.T) {
			c.store.EXPECT().DeleteBroadcast(gomock.Any(), testWorkspace, "campaign", gomock.Any()).DoAndReturn(func(_ context.Context, _, _ string, decide decided) error { return allowed(t, decide, draft, paused) })
		}, func(c *controlled) error { return c.Delete(ctx, testWorkspace, "campaign") }},
	} {
		t.Run(name, func(t *testing.T) {
			c := newControlled(t, one(), domain.BroadcastStatusDraft)
			tt.expect(c, t)
			c.announces(1)
			require.NoError(t, tt.run(c), "an announcement that fails does not undo the action")
		})
	}
	t.Run("a relaunch that cannot look for failures", func(t *testing.T) {
		c := newControlled(t, one(), domain.BroadcastStatusCompleted)
		c.store.EXPECT().BroadcastUnfinished(gomock.Any(), testWorkspace, "campaign").Return(0, errAway)
		_, err := c.Relaunch(ctx, testWorkspace, "campaign")
		require.ErrorIs(t, err, errAway)
	})
}

// Requirements: SEND-018.
func TestScheduleRefusesWhatCannotBeSent(t *testing.T) {
	ctx := context.Background()
	disabled := emailIntegration("first", domain.EmailProviderKindSMTP)
	disabled.Sending = &domain.IntegrationSending{Disabled: true}
	variations := func(ids ...string) []domain.BroadcastVariation {
		var all []domain.BroadcastVariation
		for _, id := range ids {
			all = append(all, domain.BroadcastVariation{TemplateID: id})
		}
		return all
	}
	for name, tt := range map[string]struct {
		workspace *domain.Workspace
		edit      func(*domain.BroadcastSettings)
		reason    domain.BroadcastRefusal
	}{
		"no integration":            {workspaceWith(), func(*domain.BroadcastSettings) {}, domain.BroadcastRefusalNoIntegration},
		"its integration disabled":  {workspaceWith(disabled), func(*domain.BroadcastSettings) {}, domain.BroadcastRefusalNoIntegration},
		"no template":               {one(), func(s *domain.BroadcastSettings) { s.Test.Variations = nil }, ""},
		"an empty template":         {one(), func(s *domain.BroadcastSettings) { s.Test.Variations = variations("") }, ""},
		"the same template twice":   {one(), func(s *domain.BroadcastSettings) { s.Test.Variations = variations("letter", "letter") }, ""},
		"a sender that has gone":    {one(), func(s *domain.BroadcastSettings) { s.Test.Variations[0].SenderID = "gone" }, ""},
		"commercial without a list": {one(), func(s *domain.BroadcastSettings) { s.Audience.List = "" }, ""},
		"a test of one variation":   {one(), func(s *domain.BroadcastSettings) { s.Test.Enabled, s.Test.SamplePercentage = true, 50 }, ""},
		"a test of nobody": {one(), func(s *domain.BroadcastSettings) {
			s.Test.Enabled, s.Test.Variations = true, variations("letter", "other")
		}, ""},
		"a test that ends before it starts": {one(), func(s *domain.BroadcastSettings) {
			s.Test = testWithWinner()
			s.Test.AutoSendWinner, s.Test.TestDurationHours = false, -1
		}, ""},
		"an automatic winner without a duration": {one(), func(s *domain.BroadcastSettings) {
			s.Test = testWithWinner()
			s.Test.TestDurationHours = 0
		}, ""},
		"an automatic winner without a metric": {one(), func(s *domain.BroadcastSettings) {
			s.Test = testWithWinner()
			s.Test.AutoSendWinnerMetric = ""
		}, ""},
		"an automatic winner by an unknown metric": {one(), func(s *domain.BroadcastSettings) {
			s.Test = testWithWinner()
			s.Test.AutoSendWinnerMetric = "luck"
		}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			c := newControlled(t, tt.workspace, domain.BroadcastStatusDraft)
			tt.edit(&c.settings)
			err := c.Schedule(ctx, testWorkspace, "campaign", time.Time{})
			if tt.reason != "" {
				requireActionRefused(t, err, tt.reason)
			} else {
				require.Error(t, err)
			}
			assert.Zero(t, c.written)
			name, invalid := "Still a draft", c.settings.Validate()
			if invalid == nil {
				c.announces(1)
			}
			err = c.Edit(ctx, testWorkspace, "campaign", domain.BroadcastEdit{Name: &name})
			assert.Equal(t, invalid == nil, err == nil, "a draft can miss what is outside its settings, such as an integration: %v", err)

			paused := newControlled(t, tt.workspace, domain.BroadcastStatusPaused)
			paused.resumes()
			tt.edit(&paused.settings)
			err = paused.Resume(ctx, testWorkspace, "campaign")
			if tt.reason != "" {
				requireActionRefused(t, err, tt.reason)
			} else {
				require.Error(t, err)
			}
			assert.Zero(t, paused.written, "one that never started is refused the same")
			paused.standing.Copied = true
			paused.announces(1)
			require.NoError(t, paused.Resume(ctx, testWorkspace, "campaign"), "one that started goes on")
		})
	}
}

func TestResumeOfABroadcastThatNeverStarted(t *testing.T) {
	ctx := context.Background()
	never := func(t *testing.T) *controlled {
		c := newControlled(t, one(), domain.BroadcastStatusPaused)
		c.resumes()
		return c
	}
	t.Run("without a date", func(t *testing.T) {
		c := never(t)
		c.standing.Dated = false
		requireActionRefused(t, c.Resume(ctx, testWorkspace, "campaign"), domain.BroadcastRefusalNoDate)
	})
	t.Run("the sender of its template is gone", func(t *testing.T) {
		c := never(t)
		c.settings.Test.Variations[0].SenderID = ""
		c.templates["letter"] = &domain.Template{Email: &domain.EmailTemplate{SenderID: "gone"}}
		var invalid domain.ValidationError
		require.ErrorAs(t, c.Resume(ctx, testWorkspace, "campaign"), &invalid)
		assert.Zero(t, c.written)
		c.standing.Copied = true
		c.announces(1)
		require.NoError(t, c.Resume(ctx, testWorkspace, "campaign"), "one that started is paused again if it must")
	})
	t.Run("its global feed was never read", func(t *testing.T) {
		c := never(t)
		c.settings.DataFeed = globalFeed("https://feed.example.com")
		c.announces(2)
		require.NoError(t, c.Resume(ctx, testWorkspace, "campaign"))
		assert.Equal(t, domain.MapOfAny{"offer": "ten"}, c.settings.DataFeed.GlobalFeedData)
		require.NoError(t, c.Resume(ctx, testWorkspace, "campaign"))
		assert.Len(t, c.feeds.calls, 1, "it keeps the answer")
	})
	t.Run("one that started never reads it", func(t *testing.T) {
		c := never(t)
		c.standing.Copied = true
		c.settings.DataFeed = globalFeed("https://feed.example.com")
		c.announces(1)
		require.NoError(t, c.Resume(ctx, testWorkspace, "campaign"))
		assert.Empty(t, c.feeds.calls)
	})
	t.Run("it went back to its start after it was read", func(t *testing.T) {
		c := never(t)
		c.standing.Copied = true
		c.settings.Test.Variations[0].SenderID = ""
		c.templates["letter"] = &domain.Template{Email: &domain.EmailTemplate{SenderID: "gone"}}
		store := &rewindingStore{MockBroadcastControlStore: c.store, rewind: func() { c.standing.Copied = false }}
		c.BroadcastControl.store = store
		var invalid domain.ValidationError
		require.ErrorAs(t, c.Resume(ctx, testWorkspace, "campaign"), &invalid, "its sender is looked at the second time")
		assert.Equal(t, 2, store.reads)
		assert.Zero(t, c.written)
	})
	t.Run("its template was replaced after it was read", func(t *testing.T) {
		c := never(t)
		c.templates["other"] = &domain.Template{Email: &domain.EmailTemplate{SenderID: "gone"}}
		store := &rewindingStore{MockBroadcastControlStore: c.store, rewind: func() {
			c.settings.Test.Variations = []domain.BroadcastVariation{{VariationName: "A", TemplateID: "other"}}
		}}
		c.BroadcastControl.store = store
		var invalid domain.ValidationError
		require.ErrorAs(t, c.Resume(ctx, testWorkspace, "campaign"), &invalid, "the sender of the new one is looked at")
		assert.Equal(t, 2, store.reads)
		assert.Zero(t, c.written)
	})
}

// rewindingStore changes the broadcast right after it was read the first time.
type rewindingStore struct {
	*MockBroadcastControlStore
	rewind func()
	reads  int
}

func (s *rewindingStore) ReadBroadcast(ctx context.Context, workspaceID, broadcastID string) (domain.BroadcastStanding, domain.BroadcastSettings, error) {
	standing, settings, err := s.MockBroadcastControlStore.ReadBroadcast(ctx, workspaceID, broadcastID)
	if s.reads++; s.reads == 1 {
		s.rewind()
	}
	return standing, settings, err
}

// Requirements: SEND-018.
func TestScheduleAcceptsAValidTest(t *testing.T) {
	for name, edit := range map[string]func(*domain.BroadcastTestSettings){
		"by open rate":  func(*domain.BroadcastTestSettings) {},
		"by click rate": func(test *domain.BroadcastTestSettings) { test.AutoSendWinnerMetric = domain.TestWinnerMetricClickRate },
		"by hand, without a duration": func(test *domain.BroadcastTestSettings) {
			test.AutoSendWinner, test.AutoSendWinnerMetric, test.TestDurationHours = false, "", 0
		},
	} {
		t.Run(name, func(t *testing.T) {
			c := newControlled(t, one(), domain.BroadcastStatusDraft)
			c.settings.Test = testWithWinner()
			edit(&c.settings.Test)
			c.announces(1)
			require.NoError(t, c.Schedule(context.Background(), testWorkspace, "campaign", time.Time{}))
		})
	}
}

func TestScheduleRefusesATemplateWhoseSenderIsGone(t *testing.T) {
	ctx := context.Background()
	letter := func(sender string, translated ...string) *domain.Template {
		template := &domain.Template{Email: &domain.EmailTemplate{SenderID: sender}, Translations: map[string]domain.TemplateTranslation{"de": {}}}
		if len(translated) > 0 {
			template.Translations["fr"] = domain.TemplateTranslation{Email: &domain.EmailTemplate{SenderID: translated[0]}}
		}
		return template
	}
	withoutDefault := emailIntegration("first", domain.EmailProviderKindSMTP)
	withoutDefault.EmailProvider.Senders = slices.Clone(withoutDefault.EmailProvider.Senders)
	for i := range withoutDefault.EmailProvider.Senders {
		withoutDefault.EmailProvider.Senders[i].IsDefault = false
	}
	t.Run("none named, and no default one", func(t *testing.T) {
		c := newControlled(t, workspaceWith(withoutDefault), domain.BroadcastStatusDraft)
		c.settings.Test.Variations[0].SenderID = ""
		c.templates["letter"] = letter("")
		var invalid domain.ValidationError
		require.ErrorAs(t, c.Schedule(ctx, testWorkspace, "campaign", time.Time{}), &invalid)
	})
	for name, tt := range map[string]struct {
		variation string
		template  *domain.Template
		refused   bool
	}{
		"there":                     {"", letter("sender-first"), false},
		"none named":                {"", letter(""), false},
		"gone":                      {"", letter("gone"), true},
		"gone from a translation":   {"", letter("sender-first", "gone"), true},
		"the variation has another": {"sender-first", letter("gone"), false},
		"the template is not found": {"", nil, false},
		"the template has no email": {"", &domain.Template{}, false},
	} {
		t.Run(name, func(t *testing.T) {
			c := newControlled(t, one(), domain.BroadcastStatusDraft)
			c.settings.Test.Variations[0].SenderID = tt.variation
			if tt.template != nil {
				c.templates["letter"] = tt.template
			}
			if !tt.refused {
				c.announces(1)
				require.NoError(t, c.Schedule(ctx, testWorkspace, "campaign", time.Time{}))
				return
			}
			var invalid domain.ValidationError
			require.ErrorAs(t, c.Schedule(ctx, testWorkspace, "campaign", time.Time{}), &invalid)
			assert.Zero(t, c.written)

			paused := newControlled(t, one(), domain.BroadcastStatusPaused)
			paused.settings, paused.templates["letter"] = c.settings, tt.template
			name := "Another name"
			paused.announces(1)
			require.NoError(t, paused.Edit(ctx, testWorkspace, "campaign", domain.BroadcastEdit{Name: &name}), "it can still be edited")
		})
	}
}

func globalFeed(url string) *domain.DataFeedSettings {
	return &domain.DataFeedSettings{GlobalFeed: &domain.GlobalFeedSettings{Enabled: true, URL: url}}
}

// Requirements: SEND-175.
func TestGlobalFeedIsReadBeforeTheBroadcastIsWritten(t *testing.T) {
	ctx := context.Background()
	t.Run("each time it is scheduled", func(t *testing.T) {
		c := newControlled(t, one(), domain.BroadcastStatusDraft)
		c.settings.DataFeed = globalFeed("https://feed.example.com")
		c.feeds.during = func() { assert.Zero(t, c.written) }
		c.announces(1)
		require.NoError(t, c.Schedule(ctx, testWorkspace, "campaign", time.Time{}))
		assert.Equal(t, domain.MapOfAny{"offer": "ten"}, c.settings.DataFeed.GlobalFeedData)
		assert.NotNil(t, c.settings.DataFeed.GlobalFeedFetchedAt)
		require.Len(t, c.feeds.calls, 1)
		assert.Equal(t, domain.GlobalFeedRequestPayload{Broadcast: domain.GlobalFeedBroadcast{ID: "campaign", Name: "The letter"},
			List: domain.GlobalFeedList{ID: "news", Name: "The list news"}, Workspace: domain.GlobalFeedWorkspace{ID: testWorkspace, Name: "Test"}}, c.feeds.calls[0])
	})
	t.Run("a feed that fails changes nothing", func(t *testing.T) {
		c := newControlled(t, one(), domain.BroadcastStatusDraft)
		c.settings.DataFeed, c.feeds.err = globalFeed("https://feed.example.com"), errors.New("status 500")
		require.ErrorIs(t, c.Schedule(ctx, testWorkspace, "campaign", time.Time{}), c.feeds.err)
		assert.Zero(t, c.written)
	})
	t.Run("an edit keeps the answer of the same feed", func(t *testing.T) {
		c := newControlled(t, one(), domain.BroadcastStatusPaused)
		c.standing.Copied = true
		fetchedAt := time.Now()
		c.settings.DataFeed = globalFeed("https://feed.example.com")
		c.settings.DataFeed.GlobalFeedData, c.settings.DataFeed.GlobalFeedFetchedAt = domain.MapOfAny{"offer": "five"}, &fetchedAt
		c.announces(2)
		require.NoError(t, c.Edit(ctx, testWorkspace, "campaign", domain.BroadcastEdit{DataFeed: globalFeed("https://feed.example.com")}))
		assert.Equal(t, domain.MapOfAny{"offer": "five"}, c.settings.DataFeed.GlobalFeedData)
		assert.Empty(t, c.feeds.calls)
		require.NoError(t, c.Edit(ctx, testWorkspace, "campaign", domain.BroadcastEdit{DataFeed: globalFeed("https://other.example.com")}))
		assert.Equal(t, domain.MapOfAny{"offer": "ten"}, c.settings.DataFeed.GlobalFeedData)
		assert.Len(t, c.feeds.calls, 1)
	})
	answered := func(t *testing.T, copied bool) *controlled {
		c := newControlled(t, one(), domain.BroadcastStatusPaused)
		c.standing.Copied = copied
		fetchedAt := time.Now()
		c.settings.DataFeed = globalFeed("https://feed.example.com")
		c.settings.DataFeed.GlobalFeedData, c.settings.DataFeed.GlobalFeedFetchedAt = domain.MapOfAny{"offer": "five"}, &fetchedAt
		return c
	}
	t.Run("the list changes", func(t *testing.T) {
		c := answered(t, false)
		offers := "offers"
		c.announces(1)
		require.NoError(t, c.Edit(ctx, testWorkspace, "campaign", domain.BroadcastEdit{List: &offers}))
		require.Len(t, c.feeds.calls, 1)
		assert.Equal(t, domain.GlobalFeedList{ID: "offers", Name: "The list offers"}, c.feeds.calls[0].List)
		assert.Equal(t, domain.MapOfAny{"offer": "ten"}, c.settings.DataFeed.GlobalFeedData)
	})
	t.Run("the name changes", func(t *testing.T) {
		c := answered(t, true)
		name := "Another name"
		c.announces(1)
		require.NoError(t, c.Edit(ctx, testWorkspace, "campaign", domain.BroadcastEdit{Name: &name}))
		assert.Empty(t, c.feeds.calls, "those who already received it saw this answer")
		assert.Equal(t, domain.MapOfAny{"offer": "five"}, c.settings.DataFeed.GlobalFeedData)
	})
	t.Run("the list was changed meanwhile", func(t *testing.T) {
		c := newControlled(t, one(), domain.BroadcastStatusDraft)
		c.settings.DataFeed = globalFeed("https://feed.example.com")
		c.feeds.during = func() { c.settings.Audience.List = "offers" }
		c.announces(1)
		require.NoError(t, c.Schedule(ctx, testWorkspace, "campaign", time.Time{}))
		require.Len(t, c.feeds.calls, 2)
		assert.Equal(t, "offers", c.feeds.calls[1].List.ID)
	})
	t.Run("the feed was changed meanwhile", func(t *testing.T) {
		c := newControlled(t, one(), domain.BroadcastStatusDraft)
		c.settings.DataFeed = globalFeed("https://feed.example.com")
		c.feeds.during = func() {
			if len(c.feeds.calls) == 1 {
				c.settings.DataFeed = globalFeed("https://other.example.com")
			}
		}
		c.announces(1)
		require.NoError(t, c.Schedule(ctx, testWorkspace, "campaign", time.Time{}))
		assert.Len(t, c.feeds.calls, 2, "the other feed is read")
		assert.Equal(t, "https://other.example.com", c.settings.DataFeed.GlobalFeed.URL)
	})
	t.Run("the feed is changed each time", func(t *testing.T) {
		c := newControlled(t, one(), domain.BroadcastStatusDraft)
		c.settings.DataFeed = globalFeed("https://feed.example.com")
		c.feeds.during = func() { c.settings.DataFeed = globalFeed(c.settings.DataFeed.GlobalFeed.URL + "/more") }
		require.ErrorIs(t, c.Schedule(ctx, testWorkspace, "campaign", time.Time{}), errBroadcastChanged)
		assert.Len(t, c.feeds.calls, changeTries)
	})
	t.Run("it was sent meanwhile", func(t *testing.T) {
		c := newControlled(t, one(), domain.BroadcastStatusScheduled)
		c.settings.DataFeed = globalFeed("https://feed.example.com")
		c.feeds.during = func() { c.standing.Status = domain.BroadcastStatusSending }
		requireActionRefused(t, c.Schedule(ctx, testWorkspace, "campaign", time.Time{}), domain.BroadcastRefusalStatus)
	})
}

// Requirements: SEND-075.
func TestEditOfABroadcastThatStartedChangesItsContentOnly(t *testing.T) {
	ctx := context.Background()
	no, name, mode, offers := false, "New name", domain.BroadcastTrackingModeNoTracking, "offers"
	letter := func(template, sender string) *domain.BroadcastTestSettings {
		return &domain.BroadcastTestSettings{Variations: []domain.BroadcastVariation{{VariationName: "A", TemplateID: template, SenderID: sender}}}
	}
	twice := letter("letter", "sender-first")
	twice.Variations = append(twice.Variations, domain.BroadcastVariation{TemplateID: "other"})
	tested := letter("letter", "sender-first")
	tested.SamplePercentage = 10
	for label, tt := range map[string]struct {
		edit   domain.BroadcastEdit
		frozen bool
	}{
		"nothing":    {domain.BroadcastEdit{}, false},
		"name":       {domain.BroadcastEdit{Name: &name}, false},
		"template":   {domain.BroadcastEdit{Test: letter("other", "sender-first")}, false},
		"sender":     {domain.BroadcastEdit{Test: letter("letter", "")}, false},
		"feed":       {domain.BroadcastEdit{DataFeed: &domain.DataFeedSettings{}}, false},
		"metadata":   {domain.BroadcastEdit{Metadata: domain.MapOfAny{"team": "sales"}}, false},
		"commercial": {domain.BroadcastEdit{Commercial: &no}, true},
		"list":       {domain.BroadcastEdit{List: &offers}, true},
		"segments":   {domain.BroadcastEdit{Segments: &[]string{"big"}}, true},
		"variations": {domain.BroadcastEdit{Test: twice}, true},
		"test":       {domain.BroadcastEdit{Test: tested}, true},
		"tracking":   {domain.BroadcastEdit{TrackingMode: &mode}, true},
		"UTM":        {domain.BroadcastEdit{UTM: &domain.UTMParameters{Source: "other"}}, true},
	} {
		t.Run(label, func(t *testing.T) {
			for _, status := range []domain.BroadcastStatus{domain.BroadcastStatusPaused, domain.BroadcastStatusFailed} {
				c := newControlled(t, one(), status)
				c.standing.Copied = true
				if tt.frozen {
					requireActionRefused(t, c.Edit(ctx, testWorkspace, "campaign", tt.edit), domain.BroadcastRefusalFrozen)
					assert.Zero(t, c.written)
					continue
				}
				c.announces(1)
				require.NoError(t, c.Edit(ctx, testWorkspace, "campaign", tt.edit))
			}
			before := newControlled(t, one(), domain.BroadcastStatusPaused)
			before.announces(1)
			require.NoError(t, before.Edit(ctx, testWorkspace, "campaign", tt.edit), "everything can change before the copy")
		})
	}
}

func TestEditOfOneSettingKeepsTheOthers(t *testing.T) {
	ctx := context.Background()
	c := newControlled(t, one(), domain.BroadcastStatusDraft)
	c.settings.Audience.Segments, c.settings.Metadata = []string{"big"}, domain.MapOfAny{"team": "sales"}
	c.settings.DataFeed = &domain.DataFeedSettings{RecipientFeed: &domain.RecipientFeedSettings{Enabled: true, URL: "https://feed.example.com/one"}}
	c.announces(3)

	offers, everyone := "offers", false
	require.NoError(t, c.Edit(ctx, testWorkspace, "campaign", domain.BroadcastEdit{List: &offers}))
	assert.Equal(t, domain.AudienceSettings{List: "offers", Segments: []string{"big"}}, c.settings.Audience)
	assert.Equal(t, domain.MapOfAny{"team": "sales"}, c.settings.Metadata)

	require.NoError(t, c.Edit(ctx, testWorkspace, "campaign", domain.BroadcastEdit{Commercial: &everyone, Segments: &[]string{}}))
	assert.Equal(t, domain.AudienceSettings{List: "offers", Segments: []string{}}, c.settings.Audience, "whom it leaves out follows whether it is commercial")

	require.NoError(t, c.Edit(ctx, testWorkspace, "campaign", domain.BroadcastEdit{DataFeed: globalFeed("https://feed.example.com")}))
	require.NotNil(t, c.settings.DataFeed.RecipientFeed)
	assert.Equal(t, "https://feed.example.com/one", c.settings.DataFeed.RecipientFeed.URL)
	assert.Equal(t, "https://feed.example.com", c.settings.DataFeed.GlobalFeed.URL)
}

// The feed a member may send back unchanged is the one stored when the edit is written, not the one read before.
func TestEditAsksWhoMayMakeTheChangeAgainUnderTheLock(t *testing.T) {
	refused := errors.New("not for this member")
	feed := func(url string) *domain.DataFeedSettings {
		return &domain.DataFeedSettings{RecipientFeed: &domain.RecipientFeedSettings{Enabled: true, URL: url}}
	}
	edit := domain.BroadcastEdit{DataFeed: feed("https://example.com/a"), Allow: func(before, after domain.BroadcastSettings) error {
		if before.DataFeed.RecipientFeed.URL != after.DataFeed.RecipientFeed.URL {
			return refused
		}
		return nil
	}}

	c := newControlled(t, one(), domain.BroadcastStatusDraft)
	c.settings.DataFeed = feed("https://example.com/b")
	require.ErrorIs(t, c.Edit(context.Background(), testWorkspace, "campaign", edit), refused)

	c = newControlled(t, one(), domain.BroadcastStatusDraft)
	c.settings.DataFeed = feed("https://example.com/a")
	store := &rewindingStore{MockBroadcastControlStore: c.store, rewind: func() { c.settings.DataFeed = feed("https://example.com/b") }}
	c.BroadcastControl.store = store
	require.ErrorIs(t, c.Edit(context.Background(), testWorkspace, "campaign", edit), refused)
	require.Equal(t, 1, store.reads)
	require.Equal(t, "https://example.com/b", c.settings.DataFeed.RecipientFeed.URL)
}

func TestEditKeepsTheWinningVariation(t *testing.T) {
	c := newControlled(t, one(), domain.BroadcastStatusPaused)
	c.standing.Copied = true
	c.settings.Test = domain.BroadcastTestSettings{Enabled: true, SamplePercentage: 50, Variations: []domain.BroadcastVariation{{TemplateID: "letter"}, {TemplateID: "other"}}}
	c.settings.Winner = "other"
	test := c.settings.Test
	test.Variations = []domain.BroadcastVariation{{TemplateID: "letter"}, {TemplateID: "fixed"}}
	c.announces(1)
	require.NoError(t, c.Edit(context.Background(), testWorkspace, "campaign", domain.BroadcastEdit{Test: &test}))
	assert.Equal(t, "fixed", c.settings.Winner)
}

// A broadcast scheduled without the engine is refused what a schedule is, but not the absence of an
// integration: it waits for one.
//
// Requirements: SEND-109.
func TestCheckScheduled(t *testing.T) {
	templates := fakeTemplates{
		"letter": {ID: "letter", Email: &domain.EmailTemplate{}},
		"orphan": {ID: "orphan", Email: &domain.EmailTemplate{SenderID: "gone"}},
	}
	for name, test := range map[string]struct {
		workspace *domain.Workspace
		variation domain.BroadcastVariation
		list      string
		refused   bool
	}{
		"ready":                                  {one(), domain.BroadcastVariation{TemplateID: "letter"}, "news", false},
		"a template that is gone":                {one(), domain.BroadcastVariation{TemplateID: "missing"}, "news", false},
		"a sender that is gone":                  {one(), domain.BroadcastVariation{TemplateID: "letter", SenderID: "gone"}, "news", true},
		"a template whose sender is gone":        {one(), domain.BroadcastVariation{TemplateID: "orphan"}, "news", true},
		"commercial, without a list":             {one(), domain.BroadcastVariation{TemplateID: "letter"}, "", true},
		"no integration":                         {workspaceWith(), domain.BroadcastVariation{TemplateID: "orphan", SenderID: "gone"}, "news", false},
		"no integration, commercial, not a list": {workspaceWith(), domain.BroadcastVariation{TemplateID: "letter"}, "", true},
	} {
		t.Run(name, func(t *testing.T) {
			settings := domain.BroadcastSettings{Commercial: true}
			settings.Audience.List = test.list
			settings.Test.Variations = []domain.BroadcastVariation{test.variation}
			err := CheckScheduled(context.Background(), test.workspace, settings, templates)
			assert.Equal(t, test.refused, err != nil, "%v", err)
			assert.Equal(t, test.variation, settings.Test.Variations[0], "the settings stay as they are")
		})
	}
}
