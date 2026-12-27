package migrate

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	twconv "github.com/twilio/twilio-go/rest/conversations/v1"
	twmsg "github.com/twilio/twilio-go/rest/messaging/v1"
	voiceml "github.com/voicetel/voiceml-go-sdk"
)

// conversationsSource is the slice of twilio-go used to read the
// Conversations product's configuration surface.
type conversationsSource interface {
	ListService(params *twconv.ListServiceParams) ([]twconv.ConversationsV1Service, error)
	ListRole(params *twconv.ListRoleParams) ([]twconv.ConversationsV1Role, error)
	ListUser(params *twconv.ListUserParams) ([]twconv.ConversationsV1User, error)
	ListConversation(params *twconv.ListConversationParams) ([]twconv.ConversationsV1Conversation, error)
	ListConversationParticipant(conversationSid string, params *twconv.ListConversationParticipantParams) ([]twconv.ConversationsV1ConversationParticipant, error)
	ListConversationMessage(conversationSid string, params *twconv.ListConversationMessageParams) ([]twconv.ConversationsV1ConversationMessage, error)
	ListConversationScopedWebhook(conversationSid string, params *twconv.ListConversationScopedWebhookParams) ([]twconv.ConversationsV1ConversationScopedWebhook, error)
	ListConfigurationAddress(params *twconv.ListConfigurationAddressParams) ([]twconv.ConversationsV1ConfigurationAddress, error)
	FetchConfiguration() (*twconv.ConversationsV1Configuration, error)
	FetchConfigurationWebhook() (*twconv.ConversationsV1ConfigurationWebhook, error)
}

// conversationsDest is the slice of voiceml-go-sdk used to read/write the
// Conversations product's configuration surface.
type conversationsDest interface {
	ListServices(ctx context.Context, params voiceml.V1PageParams) (*voiceml.ConversationsV1ChatServiceList, error)
	CreateService(ctx context.Context, params voiceml.CreateServiceRequest) (*voiceml.ConversationsV1ChatService, error)
	ListRoles(ctx context.Context, params voiceml.V1PageParams) (*voiceml.ConversationsV1RoleList, error)
	CreateRole(ctx context.Context, params voiceml.CreateRoleRequest) (*voiceml.ConversationsV1Role, error)
	ListUsers(ctx context.Context, params voiceml.V1PageParams) (*voiceml.ConversationsV1UserList, error)
	CreateUser(ctx context.Context, params voiceml.CreateUserRequest) (*voiceml.ConversationsV1User, error)
	ListConversations(ctx context.Context, params voiceml.V1PageParams) (*voiceml.ConversationsV1ConversationList, error)
	CreateConversation(ctx context.Context, params voiceml.CreateConversationRequest) (*voiceml.ConversationsV1Conversation, error)
	UpdateConversation(ctx context.Context, conversationSid string, params voiceml.UpdateConversationRequest) (*voiceml.ConversationsV1Conversation, error)
	ListParticipants(ctx context.Context, conversationSid string, params voiceml.V1PageParams) (*voiceml.ConversationsV1ConversationParticipantList, error)
	CreateParticipant(ctx context.Context, conversationSid string, params voiceml.CreateParticipantRequest) (*voiceml.ConversationsV1ConversationParticipant, error)
	ListMessages(ctx context.Context, conversationSid string, params voiceml.V1PageParams) (*voiceml.ConversationsV1ConversationMessageList, error)
	CreateMessage(ctx context.Context, conversationSid string, params voiceml.CreateMessageRequest) (*voiceml.ConversationsV1ConversationMessage, error)
	ListScopedWebhooks(ctx context.Context, conversationSid string, params voiceml.V1PageParams) (*voiceml.ConversationsV1ConversationScopedWebhookList, error)
	CreateScopedWebhook(ctx context.Context, conversationSid string, params voiceml.CreateScopedWebhookRequest) (*voiceml.ConversationsV1ConversationScopedWebhook, error)
	ListConfigAddresses(ctx context.Context, params voiceml.V1PageParams) (*voiceml.ConversationsV1ConfigAddressList, error)
	CreateConfigAddress(ctx context.Context, params voiceml.CreateConfigAddressRequest) (*voiceml.ConversationsV1ConfigAddress, error)
	FetchConfiguration(ctx context.Context) (*voiceml.ConversationsV1Configuration, error)
	UpdateConfiguration(ctx context.Context, params voiceml.UpdateConfigurationRequest) (*voiceml.ConversationsV1Configuration, error)
	UpdateConfigurationWebhook(ctx context.Context, params voiceml.UpdateConfigurationWebhookRequest) (*voiceml.ConversationsV1ConfigurationWebhook, error)
}

// Conversations migrates the Conversations product: Services (as records), the
// account Configuration and its Webhooks, and what the account's default
// Service holds, which is what the unscoped API shows: Roles, Users, and
// Conversations with their Participants, Messages and scoped Webhooks. The
// account's address configurations come last.
//
// The Configuration is applied before the Roles, Users and Conversations,
// because it says which Service those are created in.
//
// References are re-pointed by name: Roles by type and friendly name, Messaging
// Services and the default Service by friendly name. A reference that cannot be
// resolved fails the item, since a later run would skip it as present. So does
// a friendly name that several items share when nothing else identifies them.
//
// Messages are NOT replayed into a conversation that has a participant on SMS
// or another channel, on either side: creating a message on VoiceML sends it to
// every such participant, and nothing in the request can prevent that. These
// histories are reported as skipped.
//
// Not migrated:
//   - What the other Services hold; only the default Service's content is
//     migrated here.
//   - Credentials (push notification certs/keys, APN/GCM/FCM): Twilio never
//     returns the secret material (Certificate/PrivateKey/ApiKey/Secret) that
//     create requires, and VoiceML cannot mint a substitute for a credential
//     issued by Apple or Google.
//   - Message media, dates and delivery receipts, and how far a participant has
//     read. A message with media is created without it, which its item says.
//   - The timers of a conversation: Twilio returns the dates they expire, while
//     create takes durations. The account's default timers are migrated.
//   - A scoped webhook's ReplayAfter, which would send past messages to the
//     webhook again.
//   - Auto-creation settings of an address that voiceml-go-sdk cannot send. Such
//     an address fails instead of being created with different behaviour.
type Conversations struct{}

// Name implements Migrator.
func (Conversations) Name() string { return "conversations" }

// Migrate implements Migrator.
func (Conversations) Migrate(ctx context.Context, c *Clients, opts Options) (Result, error) {
	return migrateConversations(ctx, convClients{
		src: c.TwilioConversations, dst: c.VoiceML.ConversationsV1,
		msgSrc: c.TwilioMessaging, msgDst: c.VoiceML.MessagingV1.Services,
		pager: c.VoiceML,
	}, opts)
}

// convClients are the APIs a Conversations run uses.
type convClients struct {
	src    conversationsSource
	dst    conversationsDest
	msgSrc messagingSource
	msgDst messagingDest
	pager  messagingPager
}

// convRun is one run of the Conversations migrator.
type convRun struct {
	convClients
	opts Options
	res  Result

	// These bridge a Twilio SID to the VoiceML SID of the same resource. In a
	// dry run a resource that is only planned has the SID "".
	services  map[string]string
	roles     map[string]string
	messaging map[string]string

	// defaultService is the Twilio SID of the account's default Service.
	defaultService string
}

func (r *convRun) add(id string, status ItemStatus, detail string) {
	r.res.Items = append(r.res.Items, ItemResult{ID: id, Status: status, Detail: detail})
}

// created records the outcome of a create call and reports whether it worked.
func (r *convRun) created(id string, err error) bool {
	if err != nil {
		r.add(id, StatusFailed, err.Error())
		return false
	}
	r.add(id, StatusCreated, "")
	return true
}

func migrateConversations(ctx context.Context, c convClients, opts Options) (Result, error) {
	r := &convRun{convClients: c, opts: opts, res: Result{Resource: "conversations"}}

	for _, step := range []func(context.Context) error{
		// First of all: VoiceML makes a default Messaging Service of its own as
		// soon as the Conversations API is used, under the name Twilio uses too.
		r.bridgeMessagingServices,
		r.migrateServices,
		r.migrateConfiguration,
		r.migrateRoles,
		r.migrateUsers,
		r.migrateConversations,
		r.migrateConfigAddresses,
	} {
		if err := step(ctx); err != nil {
			return r.res, err
		}
	}
	return r.res, nil
}

// reference resolves a Twilio SID through one of the run's bridges. No SID is
// no reference; so is one to a resource that a dry run only plans.
func reference(bridge map[string]string, what, twilioSID string) (*string, error) {
	if twilioSID == "" {
		return nil, nil
	}
	sid, ok := bridge[twilioSID]
	if !ok {
		return nil, fmt.Errorf("%s %s has no match on VoiceML; migrate it first", what, twilioSID)
	}
	return nonEmpty(&sid), nil
}

// bridgeMessagingServices matches Messaging Services by friendly name. In a dry
// run one that is not on VoiceML yet counts as planned by its own migrator.
func (r *convRun) bridgeMessagingServices(ctx context.Context) error {
	services, err := r.msgSrc.ListService(&twmsg.ListServiceParams{})
	if err != nil {
		return fmt.Errorf("list Twilio messaging services: %w", err)
	}
	existing, err := listAllMessagingServices(ctx, r.msgDst, r.pager, voiceml.V1PageParams{})
	if err != nil {
		return fmt.Errorf("list VoiceML messaging services: %w", err)
	}
	sids := map[string][]string{}
	for _, s := range existing {
		sids[deref(s.FriendlyName)] = append(sids[deref(s.FriendlyName)], deref(s.Sid))
	}
	preferred, err := r.configuredDefault(ctx, sids, func(c *voiceml.ConversationsV1Configuration) *string {
		return c.DefaultMessagingServiceSid
	})
	if err != nil {
		return err
	}

	r.messaging = make(map[string]string, len(services))
	shared := sharedNames(services, func(s twmsg.MessagingV1Service) string { return deref(s.FriendlyName) })
	for _, s := range services {
		name := deref(s.FriendlyName)
		if name == "" || shared[name] {
			continue
		}
		if sid, ok := pickSID(sids[name], preferred); ok || (r.opts.DryRun && len(sids[name]) == 0) {
			r.messaging[deref(s.Sid)] = sid
		}
	}
	return nil
}

// configuredDefault returns the default that VoiceML's Configuration names. It
// is read only when it is needed, to tell apart items that share a name.
func (r *convRun) configuredDefault(ctx context.Context, sids map[string][]string, field func(*voiceml.ConversationsV1Configuration) *string) (string, error) {
	needed := false
	for _, s := range sids {
		needed = needed || len(s) > 1
	}
	if !needed {
		return "", nil
	}
	cfg, err := r.dst.FetchConfiguration(ctx)
	if err != nil {
		return "", fmt.Errorf("fetch VoiceML configuration: %w", err)
	}
	return deref(field(cfg)), nil
}

// pickSID chooses among the VoiceML items of one name: the only one, or the one
// that is preferred.
func pickSID(sids []string, preferred string) (string, bool) {
	if len(sids) == 1 {
		return sids[0], true
	}
	for _, s := range sids {
		if s == preferred {
			return s, true
		}
	}
	return "", false
}

// migrateServices migrates Conversation Services, idempotent by friendly name.
func (r *convRun) migrateServices(ctx context.Context) error {
	services, err := r.src.ListService(&twconv.ListServiceParams{})
	if err != nil {
		return fmt.Errorf("list Twilio conversation services: %w", err)
	}
	existing, err := completeList(ctx, r.pager, func(l *voiceml.ConversationsV1ChatServiceList) ([]voiceml.ConversationsV1ChatService, voiceml.PageLinks) {
		return l.Services, l.Meta
	})(r.dst.ListServices(ctx, voiceml.V1PageParams{}))
	if err != nil {
		return fmt.Errorf("list VoiceML conversation services: %w", err)
	}
	sids := map[string][]string{}
	for _, s := range existing {
		sids[deref(s.FriendlyName)] = append(sids[deref(s.FriendlyName)], deref(s.Sid))
	}
	preferred, err := r.configuredDefault(ctx, sids, func(c *voiceml.ConversationsV1Configuration) *string {
		return c.DefaultChatServiceSid
	})
	if err != nil {
		return err
	}

	r.services = make(map[string]string, len(services))
	shared := sharedNames(services, func(s twconv.ConversationsV1Service) string { return deref(s.FriendlyName) })
	for _, s := range services {
		name := deref(s.FriendlyName)
		id := "service " + name

		switch {
		case name == "":
			r.add("service", StatusFailed, "source service has no friendly_name")
		case shared[name]:
			r.add(id, StatusFailed, sharedNameDetail)
		case len(sids[name]) > 0:
			r.add(id, StatusSkipped, "already present on VoiceML")
			if sid, ok := pickSID(sids[name], preferred); ok {
				r.services[deref(s.Sid)] = sid
			}
		case r.opts.DryRun:
			r.add(id, StatusPlanned, "")
			r.services[deref(s.Sid)] = ""
		default:
			created, cErr := r.dst.CreateService(ctx, voiceml.CreateServiceRequest{FriendlyName: name})
			if r.created(id, cErr) {
				r.services[deref(s.Sid)] = deref(created.Sid)
			}
		}
	}
	return nil
}

// migrateConfiguration applies the account's Configuration and its Webhooks.
// Both always exist, so every run applies Twilio's current values again.
//
// If the default Service cannot be set the migrator stops: everything after
// this would be created in the wrong Service.
func (r *convRun) migrateConfiguration(ctx context.Context) error {
	cfg, err := r.src.FetchConfiguration()
	if err != nil {
		return fmt.Errorf("fetch Twilio configuration: %w", err)
	}
	webhookCfg, err := r.src.FetchConfigurationWebhook()
	if err != nil {
		return fmt.Errorf("fetch Twilio configuration webhook: %w", err)
	}
	r.defaultService = deref(cfg.DefaultChatServiceSid)
	chatService, err := reference(r.services, "default conversation service", r.defaultService)
	if err != nil {
		return err
	}
	messagingService, msgErr := reference(r.messaging, "default messaging service", deref(cfg.DefaultMessagingServiceSid))

	if r.opts.DryRun {
		r.add("configuration", StatusPlanned, "")
		r.add("configuration-webhook", StatusPlanned, "")
	} else {
		if _, err := r.dst.UpdateConfiguration(ctx, voiceml.UpdateConfigurationRequest{
			DefaultChatServiceSid:      chatService,
			DefaultMessagingServiceSid: messagingService,
			DefaultInactiveTimer:       nonEmpty(cfg.DefaultInactiveTimer),
			DefaultClosedTimer:         nonEmpty(cfg.DefaultClosedTimer),
		}); err != nil {
			return fmt.Errorf("update VoiceML configuration: %w", err)
		}
		r.add("configuration", StatusCreated, "")

		params := voiceml.UpdateConfigurationWebhookRequest{
			Method:         nonEmpty(webhookCfg.Method),
			PreWebhookURL:  nonEmpty(webhookCfg.PreWebhookUrl),
			PostWebhookURL: nonEmpty(webhookCfg.PostWebhookUrl),
			Target:         nonEmpty(webhookCfg.Target),
		}
		if webhookCfg.Filters != nil {
			params.Filters = *webhookCfg.Filters
		}
		_, err := r.dst.UpdateConfigurationWebhook(ctx, params)
		r.created("configuration-webhook", err)
	}
	if msgErr != nil {
		r.add("configuration default messaging service", StatusFailed, msgErr.Error())
	}
	return nil
}

// migrateRoles migrates the default Service's Roles, idempotent by type and
// friendly name.
func (r *convRun) migrateRoles(ctx context.Context) error {
	roles, err := r.src.ListRole(&twconv.ListRoleParams{})
	if err != nil {
		return fmt.Errorf("list Twilio conversation roles: %w", err)
	}
	existing, err := completeList(ctx, r.pager, func(l *voiceml.ConversationsV1RoleList) ([]voiceml.ConversationsV1Role, voiceml.PageLinks) {
		return l.Roles, l.Meta
	})(r.dst.ListRoles(ctx, voiceml.V1PageParams{}))
	if err != nil {
		return fmt.Errorf("list VoiceML conversation roles: %w", err)
	}
	have := make(map[string]string, len(existing))
	for _, e := range existing {
		have[e.Type+"|"+deref(e.FriendlyName)] = deref(e.Sid)
	}

	r.roles = make(map[string]string, len(roles))
	keyOf := func(role twconv.ConversationsV1Role) string { return deref(role.Type) + "|" + deref(role.FriendlyName) }
	shared := sharedNames(roles, keyOf)
	for _, role := range roles {
		name, key := deref(role.FriendlyName), keyOf(role)
		id := "role " + name

		switch {
		case name == "":
			r.add("role", StatusFailed, "source role has no friendly_name")
		case shared[key]:
			r.add(id, StatusFailed, sharedNameDetail)
		case have[key] != "":
			r.add(id, StatusSkipped, "already present on VoiceML")
			r.roles[deref(role.Sid)] = have[key]
		case r.opts.DryRun:
			r.add(id, StatusPlanned, "")
			r.roles[deref(role.Sid)] = ""
		default:
			params := voiceml.CreateRoleRequest{FriendlyName: name, Type: deref(role.Type)}
			if role.Permissions != nil {
				params.Permission = *role.Permissions
			}
			created, cErr := r.dst.CreateRole(ctx, params)
			if r.created(id, cErr) {
				r.roles[deref(role.Sid)] = deref(created.Sid)
			}
		}
	}
	return nil
}

// migrateUsers migrates the default Service's Users, idempotent by Identity.
func (r *convRun) migrateUsers(ctx context.Context) error {
	users, err := r.src.ListUser(&twconv.ListUserParams{})
	if err != nil {
		return fmt.Errorf("list Twilio conversation users: %w", err)
	}
	existing, err := completeList(ctx, r.pager, func(l *voiceml.ConversationsV1UserList) ([]voiceml.ConversationsV1User, voiceml.PageLinks) {
		return l.Users, l.Meta
	})(r.dst.ListUsers(ctx, voiceml.V1PageParams{}))
	if err != nil {
		return fmt.Errorf("list VoiceML conversation users: %w", err)
	}
	have := make(map[string]bool, len(existing))
	for _, u := range existing {
		have[deref(u.Identity)] = true
	}

	for _, u := range users {
		identity := deref(u.Identity)
		id := "user " + identity
		roleSID, roleErr := reference(r.roles, "role", deref(u.RoleSid))

		switch {
		case identity == "":
			r.add("user", StatusFailed, "source user has no identity")
		case have[identity]:
			r.add(id, StatusSkipped, "already present on VoiceML")
		case roleErr != nil:
			r.add(id, StatusFailed, roleErr.Error())
		case r.opts.DryRun:
			r.add(id, StatusPlanned, "")
		default:
			_, cErr := r.dst.CreateUser(ctx, voiceml.CreateUserRequest{
				Identity:     identity,
				FriendlyName: nonEmpty(u.FriendlyName),
				Attributes:   nonEmpty(u.Attributes),
				RoleSid:      roleSID,
			})
			r.created(id, cErr)
		}
	}
	return nil
}

// convKey is a Conversation's natural key, "" when it has none. Only a unique
// name is unique, so the two kinds of name are kept apart.
func convKey(uniqueName, friendlyName *string) string {
	switch {
	case deref(uniqueName) != "":
		return "unique|" + *uniqueName
	case deref(friendlyName) != "":
		return "friendly|" + *friendlyName
	}
	return ""
}

const (
	convStateActive = "active"
	convStateClosed = "closed"

	convSharedNameDetail = "several conversations have this friendly_name and no unique_name, so they cannot be told apart; give each a unique_name on Twilio and run again"
)

// conversation is one Conversation being migrated.
type conversation struct {
	twilioSID string
	label     string
	// newSID is "" when a dry run only plans the conversation.
	newSID string
}

// migrateConversations migrates the default Service's Conversations, idempotent
// by UniqueName or, without one, by FriendlyName, and what each one holds.
func (r *convRun) migrateConversations(ctx context.Context) error {
	conversations, err := r.src.ListConversation(&twconv.ListConversationParams{})
	if err != nil {
		return fmt.Errorf("list Twilio conversations: %w", err)
	}
	existing, err := completeList(ctx, r.pager, func(l *voiceml.ConversationsV1ConversationList) ([]voiceml.ConversationsV1Conversation, voiceml.PageLinks) {
		return l.Conversations, l.Meta
	})(r.dst.ListConversations(ctx, voiceml.V1PageParams{}))
	if err != nil {
		return fmt.Errorf("list VoiceML conversations: %w", err)
	}
	existingKey := func(c voiceml.ConversationsV1Conversation) string { return convKey(c.UniqueName, c.FriendlyName) }
	sidByKey := make(map[string]string, len(existing))
	for _, c := range existing {
		sidByKey[existingKey(c)] = deref(c.Sid)
	}
	keyOf := func(c twconv.ConversationsV1Conversation) string { return convKey(c.UniqueName, c.FriendlyName) }
	shared, sharedThere := sharedNames(conversations, keyOf), sharedNames(existing, existingKey)

	// VoiceML allows an address pair in one open conversation only. Migrating
	// the closed ones first, and closing them, leaves the pair to the open one.
	sort.SliceStable(conversations, func(i, j int) bool {
		return deref(conversations[i].State) == convStateClosed && deref(conversations[j].State) != convStateClosed
	})

	for _, c := range conversations {
		key := keyOf(c)
		_, label, _ := strings.Cut(key, "|")
		id := "conversation " + label
		conv := conversation{twilioSID: deref(c.Sid), label: label, newSID: sidByKey[key]}
		messagingService, msgErr := reference(r.messaging, "messaging service", deref(c.MessagingServiceSid))
		isNew := false

		switch {
		case key == "":
			r.add("conversation "+conv.twilioSID, StatusFailed, "source conversation has no unique_name or friendly_name")
			continue
		case shared[key] || sharedThere[key]:
			r.add(id, StatusFailed, convSharedNameDetail)
			continue
		case conv.newSID != "":
			r.add(id, StatusSkipped, "already present on VoiceML")
		case msgErr != nil:
			r.add(id, StatusFailed, msgErr.Error())
			continue
		case r.opts.DryRun:
			r.add(id, StatusPlanned, "")
		default:
			created, cErr := r.dst.CreateConversation(ctx, voiceml.CreateConversationRequest{
				FriendlyName:        nonEmpty(c.FriendlyName),
				UniqueName:          nonEmpty(c.UniqueName),
				MessagingServiceSid: messagingService,
				Attributes:          nonEmpty(c.Attributes),
			})
			if !r.created(id, cErr) {
				continue
			}
			conv.newSID, isNew = deref(created.Sid), true
		}

		if err := r.migrateContent(ctx, conv); err != nil {
			return err
		}
		if isNew {
			r.migrateState(ctx, conv, deref(c.State))
		}
	}
	return nil
}

// migrateContent migrates what a conversation holds.
func (r *convRun) migrateContent(ctx context.Context, conv conversation) error {
	onChannel, err := r.migrateParticipants(ctx, conv)
	if err != nil {
		return err
	}
	if err := r.migrateMessages(ctx, conv, onChannel); err != nil {
		return err
	}
	return r.migrateWebhooks(ctx, conv)
}

// migrateState gives a new conversation its state, once it holds everything:
// VoiceML does not create a closed conversation. One that was there already
// keeps its own state, which may have changed since it was migrated.
func (r *convRun) migrateState(ctx context.Context, conv conversation, state string) {
	if state == "" || state == convStateActive {
		return
	}
	if _, err := r.dst.UpdateConversation(ctx, conv.newSID, voiceml.UpdateConversationRequest{State: &state}); err != nil {
		r.add("state of conversation "+conv.label, StatusFailed, fmt.Sprintf("left active, set it to %s by hand: %v", state, err))
	}
}

// binding is a Participant's address on SMS or another channel.
type binding struct{ address, proxy, projected string }

// participantBinding reads a Participant's messaging_binding, an untyped object
// on both sides. A chat participant has none.
func participantBinding(raw map[string]any) binding {
	var b binding
	b.address, _ = raw["address"].(string)
	b.proxy, _ = raw["proxy_address"].(string)
	b.projected, _ = raw["projected_address"].(string)
	return b
}

// onChannel reports whether messages to the participant leave the platform.
func (b binding) onChannel() bool { return b != binding{} }

// object reads one of twilio-go's untyped JSON objects; anything else is empty.
func object(v *interface{}) map[string]any {
	if v == nil {
		return nil
	}
	m, _ := (*v).(map[string]any)
	return m
}

// participantKey is a Participant's natural key: the identity, else the
// address. The label is for people. Both are "" when it has neither.
func participantKey(identity *string, b binding) (key, label string) {
	if v := deref(identity); v != "" {
		return "identity|" + v, v
	}
	if b.address != "" {
		return "address|" + b.address, b.address
	}
	return "", ""
}

func (r *convRun) existingParticipants(ctx context.Context, conv conversation) ([]voiceml.ConversationsV1ConversationParticipant, error) {
	if conv.newSID == "" {
		return nil, nil
	}
	existing, err := completeList(ctx, r.pager, func(l *voiceml.ConversationsV1ConversationParticipantList) ([]voiceml.ConversationsV1ConversationParticipant, voiceml.PageLinks) {
		return l.Participants, l.Meta
	})(r.dst.ListParticipants(ctx, conv.newSID, voiceml.V1PageParams{}))
	if err != nil {
		return nil, fmt.Errorf("list VoiceML participants: %w", err)
	}
	return existing, nil
}

// migrateParticipants migrates a conversation's Participants, idempotent by
// identity or address. It reports whether any of them, on Twilio, is on SMS or
// another channel.
func (r *convRun) migrateParticipants(ctx context.Context, conv conversation) (onChannel bool, err error) {
	participants, err := r.src.ListConversationParticipant(conv.twilioSID, &twconv.ListConversationParticipantParams{})
	if err != nil {
		return false, fmt.Errorf("list Twilio participants for conversation %s: %w", conv.label, err)
	}
	existing, err := r.existingParticipants(ctx, conv)
	if err != nil {
		return false, err
	}
	have := make(map[string]bool, len(existing))
	for _, p := range existing {
		key, _ := participantKey(p.Identity, participantBinding(p.MessagingBinding))
		have[key] = true
	}

	for _, p := range participants {
		b := participantBinding(object(p.MessagingBinding))
		onChannel = onChannel || b.onChannel()
		key, label := participantKey(p.Identity, b)
		id := "participant " + label + " (" + conv.label + ")"
		roleSID, roleErr := reference(r.roles, "role", deref(p.RoleSid))

		switch {
		case key == "":
			r.add("participant ("+conv.label+")", StatusFailed, "source participant has no identity or messaging-binding address")
		case have[key]:
			r.add(id, StatusSkipped, "already present on VoiceML")
		case roleErr != nil:
			r.add(id, StatusFailed, roleErr.Error())
		case r.opts.DryRun:
			r.add(id, StatusPlanned, "")
		default:
			_, cErr := r.dst.CreateParticipant(ctx, conv.newSID, voiceml.CreateParticipantRequest{
				Identity:                         nonEmpty(p.Identity),
				Attributes:                       nonEmpty(p.Attributes),
				RoleSid:                          roleSID,
				MessagingBindingAddress:          nonEmpty(&b.address),
				MessagingBindingProxyAddress:     nonEmpty(&b.proxy),
				MessagingBindingProjectedAddress: nonEmpty(&b.projected),
			})
			r.created(id, cErr)
		}
	}
	return onChannel, nil
}

// anyOnChannel reports whether a message created now would be sent to someone.
func (r *convRun) anyOnChannel(ctx context.Context, conv conversation) (bool, error) {
	existing, err := r.existingParticipants(ctx, conv)
	if err != nil {
		return false, err
	}
	for _, p := range existing {
		if participantBinding(p.MessagingBinding).onChannel() {
			return true, nil
		}
	}
	return false, nil
}

// migrateMessages replays a conversation's Messages in order, but never into a
// conversation from which VoiceML would send them on (see Conversations);
// onChannel says that Twilio's side is such a conversation.
//
// Messages have no natural key. As they are created in order, those already on
// VoiceML are taken to be the first ones, and a run stops at the first failure
// so that the next one can carry on from there.
func (r *convRun) migrateMessages(ctx context.Context, conv conversation, onChannel bool) error {
	messages, err := r.src.ListConversationMessage(conv.twilioSID, &twconv.ListConversationMessageParams{})
	if err != nil {
		return fmt.Errorf("list Twilio messages for conversation %s: %w", conv.label, err)
	}
	if len(messages) == 0 {
		return nil
	}
	id := "messages (" + conv.label + ")"

	// Read again even though the participants were just migrated: this is what
	// stands between an old conversation and texting everyone in it.
	onChannelThere, err := r.anyOnChannel(ctx, conv)
	if err != nil {
		return err
	}
	if onChannel || onChannelThere {
		r.add(id, StatusSkipped, fmt.Sprintf("%d message(s) not migrated: the conversation has participants on SMS or another channel, and VoiceML would send them every message", len(messages)))
		return nil
	}

	done, err := r.countMessages(ctx, conv)
	if err != nil {
		return err
	}
	switch {
	case done >= len(messages):
		r.add(id, StatusSkipped, "already present on VoiceML")
		return nil
	case r.opts.DryRun:
		r.add(id, StatusPlanned, fmt.Sprintf("%d message(s) would be created", len(messages)-done))
		return nil
	}

	for i, m := range messages[done:] {
		mid := fmt.Sprintf("message %d (%s)", done+i, conv.label)
		if _, cErr := r.dst.CreateMessage(ctx, conv.newSID, voiceml.CreateMessageRequest{
			Author:     nonEmpty(m.Author),
			Body:       nonEmpty(m.Body),
			Attributes: nonEmpty(m.Attributes),
		}); cErr != nil {
			r.add(mid, StatusFailed, fmt.Sprintf("%v; %d later message(s) held back to keep the order, run again to continue", cErr, len(messages)-done-i-1))
			return nil
		}
		detail := ""
		if m.Media != nil && len(*m.Media) > 0 {
			detail = "created without its media"
		}
		r.add(mid, StatusCreated, detail)
	}
	return nil
}

func (r *convRun) countMessages(ctx context.Context, conv conversation) (int, error) {
	if conv.newSID == "" {
		return 0, nil
	}
	existing, err := completeList(ctx, r.pager, func(l *voiceml.ConversationsV1ConversationMessageList) ([]voiceml.ConversationsV1ConversationMessage, voiceml.PageLinks) {
		return l.Messages, l.Meta
	})(r.dst.ListMessages(ctx, conv.newSID, voiceml.V1PageParams{}))
	if err != nil {
		return 0, fmt.Errorf("list VoiceML messages: %w", err)
	}
	return len(existing), nil
}

// webhookConfig is a scoped webhook's configuration: a flow for a studio
// webhook, a URL with filters or triggers for the others.
type webhookConfig struct {
	url, method, flowSID string
	filters, triggers    []string
}

func webhookConfigOf(raw map[string]any) webhookConfig {
	var c webhookConfig
	c.url, _ = raw["url"].(string)
	c.method, _ = raw["method"].(string)
	c.flowSID, _ = raw["flow_sid"].(string)
	c.filters = stringList(raw["filters"])
	c.triggers = stringList(raw["triggers"])
	return c
}

// stringList reads a JSON array of strings; anything else is empty.
func stringList(v any) []string {
	items, _ := v.([]any)
	var out []string
	for _, it := range items {
		if s, ok := it.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

// webhookKey identifies a scoped webhook within its conversation.
func webhookKey(target string, c webhookConfig) string {
	return strings.ToLower(target) + "|" + c.url + "|" + c.flowSID
}

// migrateWebhooks migrates a conversation's scoped Webhooks, idempotent by
// target and URL or flow.
func (r *convRun) migrateWebhooks(ctx context.Context, conv conversation) error {
	webhooks, err := r.src.ListConversationScopedWebhook(conv.twilioSID, &twconv.ListConversationScopedWebhookParams{})
	if err != nil {
		return fmt.Errorf("list Twilio webhooks for conversation %s: %w", conv.label, err)
	}
	have := map[string]bool{}
	if conv.newSID != "" {
		existing, err := completeList(ctx, r.pager, func(l *voiceml.ConversationsV1ConversationScopedWebhookList) ([]voiceml.ConversationsV1ConversationScopedWebhook, voiceml.PageLinks) {
			return l.Webhooks, l.Meta
		})(r.dst.ListScopedWebhooks(ctx, conv.newSID, voiceml.V1PageParams{}))
		if err != nil {
			return fmt.Errorf("list VoiceML webhooks: %w", err)
		}
		for _, w := range existing {
			have[webhookKey(deref(w.Target), webhookConfigOf(w.Configuration))] = true
		}
	}

	for _, w := range webhooks {
		target, cfg := deref(w.Target), webhookConfigOf(object(w.Configuration))
		id := "webhook " + target + " " + cfg.url + cfg.flowSID + " (" + conv.label + ")"

		switch {
		case target == "":
			r.add("webhook ("+conv.label+")", StatusFailed, "source webhook has no target")
		case have[webhookKey(target, cfg)]:
			r.add(id, StatusSkipped, "already present on VoiceML")
		case r.opts.DryRun:
			r.add(id, StatusPlanned, "")
		default:
			_, cErr := r.dst.CreateScopedWebhook(ctx, conv.newSID, voiceml.CreateScopedWebhookRequest{
				Target:                target,
				ConfigurationURL:      nonEmpty(&cfg.url),
				ConfigurationMethod:   nonEmpty(&cfg.method),
				ConfigurationFlowSid:  nonEmpty(&cfg.flowSID),
				ConfigurationFilters:  cfg.filters,
				ConfigurationTriggers: cfg.triggers,
			})
			r.created(id, cErr)
		}
	}
	return nil
}

// errAutoCreation refuses an address whose new conversations would behave
// differently on VoiceML.
var errAutoCreation = errors.New("its auto-creation settings cannot be sent with voiceml-go-sdk; create this address by hand")

// configAddressParams maps an address configuration onto VoiceML's create body.
// defaultService is the Service Twilio uses when an address names none.
func configAddressParams(a twconv.ConversationsV1ConfigurationAddress, defaultService string) (voiceml.CreateConfigAddressRequest, error) {
	params := voiceml.CreateConfigAddressRequest{
		Type:           deref(a.Type),
		Address:        deref(a.Address),
		FriendlyName:   nonEmpty(a.FriendlyName),
		AddressCountry: nonEmpty(a.AddressCountry),
	}
	auto := object(a.AutoCreation)
	enabled, _ := auto["enabled"].(bool)
	if !enabled {
		return params, nil
	}

	text := func(field string) string { s, _ := auto[field].(string); return s }
	var lost []string
	if s := text("conversation_service_sid"); s != "" && s != defaultService {
		lost = append(lost, "conversation_service_sid")
	}
	if s := text("webhook_method"); s != "" && !strings.EqualFold(s, "POST") { // VoiceML's default
		lost = append(lost, "webhook_method")
	}
	if text("studio_flow_sid") != "" {
		lost = append(lost, "studio_flow_sid")
	}
	if len(stringList(auto["webhook_filters"])) > 0 {
		lost = append(lost, "webhook_filters")
	}
	if len(lost) > 0 {
		return params, fmt.Errorf("%w (%s)", errAutoCreation, strings.Join(lost, ", "))
	}

	kind, url := text("type"), text("webhook_url")
	params.AutoCreationEnabled = &enabled
	params.AutoCreationType = nonEmpty(&kind)
	params.AutoCreationWebhookURL = nonEmpty(&url)
	return params, nil
}

// migrateConfigAddresses migrates the account's address configurations,
// idempotent by type and address.
func (r *convRun) migrateConfigAddresses(ctx context.Context) error {
	addresses, err := r.src.ListConfigurationAddress(&twconv.ListConfigurationAddressParams{})
	if err != nil {
		return fmt.Errorf("list Twilio config addresses: %w", err)
	}
	existing, err := completeList(ctx, r.pager, func(l *voiceml.ConversationsV1ConfigAddressList) ([]voiceml.ConversationsV1ConfigAddress, voiceml.PageLinks) {
		return l.AddressConfigurations, l.Meta
	})(r.dst.ListConfigAddresses(ctx, voiceml.V1PageParams{}))
	if err != nil {
		return fmt.Errorf("list VoiceML config addresses: %w", err)
	}
	have := make(map[string]bool, len(existing))
	for _, a := range existing {
		have[deref(a.Type)+"|"+deref(a.Address)] = true
	}

	for _, a := range addresses {
		params, pErr := configAddressParams(a, r.defaultService)
		id := "config-address " + params.Address + " (" + params.Type + ")"

		switch {
		case params.Address == "" || params.Type == "":
			r.add("config-address", StatusFailed, "source config address has no type or address")
		case have[params.Type+"|"+params.Address]:
			r.add(id, StatusSkipped, "already present on VoiceML")
		case pErr != nil:
			r.add(id, StatusFailed, pErr.Error())
		case r.opts.DryRun:
			r.add(id, StatusPlanned, "")
		default:
			_, cErr := r.dst.CreateConfigAddress(ctx, params)
			r.created(id, cErr)
		}
	}
	return nil
}
