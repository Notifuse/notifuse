package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/service/broadcast"
	"github.com/Notifuse/notifuse/internal/service/sending"
)

// broadcastContentTTL is how long a server keeps what the emails of a broadcast are built from.
const broadcastContentTTL = 10 * time.Second

// BroadcastTemplateVersions reads the version of the template of each variation of a broadcast, in their
// order, as its departure or its last resume fixed it.
type BroadcastTemplateVersions interface {
	BroadcastTemplateVersions(ctx context.Context, workspaceID, broadcastID string) ([]int64, error)
}

// broadcastEmailBuilder builds the emails of the broadcasts. Their requests hold nothing of the content: it
// is read when they leave, so that a correction made during a pause applies to all those left.
type broadcastEmailBuilder struct {
	broadcasts  domain.BroadcastRepository
	versions    BroadcastTemplateVersions
	templates   domain.TemplateRepository
	lists       domain.ListRepository
	renderer    *broadcast.EmailRenderer
	apiEndpoint string
	ttl         time.Duration

	mu       sync.Mutex
	contents map[contentKey]*cachedContent
}

// contentKey is a variation of a broadcast between two resumes. Its content cannot change meanwhile.
type contentKey struct {
	workspaceID, broadcastID string
	resumeSeq, variation     int
}

// broadcastContent is what the emails of a variation share.
type broadcastContent struct {
	broadcast *domain.Broadcast
	template  *domain.Template
	listName  string
}

// cachedContent is a content read at most once at a time: the emails that need it meanwhile wait for the
// one that reads it.
type cachedContent struct {
	reading chan struct{} // holds one value while the content is read
	content *broadcastContent
	until   time.Time
}

func newBroadcastEmailBuilder(broadcasts domain.BroadcastRepository, versions BroadcastTemplateVersions, templates domain.TemplateRepository, lists domain.ListRepository, renderer *broadcast.EmailRenderer, apiEndpoint string) *broadcastEmailBuilder {
	return &broadcastEmailBuilder{
		broadcasts: broadcasts, versions: versions, templates: templates, lists: lists, renderer: renderer, apiEndpoint: apiEndpoint,
		ttl: broadcastContentTTL, contents: map[contentKey]*cachedContent{},
	}
}

func (b *broadcastEmailBuilder) build(ctx context.Context, request sending.BuildRequest) (*sending.BuiltEmail, error) {
	email := *request.Broadcast
	content, err := b.content(ctx, contentKey{request.Workspace.ID, email.BroadcastID, email.ResumeSeq, email.Variation})
	if err != nil {
		return nil, err
	}
	rendered, err := b.renderer.Render(ctx, broadcast.EmailToRender{
		Workspace: request.Workspace, Endpoint: request.Workspace.Settings.ResolveEndpoint(b.apiEndpoint),
		Broadcast: content.broadcast, Template: content.template,
		Recipient: &domain.ContactWithList{Contact: request.Contact, ListID: email.ListID, ListName: content.listName},
		MessageID: request.MessageID, FeedTimeout: sending.RecipientFeedTimeout,
		Sender: func(templateSenderID string) (*domain.EmailSender, error) {
			return variationSender(request, content.broadcast.TestSettings.Variations[email.Variation-1].SenderID, templateSenderID)
		},
	})
	switch {
	case errors.Is(err, broadcast.ErrRecipientFeed):
		if ctx.Err() != nil {
			return nil, err // our time ran out, not the one of the feed
		}
		return nil, &domain.ErrBroadcastCannotBuild{Cause: domain.BroadcastPauseCauseDataFeedError, Err: err}
	case errors.Is(err, domain.ErrSenderNotFound):
		return nil, &domain.ErrBroadcastCannotBuild{Cause: domain.BroadcastPauseCauseSenderRemoved, Err: err}
	case err != nil:
		return nil, buildFailure(ctx, err)
	}

	options := domain.EmailOptions{ReplyTo: rendered.ReplyTo}
	if email.Commercial {
		options.ListUnsubscribeURL, _ = rendered.Data["oneclick_unsubscribe_url"].(string)
	}
	built := &sending.BuiltEmail{
		Request: domain.SendEmailProviderRequest{
			WorkspaceID:   request.Workspace.ID,
			IntegrationID: request.IntegrationID,
			MessageID:     request.MessageID,
			FromAddress:   rendered.Sender.Email,
			FromName:      rendered.Sender.Name,
			To:            request.Contact.Email,
			Subject:       rendered.Subject,
			Content:       rendered.HTML,
			TextContent:   rendered.Text,
			Provider:      request.Provider,
			EmailOptions:  options,
			DKIMSnapshot:  request.Workspace.DKIMSnapshot(),
		},
		SenderID:        rendered.Sender.ID,
		TemplateID:      content.template.ID,
		TemplateVersion: content.template.Version,
		MessageData: domain.MessageData{
			Data:     rendered.Data,
			Metadata: map[string]interface{}{domain.MessageMetadataRenderedLanguage: rendered.Language},
		},
	}
	built.OpensTracked, built.ClicksTracked = rendered.Tracking.TrackedFlags()
	return built, nil
}

// variationSender returns the sender of a variation. Its ID, or the one of the template, names a sender of
// the first integration of the chain: in another one, the address of that sender decides. One that was
// removed is never replaced by the default sender.
func variationSender(request sending.BuildRequest, variationSenderID, templateSenderID string) (*domain.EmailSender, error) {
	chosen := variationSenderID
	if chosen == "" {
		chosen = templateSenderID
	}
	resolve := func(provider *domain.EmailProvider) (*domain.EmailSender, error) {
		sender, err := provider.ResolveSender(chosen, "")
		if err != nil && !errors.Is(err, domain.ErrSenderNotFound) {
			return nil, fmt.Errorf("%w: %w", domain.ErrSenderNotFound, err)
		}
		return sender, err
	}
	chain := request.Workspace.SendChain(domain.SendRoleMarketing)
	if !request.SenderByAddress || len(chain) == 0 || chain[0].ID == request.IntegrationID {
		return resolve(request.Provider)
	}
	sender, err := resolve(&chain[0].EmailProvider)
	if err != nil {
		return nil, err
	}
	for i := range request.Provider.Senders {
		if strings.EqualFold(request.Provider.Senders[i].Email, sender.Email) {
			return &request.Provider.Senders[i], nil
		}
	}
	return nil, fmt.Errorf("%w: %s", domain.ErrSenderNotFound, sender.Email)
}

// content returns what the emails of a variation share, from the cache when it is recent.
func (b *broadcastEmailBuilder) content(ctx context.Context, key contentKey) (*broadcastContent, error) {
	b.mu.Lock()
	cached := b.contents[key]
	if cached == nil {
		for other, old := range b.contents {
			if len(old.reading) == 0 && !time.Now().Before(old.until) {
				delete(b.contents, other)
			}
		}
		cached = &cachedContent{reading: make(chan struct{}, 1)}
		b.contents[key] = cached
	}
	b.mu.Unlock()

	select {
	case cached.reading <- struct{}{}:
	case <-ctx.Done():
		return nil, fmt.Errorf("failed to wait for the content of the broadcast: %w", ctx.Err())
	}
	defer func() { <-cached.reading }()
	b.mu.Lock()
	content, fresh := cached.content, time.Now().Before(cached.until)
	b.mu.Unlock()
	if fresh {
		return content, nil
	}
	content, lasting, err := b.read(ctx, key)
	if err != nil {
		return nil, err
	}
	if lasting {
		b.mu.Lock()
		cached.content, cached.until = content, time.Now().Add(b.ttl)
		b.mu.Unlock()
	}
	return content, nil
}

// read reads the content of a variation. lasting is false when something is missing: the next email looks
// for it again.
func (b *broadcastEmailBuilder) read(ctx context.Context, key contentKey) (content *broadcastContent, lasting bool, err error) {
	found, err := b.broadcasts.GetBroadcast(ctx, key.workspaceID, key.broadcastID)
	if err != nil {
		return nil, false, fmt.Errorf("failed to get broadcast: %w", err)
	}
	if key.variation < 1 || key.variation > len(found.TestSettings.Variations) {
		return nil, false, &domain.SendBuildError{Cause: domain.NotSentCauseBuildError, Err: fmt.Errorf("the broadcast has no variation %d", key.variation)}
	}
	versions, err := b.versions.BroadcastTemplateVersions(ctx, key.workspaceID, key.broadcastID)
	if err != nil {
		return nil, false, fmt.Errorf("failed to get the versions of the templates: %w", err)
	}
	version := int64(0)
	if key.variation <= len(versions) {
		version = versions[key.variation-1]
	}

	templateID := found.TestSettings.Variations[key.variation-1].TemplateID
	if version < 1 { // there was no template when the broadcast left: the last one would be asked for
		return nil, false, &domain.ErrBroadcastCannotBuild{Cause: domain.BroadcastPauseCauseTemplateDeleted, Err: fmt.Errorf("the template %s did not exist", templateID)}
	}
	template, err := b.templates.GetTemplateByID(ctx, key.workspaceID, templateID, version)
	var noTemplate *domain.ErrTemplateNotFound
	if err != nil && !errors.As(err, &noTemplate) {
		return nil, false, fmt.Errorf("failed to get template: %w", err)
	}
	if err != nil || template.DeletedAt != nil {
		return nil, false, &domain.ErrBroadcastCannotBuild{Cause: domain.BroadcastPauseCauseTemplateDeleted, Err: fmt.Errorf("the template %s was deleted", templateID)}
	}

	content, lasting = &broadcastContent{broadcast: found, template: template}, true
	if found.Audience.List != "" {
		list, err := b.lists.GetListByID(ctx, key.workspaceID, found.Audience.List)
		var noList *domain.ErrListNotFound
		switch {
		case errors.As(err, &noList):
			lasting = false // the last check says what becomes of the email
		case err != nil:
			return nil, false, fmt.Errorf("failed to get list: %w", err)
		default:
			content.listName = list.Name
		}
	}
	return content, lasting, nil
}
