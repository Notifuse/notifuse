package domain

import (
	"fmt"
	"reflect"

	"github.com/Notifuse/notifuse/pkg/notifuse_mjml"
)

// BroadcastEdit holds the settings to change. A nil one stays as it is.
type BroadcastEdit struct {
	Name       *string
	Commercial *bool
	List       *string
	Segments   *[]string
	Test       *BroadcastTestSettings
	UTM        *UTMParameters
	// DataFeed changes the feeds it has, and leaves the others.
	DataFeed     *DataFeedSettings
	TrackingMode *string
	Metadata     MapOfAny
	// Allow refuses a change to who may not make it. It reads the settings the change replaces, under the
	// lock that writes them. nil allows every change.
	Allow func(before, after BroadcastSettings) error
}

// reads reports whether a global feed is asked for its data.
func (s *GlobalFeedSettings) reads() bool { return s != nil && s.Enabled }

// Apply returns the settings with the change.
func (e BroadcastEdit) Apply(settings BroadcastSettings) BroadcastSettings {
	list := settings.Audience.List
	if e.Name != nil {
		settings.Name = *e.Name
	}
	if e.Commercial != nil {
		settings.Commercial = *e.Commercial
	}
	if e.List != nil {
		settings.Audience.List = *e.List
	}
	if e.Segments != nil {
		settings.Audience.Segments = *e.Segments
	}
	if e.Metadata != nil {
		settings.Metadata = e.Metadata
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
		// What the global feed answered is not a setting: it stays as long as the feed does. A feed that is
		// off is never read: the caller gives its data, once.
		feed := *e.DataFeed
		if feed.GlobalFeed.reads() || settings.DataFeed != nil {
			feed.GlobalFeedData, feed.GlobalFeedFetchedAt = nil, nil
		}
		if before := settings.DataFeed; before != nil {
			if feed.GlobalFeed == nil {
				feed.GlobalFeed = before.GlobalFeed
			}
			if feed.RecipientFeed == nil {
				feed.RecipientFeed = before.RecipientFeed
			}
			if reflect.DeepEqual(before.GlobalFeed, feed.GlobalFeed) || !before.GlobalFeed.reads() && !feed.GlobalFeed.reads() {
				feed.GlobalFeedData, feed.GlobalFeedFetchedAt = before.GlobalFeedData, before.GlobalFeedFetchedAt
			}
		}
		settings.DataFeed = &feed
	}
	if e.TrackingMode != nil {
		settings.TrackingMode = *e.TrackingMode
	}
	if settings.DataFeed != nil && settings.DataFeed.GlobalFeed.reads() && settings.Audience.List != list { // it was asked about another list
		feed := *settings.DataFeed
		feed.GlobalFeedData, feed.GlobalFeedFetchedAt = nil, nil
		settings.DataFeed = &feed
	}
	return settings
}

// Validate refuses settings that a broadcast cannot have.
func (s BroadcastSettings) Validate() error {
	if s.Name == "" {
		return fmt.Errorf("name is required")
	}

	if len(s.Name) > 255 {
		return fmt.Errorf("name must be less than 255 characters")
	}

	mode := canonicalBroadcastTrackingMode(s.TrackingMode)
	switch mode {
	case "", BroadcastTrackingModeNoTracking:
	default:
		return fmt.Errorf("invalid tracking_mode %q: must be %q or %q", mode, notifuse_mjml.TrackingModeInherit, BroadcastTrackingModeNoTracking)
	}
	if mode == BroadcastTrackingModeNoTracking && s.Test.Enabled && s.Test.AutoSendWinner {
		return fmt.Errorf("tracking_mode %q cannot be used with an automatically selected A/B test winner: the winner is chosen on opens or clicks", BroadcastTrackingModeNoTracking)
	}

	// Validate test settings if enabled
	if s.Test.Enabled {
		if s.Test.SamplePercentage <= 0 || s.Test.SamplePercentage > 100 {
			return fmt.Errorf("test sample percentage must be between 1 and 100")
		}

		if len(s.Test.Variations) < 2 {
			return fmt.Errorf("at least 2 variations are required for A/B testing")
		}

		if len(s.Test.Variations) > 8 {
			return fmt.Errorf("maximum 8 variations are allowed for A/B testing")
		}

		if s.Test.TestDurationHours < 0 {
			return fmt.Errorf("test duration cannot be negative")
		}

		if s.Test.TestDurationHours > MaxABTestHours {
			return fmt.Errorf("test duration cannot exceed %d hours", MaxABTestHours)
		}

		if s.Test.AutoSendWinner {
			if s.Test.TestDurationHours <= 0 {
				return fmt.Errorf("test duration must be greater than 0 hours when auto winner is enabled")
			}

			// Validate that winner metric is set
			if s.Test.AutoSendWinnerMetric == "" {
				return fmt.Errorf("auto send winner metric must be specified when auto winner is enabled")
			}

			switch s.Test.AutoSendWinnerMetric {
			case TestWinnerMetricOpenRate, TestWinnerMetricClickRate:
				// Valid metric
			default:
				return fmt.Errorf("invalid test winner metric: %s", s.Test.AutoSendWinnerMetric)
			}
		}

		// Validate variations
		for i, variation := range s.Test.Variations {
			if variation.TemplateID == "" {
				return fmt.Errorf("template_id is required for variation %d", i+1)
			}
		}
	}

	// A variation's sender is looked up by its template, so one template cannot be sent
	// from two senders.
	senderByTemplate := make(map[string]string, len(s.Test.Variations))
	for _, variation := range s.Test.Variations {
		if previous, seen := senderByTemplate[variation.TemplateID]; seen && previous != variation.SenderID {
			return fmt.Errorf("template %s is used by two variations with different senders", variation.TemplateID)
		}
		senderByTemplate[variation.TemplateID] = variation.SenderID
	}

	// Validate audience settings
	if s.Audience.List == "" {
		return fmt.Errorf("list is required")
	}

	// Validate data feed settings if present
	if s.DataFeed != nil {
		if err := s.DataFeed.Validate(); err != nil {
			return err
		}
	}

	return nil
}
