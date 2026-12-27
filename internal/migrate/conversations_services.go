package migrate

import (
	"context"
	"errors"
	"fmt"

	twconv "github.com/twilio/twilio-go/rest/conversations/v1"
	voiceml "github.com/voicetel/voiceml-go-sdk"
)

// convServiceSource is the slice of twilio-go used to read what each
// Conversation Service holds.
type convServiceSource interface {
	conversationsSource
	ListServiceRole(serviceSid string, params *twconv.ListServiceRoleParams) ([]twconv.ConversationsV1ServiceRole, error)
	ListServiceUser(serviceSid string, params *twconv.ListServiceUserParams) ([]twconv.ConversationsV1ServiceUser, error)
	ListServiceConversation(serviceSid string, params *twconv.ListServiceConversationParams) ([]twconv.ConversationsV1ServiceConversation, error)
	ListServiceConversationParticipant(serviceSid, conversationSid string, params *twconv.ListServiceConversationParticipantParams) ([]twconv.ConversationsV1ServiceConversationParticipant, error)
	ListServiceConversationMessage(serviceSid, conversationSid string, params *twconv.ListServiceConversationMessageParams) ([]twconv.ConversationsV1ServiceConversationMessage, error)
	ListServiceConversationScopedWebhook(serviceSid, conversationSid string, params *twconv.ListServiceConversationScopedWebhookParams) ([]twconv.ConversationsV1ServiceConversationScopedWebhook, error)
	FetchServiceConfiguration(serviceSid string) (*twconv.ConversationsV1ServiceConfiguration, error)
	FetchServiceNotification(serviceSid string) (*twconv.ConversationsV1ServiceNotification, error)
	FetchServiceWebhookConfiguration(serviceSid string) (*twconv.ConversationsV1ServiceWebhookConfiguration, error)
}

// convServiceDest is the slice of voiceml-go-sdk used to read and write what
// each Conversation Service holds.
type convServiceDest interface {
	conversationsDest
	ListServiceRoles(ctx context.Context, serviceSid string, params voiceml.V1PageParams) (*voiceml.ConversationsV1ServiceRoleList, error)
	CreateServiceRole(ctx context.Context, serviceSid string, params voiceml.CreateServiceRoleRequest) (*voiceml.ConversationsV1ServiceRole, error)
	ListServiceUsers(ctx context.Context, serviceSid string, params voiceml.V1PageParams) (*voiceml.ConversationsV1ServiceUserList, error)
	CreateServiceUser(ctx context.Context, serviceSid string, params voiceml.CreateServiceUserRequest) (*voiceml.ConversationsV1ServiceUser, error)
	ListServiceConversations(ctx context.Context, serviceSid string, params voiceml.V1PageParams) (*voiceml.ConversationsV1ServiceConversationList, error)
	CreateServiceConversation(ctx context.Context, serviceSid string, params voiceml.CreateServiceConversationRequest) (*voiceml.ConversationsV1ServiceConversation, error)
	UpdateServiceConversation(ctx context.Context, serviceSid, conversationSid string, params voiceml.UpdateServiceConversationRequest) (*voiceml.ConversationsV1ServiceConversation, error)
	ListServiceParticipants(ctx context.Context, serviceSid, conversationSid string, params voiceml.V1PageParams) (*voiceml.ConversationsV1ServiceConversationParticipantList, error)
	CreateServiceParticipant(ctx context.Context, serviceSid, conversationSid string, params voiceml.CreateServiceParticipantRequest) (*voiceml.ConversationsV1ServiceConversationParticipant, error)
	ListServiceMessages(ctx context.Context, serviceSid, conversationSid string, params voiceml.V1PageParams) (*voiceml.ConversationsV1ServiceConversationMessageList, error)
	CreateServiceMessage(ctx context.Context, serviceSid, conversationSid string, params voiceml.CreateServiceMessageRequest) (*voiceml.ConversationsV1ServiceConversationMessage, error)
	ListServiceScopedWebhooks(ctx context.Context, serviceSid, conversationSid string, params voiceml.V1PageParams) (*voiceml.ConversationsV1ServiceConversationScopedWebhookList, error)
	CreateServiceScopedWebhook(ctx context.Context, serviceSid, conversationSid string, params voiceml.CreateServiceScopedWebhookRequest) (*voiceml.ConversationsV1ServiceConversationScopedWebhook, error)
	UpdateServiceConfiguration(ctx context.Context, serviceSid string, params voiceml.UpdateServiceConfigurationRequest) (*voiceml.ConversationsV1ServiceConfiguration, error)
	UpdateServiceNotification(ctx context.Context, serviceSid string, params voiceml.UpdateServiceNotificationRequest) (*voiceml.ConversationsV1ServiceNotification, error)
	UpdateServiceWebhookConfiguration(ctx context.Context, serviceSid string, params voiceml.UpdateServiceWebhookConfigurationRequest) (*voiceml.ConversationsV1ServiceWebhookConfiguration, error)
}

// ConversationServices migrates what each Conversation Service holds: Roles,
// Users, Conversations with their Participants, Messages and scoped Webhooks,
// and the Service's Configuration, Notification settings and Webhooks. The
// Services themselves are created by Conversations, which must run first; they
// are matched by friendly name.
//
// Everything follows the rules of Conversations, through the same code. In
// particular, messages are never replayed into a conversation with participants
// on SMS or another channel.
//
// Conversations already migrates the content of the account's default Service,
// so only that Service's Roles and settings are handled here.
//
// Bindings are not migrated. They are the push registrations of people's
// devices, which appear when an app registers; neither API can create one.
type ConversationServices struct{}

// Name implements Migrator.
func (ConversationServices) Name() string { return "conversation-services" }

// Migrate implements Migrator.
func (ConversationServices) Migrate(ctx context.Context, c *Clients, opts Options) (Result, error) {
	return migrateConversationServices(ctx, c.TwilioConversations, c.VoiceML.ConversationsV1, convClients{
		msgSrc: c.TwilioMessaging, msgDst: c.VoiceML.MessagingV1.Services, pager: c.VoiceML,
	}, opts)
}

// migrateConversationServices takes the Conversations APIs apart from c, which
// brings the rest.
func migrateConversationServices(ctx context.Context, src convServiceSource, dst convServiceDest, c convClients, opts Options) (Result, error) {
	c.src, c.dst = src, dst
	base := &convRun{convClients: c, opts: opts, res: Result{Resource: "conversation-services"}}
	if err := base.bridgeMessagingServices(ctx); err != nil {
		return base.res, err
	}
	services, err := src.ListService(&twconv.ListServiceParams{})
	if err != nil {
		return base.res, fmt.Errorf("list Twilio conversation services: %w", err)
	}
	account, err := src.FetchConfiguration()
	if err != nil {
		return base.res, fmt.Errorf("fetch Twilio configuration: %w", err)
	}
	// A dry run of the Services step matches them without creating any.
	match := &convRun{convClients: c, opts: Options{DryRun: true}}
	if err := match.migrateServices(ctx); err != nil {
		return base.res, err
	}

	for _, s := range services {
		sid, ok := match.services[deref(s.Sid)]
		if !ok || (sid == "" && !opts.DryRun) {
			base.add("service "+deref(s.FriendlyName), StatusFailed, "no single service of this name on VoiceML; migrate conversations first, and check that the name is not shared")
			continue
		}
		run := &convServiceRun{
			convRun: convRun{
				convClients: convClients{
					src:   serviceSource{conversationsSource: src, api: src, sid: deref(s.Sid)},
					dst:   serviceDest{conversationsDest: dst, api: dst, sid: sid},
					pager: c.pager,
				},
				opts:      opts,
				messaging: base.messaging,
			},
			src: src, dst: dst, twilioSID: deref(s.Sid), newSID: sid,
			isDefault: deref(s.Sid) == deref(account.DefaultChatServiceSid),
		}
		err := run.migrate(ctx)
		for _, it := range run.res.Items {
			it.ID = "[" + deref(s.FriendlyName) + "] " + it.ID
			base.res.Items = append(base.res.Items, it)
		}
		if err != nil {
			return base.res, fmt.Errorf("conversation service %s: %w", deref(s.FriendlyName), err)
		}
	}
	return base.res, nil
}

// convServiceRun migrates one Service: the embedded run sees the Service as if
// it were the default one, and src and dst reach its settings.
type convServiceRun struct {
	convRun
	src       convServiceSource
	dst       convServiceDest
	twilioSID string
	newSID    string // "" when a dry run only plans the Service
	isDefault bool
}

func (r *convServiceRun) migrate(ctx context.Context) error {
	steps := []func(context.Context) error{
		r.migrateRoles,
		// Before the rest: it names the roles of those created without one.
		r.migrateServiceConfiguration,
	}
	if !r.isDefault {
		steps = append(steps, r.migrateUsers, r.migrateConversations)
	}
	steps = append(steps, r.migrateNotification, r.migrateWebhookConfiguration)

	for _, step := range steps {
		if err := step(ctx); err != nil {
			return err
		}
	}
	return nil
}

// apply records the update of a setting that every Service has, so that each
// run applies Twilio's current values again.
func (r *convServiceRun) apply(id string, update func() error) {
	if r.opts.DryRun {
		r.add(id, StatusPlanned, "")
		return
	}
	r.created(id, update())
}

func (r *convServiceRun) migrateServiceConfiguration(ctx context.Context) error {
	cfg, err := r.src.FetchServiceConfiguration(r.twilioSID)
	if err != nil {
		return fmt.Errorf("fetch Twilio service configuration: %w", err)
	}
	user, userErr := reference(r.roles, "default chat service role", deref(cfg.DefaultChatServiceRoleSid))
	creator, creatorErr := reference(r.roles, "default conversation creator role", deref(cfg.DefaultConversationCreatorRoleSid))
	member, memberErr := reference(r.roles, "default conversation role", deref(cfg.DefaultConversationRoleSid))
	if err := errors.Join(userErr, creatorErr, memberErr); err != nil {
		r.add("configuration", StatusFailed, err.Error())
		return nil
	}

	r.apply("configuration", func() error {
		_, err := r.dst.UpdateServiceConfiguration(ctx, r.newSID, voiceml.UpdateServiceConfigurationRequest{
			DefaultChatServiceRoleSid:         user,
			DefaultConversationCreatorRoleSid: creator,
			DefaultConversationRoleSid:        member,
			ReachabilityEnabled:               cfg.ReachabilityEnabled,
		})
		return err
	})
	return nil
}

func (r *convServiceRun) migrateNotification(ctx context.Context) error {
	n, err := r.src.FetchServiceNotification(r.twilioSID)
	if err != nil {
		return fmt.Errorf("fetch Twilio service notification: %w", err)
	}
	message, added, removed := object(n.NewMessage), object(n.AddedToConversation), object(n.RemovedFromConversation)
	media, _ := message["with_media"].(map[string]any)

	r.apply("notification", func() error {
		_, err := r.dst.UpdateServiceNotification(ctx, r.newSID, voiceml.UpdateServiceNotificationRequest{
			LogEnabled:                      n.LogEnabled,
			NewMessageEnabled:               boolField(message, "enabled"),
			NewMessageTemplate:              textField(message, "template"),
			NewMessageSound:                 textField(message, "sound"),
			NewMessageBadgeCountEnabled:     boolField(message, "badge_count_enabled"),
			NewMessageWithMediaEnabled:      boolField(media, "enabled"),
			NewMessageWithMediaTemplate:     textField(media, "template"),
			AddedToConversationEnabled:      boolField(added, "enabled"),
			AddedToConversationTemplate:     textField(added, "template"),
			AddedToConversationSound:        textField(added, "sound"),
			RemovedFromConversationEnabled:  boolField(removed, "enabled"),
			RemovedFromConversationTemplate: textField(removed, "template"),
			RemovedFromConversationSound:    textField(removed, "sound"),
		})
		return err
	})
	return nil
}

func (r *convServiceRun) migrateWebhookConfiguration(ctx context.Context) error {
	w, err := r.src.FetchServiceWebhookConfiguration(r.twilioSID)
	if err != nil {
		return fmt.Errorf("fetch Twilio service webhook configuration: %w", err)
	}
	params := voiceml.UpdateServiceWebhookConfigurationRequest{
		PreWebhookURL:  nonEmpty(w.PreWebhookUrl),
		PostWebhookURL: nonEmpty(w.PostWebhookUrl),
		Method:         nonEmpty(w.Method),
	}
	if w.Filters != nil {
		params.Filters = *w.Filters
	}

	r.apply("webhook-configuration", func() error {
		_, err := r.dst.UpdateServiceWebhookConfiguration(ctx, r.newSID, params)
		return err
	})
	return nil
}

// boolField and textField read an untyped JSON object; nil when the field is
// missing, of another type, or an empty text.
func boolField(m map[string]any, field string) *bool {
	if v, ok := m[field].(bool); ok {
		return &v
	}
	return nil
}

func textField(m map[string]any, field string) *string {
	v, _ := m[field].(string)
	return nonEmpty(&v)
}

// serviceSource shows one Twilio Service's content through the calls that read
// the default Service's. It carries over the fields that convRun reads.
type serviceSource struct {
	conversationsSource
	api convServiceSource
	sid string
}

// mapped converts each of a list call's items.
func mapped[From, To any](items []From, err error, convert func(From) To) ([]To, error) {
	if err != nil {
		return nil, err
	}
	out := make([]To, len(items))
	for i, it := range items {
		out[i] = convert(it)
	}
	return out, nil
}

func (s serviceSource) ListRole(*twconv.ListRoleParams) ([]twconv.ConversationsV1Role, error) {
	items, err := s.api.ListServiceRole(s.sid, &twconv.ListServiceRoleParams{})
	return mapped(items, err, func(r twconv.ConversationsV1ServiceRole) twconv.ConversationsV1Role {
		return twconv.ConversationsV1Role(r)
	})
}

func (s serviceSource) ListUser(*twconv.ListUserParams) ([]twconv.ConversationsV1User, error) {
	items, err := s.api.ListServiceUser(s.sid, &twconv.ListServiceUserParams{})
	return mapped(items, err, func(u twconv.ConversationsV1ServiceUser) twconv.ConversationsV1User {
		return twconv.ConversationsV1User(u)
	})
}

func (s serviceSource) ListConversation(*twconv.ListConversationParams) ([]twconv.ConversationsV1Conversation, error) {
	items, err := s.api.ListServiceConversation(s.sid, &twconv.ListServiceConversationParams{})
	return mapped(items, err, func(c twconv.ConversationsV1ServiceConversation) twconv.ConversationsV1Conversation {
		return twconv.ConversationsV1Conversation(c)
	})
}

func (s serviceSource) ListConversationParticipant(conversationSid string, _ *twconv.ListConversationParticipantParams) ([]twconv.ConversationsV1ConversationParticipant, error) {
	items, err := s.api.ListServiceConversationParticipant(s.sid, conversationSid, &twconv.ListServiceConversationParticipantParams{})
	return mapped(items, err, func(p twconv.ConversationsV1ServiceConversationParticipant) twconv.ConversationsV1ConversationParticipant {
		return twconv.ConversationsV1ConversationParticipant{
			Sid: p.Sid, Identity: p.Identity, Attributes: p.Attributes, MessagingBinding: p.MessagingBinding, RoleSid: p.RoleSid,
		}
	})
}

func (s serviceSource) ListConversationMessage(conversationSid string, _ *twconv.ListConversationMessageParams) ([]twconv.ConversationsV1ConversationMessage, error) {
	items, err := s.api.ListServiceConversationMessage(s.sid, conversationSid, &twconv.ListServiceConversationMessageParams{})
	return mapped(items, err, func(m twconv.ConversationsV1ServiceConversationMessage) twconv.ConversationsV1ConversationMessage {
		return twconv.ConversationsV1ConversationMessage{
			Sid: m.Sid, Index: m.Index, Author: m.Author, Body: m.Body, Media: m.Media, Attributes: m.Attributes,
		}
	})
}

func (s serviceSource) ListConversationScopedWebhook(conversationSid string, _ *twconv.ListConversationScopedWebhookParams) ([]twconv.ConversationsV1ConversationScopedWebhook, error) {
	items, err := s.api.ListServiceConversationScopedWebhook(s.sid, conversationSid, &twconv.ListServiceConversationScopedWebhookParams{})
	return mapped(items, err, func(w twconv.ConversationsV1ServiceConversationScopedWebhook) twconv.ConversationsV1ConversationScopedWebhook {
		return twconv.ConversationsV1ConversationScopedWebhook{Sid: w.Sid, Target: w.Target, Configuration: w.Configuration}
	})
}

// serviceDest is serviceSource's counterpart on VoiceML. A Service that a dry
// run only plans has no SID and holds nothing yet.
type serviceDest struct {
	conversationsDest
	api convServiceDest
	sid string
}

func (d serviceDest) ListRoles(ctx context.Context, params voiceml.V1PageParams) (*voiceml.ConversationsV1RoleList, error) {
	if d.sid == "" {
		return &voiceml.ConversationsV1RoleList{}, nil
	}
	l, err := d.api.ListServiceRoles(ctx, d.sid, params)
	if err != nil {
		return nil, err
	}
	out := &voiceml.ConversationsV1RoleList{Meta: l.Meta}
	for _, r := range l.Roles {
		out.Roles = append(out.Roles, voiceml.ConversationsV1Role(r))
	}
	return out, nil
}

func (d serviceDest) CreateRole(ctx context.Context, params voiceml.CreateRoleRequest) (*voiceml.ConversationsV1Role, error) {
	r, err := d.api.CreateServiceRole(ctx, d.sid, voiceml.CreateServiceRoleRequest(params))
	return (*voiceml.ConversationsV1Role)(r), err
}

func (d serviceDest) ListUsers(ctx context.Context, params voiceml.V1PageParams) (*voiceml.ConversationsV1UserList, error) {
	if d.sid == "" {
		return &voiceml.ConversationsV1UserList{}, nil
	}
	l, err := d.api.ListServiceUsers(ctx, d.sid, params)
	if err != nil {
		return nil, err
	}
	out := &voiceml.ConversationsV1UserList{Meta: l.Meta}
	for _, u := range l.Users {
		out.Users = append(out.Users, voiceml.ConversationsV1User(u))
	}
	return out, nil
}

func (d serviceDest) CreateUser(ctx context.Context, params voiceml.CreateUserRequest) (*voiceml.ConversationsV1User, error) {
	u, err := d.api.CreateServiceUser(ctx, d.sid, voiceml.CreateServiceUserRequest(params))
	return (*voiceml.ConversationsV1User)(u), err
}

func (d serviceDest) ListConversations(ctx context.Context, params voiceml.V1PageParams) (*voiceml.ConversationsV1ConversationList, error) {
	if d.sid == "" {
		return &voiceml.ConversationsV1ConversationList{}, nil
	}
	l, err := d.api.ListServiceConversations(ctx, d.sid, params)
	if err != nil {
		return nil, err
	}
	out := &voiceml.ConversationsV1ConversationList{Meta: l.Meta}
	for _, c := range l.Conversations {
		out.Conversations = append(out.Conversations, voiceml.ConversationsV1Conversation(c))
	}
	return out, nil
}

func (d serviceDest) CreateConversation(ctx context.Context, params voiceml.CreateConversationRequest) (*voiceml.ConversationsV1Conversation, error) {
	c, err := d.api.CreateServiceConversation(ctx, d.sid, voiceml.CreateServiceConversationRequest{
		FriendlyName: params.FriendlyName, UniqueName: params.UniqueName,
		MessagingServiceSid: params.MessagingServiceSid, Attributes: params.Attributes,
	})
	return (*voiceml.ConversationsV1Conversation)(c), err
}

func (d serviceDest) UpdateConversation(ctx context.Context, conversationSid string, params voiceml.UpdateConversationRequest) (*voiceml.ConversationsV1Conversation, error) {
	c, err := d.api.UpdateServiceConversation(ctx, d.sid, conversationSid, voiceml.UpdateServiceConversationRequest{State: params.State})
	return (*voiceml.ConversationsV1Conversation)(c), err
}

func (d serviceDest) ListParticipants(ctx context.Context, conversationSid string, params voiceml.V1PageParams) (*voiceml.ConversationsV1ConversationParticipantList, error) {
	l, err := d.api.ListServiceParticipants(ctx, d.sid, conversationSid, params)
	if err != nil {
		return nil, err
	}
	out := &voiceml.ConversationsV1ConversationParticipantList{Meta: l.Meta}
	for _, p := range l.Participants {
		out.Participants = append(out.Participants, voiceml.ConversationsV1ConversationParticipant{
			Sid: p.Sid, Identity: p.Identity, MessagingBinding: p.MessagingBinding,
		})
	}
	return out, nil
}

func (d serviceDest) CreateParticipant(ctx context.Context, conversationSid string, params voiceml.CreateParticipantRequest) (*voiceml.ConversationsV1ConversationParticipant, error) {
	p, err := d.api.CreateServiceParticipant(ctx, d.sid, conversationSid, voiceml.CreateServiceParticipantRequest(params))
	if err != nil {
		return nil, err
	}
	return &voiceml.ConversationsV1ConversationParticipant{Sid: p.Sid}, nil
}

func (d serviceDest) ListMessages(ctx context.Context, conversationSid string, params voiceml.V1PageParams) (*voiceml.ConversationsV1ConversationMessageList, error) {
	l, err := d.api.ListServiceMessages(ctx, d.sid, conversationSid, params)
	if err != nil {
		return nil, err
	}
	out := &voiceml.ConversationsV1ConversationMessageList{Meta: l.Meta}
	for _, m := range l.Messages {
		out.Messages = append(out.Messages, voiceml.ConversationsV1ConversationMessage{Sid: m.Sid, Index: m.Index})
	}
	return out, nil
}

func (d serviceDest) CreateMessage(ctx context.Context, conversationSid string, params voiceml.CreateMessageRequest) (*voiceml.ConversationsV1ConversationMessage, error) {
	m, err := d.api.CreateServiceMessage(ctx, d.sid, conversationSid, voiceml.CreateServiceMessageRequest(params))
	if err != nil {
		return nil, err
	}
	return &voiceml.ConversationsV1ConversationMessage{Sid: m.Sid, Index: m.Index}, nil
}

func (d serviceDest) ListScopedWebhooks(ctx context.Context, conversationSid string, params voiceml.V1PageParams) (*voiceml.ConversationsV1ConversationScopedWebhookList, error) {
	l, err := d.api.ListServiceScopedWebhooks(ctx, d.sid, conversationSid, params)
	if err != nil {
		return nil, err
	}
	out := &voiceml.ConversationsV1ConversationScopedWebhookList{Meta: l.Meta}
	for _, w := range l.Webhooks {
		out.Webhooks = append(out.Webhooks, voiceml.ConversationsV1ConversationScopedWebhook{
			Sid: w.Sid, Target: w.Target, Configuration: w.Configuration,
		})
	}
	return out, nil
}

func (d serviceDest) CreateScopedWebhook(ctx context.Context, conversationSid string, params voiceml.CreateScopedWebhookRequest) (*voiceml.ConversationsV1ConversationScopedWebhook, error) {
	w, err := d.api.CreateServiceScopedWebhook(ctx, d.sid, conversationSid, voiceml.CreateServiceScopedWebhookRequest(params))
	if err != nil {
		return nil, err
	}
	return &voiceml.ConversationsV1ConversationScopedWebhook{Sid: w.Sid}, nil
}
