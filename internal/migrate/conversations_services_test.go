package migrate

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	twconv "github.com/twilio/twilio-go/rest/conversations/v1"
	voiceml "github.com/voicetel/voiceml-go-sdk"
)

// --- fakes: each Service's content is an unscoped fake of its own ---

// fakeConvServiceSource embeds the account-level fake.
type fakeConvServiceSource struct {
	fakeConvSource
	content      map[string]fakeConvSource
	configs      map[string]twconv.ConversationsV1ServiceConfiguration
	notification twconv.ConversationsV1ServiceNotification
	webhook      twconv.ConversationsV1ServiceWebhookConfiguration

	configurationErr, notificationErr, webhookConfigErr error
}

func (f fakeConvServiceSource) ListServiceRole(sid string, _ *twconv.ListServiceRoleParams) ([]twconv.ConversationsV1ServiceRole, error) {
	items, err := f.content[sid].ListRole(nil)
	return mapped(items, err, func(r twconv.ConversationsV1Role) twconv.ConversationsV1ServiceRole {
		return twconv.ConversationsV1ServiceRole(r)
	})
}
func (f fakeConvServiceSource) ListServiceUser(sid string, _ *twconv.ListServiceUserParams) ([]twconv.ConversationsV1ServiceUser, error) {
	items, err := f.content[sid].ListUser(nil)
	return mapped(items, err, func(u twconv.ConversationsV1User) twconv.ConversationsV1ServiceUser {
		return twconv.ConversationsV1ServiceUser(u)
	})
}
func (f fakeConvServiceSource) ListServiceConversation(sid string, _ *twconv.ListServiceConversationParams) ([]twconv.ConversationsV1ServiceConversation, error) {
	items, err := f.content[sid].ListConversation(nil)
	return mapped(items, err, func(c twconv.ConversationsV1Conversation) twconv.ConversationsV1ServiceConversation {
		return twconv.ConversationsV1ServiceConversation(c)
	})
}
func (f fakeConvServiceSource) ListServiceConversationParticipant(sid, conv string, _ *twconv.ListServiceConversationParticipantParams) ([]twconv.ConversationsV1ServiceConversationParticipant, error) {
	items, err := f.content[sid].ListConversationParticipant(conv, nil)
	return mapped(items, err, func(p twconv.ConversationsV1ConversationParticipant) twconv.ConversationsV1ServiceConversationParticipant {
		return twconv.ConversationsV1ServiceConversationParticipant{Identity: p.Identity, Attributes: p.Attributes, MessagingBinding: p.MessagingBinding, RoleSid: p.RoleSid}
	})
}
func (f fakeConvServiceSource) ListServiceConversationMessage(sid, conv string, _ *twconv.ListServiceConversationMessageParams) ([]twconv.ConversationsV1ServiceConversationMessage, error) {
	items, err := f.content[sid].ListConversationMessage(conv, nil)
	return mapped(items, err, func(m twconv.ConversationsV1ConversationMessage) twconv.ConversationsV1ServiceConversationMessage {
		return twconv.ConversationsV1ServiceConversationMessage{Author: m.Author, Body: m.Body, Attributes: m.Attributes, Media: m.Media}
	})
}
func (f fakeConvServiceSource) ListServiceConversationScopedWebhook(sid, conv string, _ *twconv.ListServiceConversationScopedWebhookParams) ([]twconv.ConversationsV1ServiceConversationScopedWebhook, error) {
	items, err := f.content[sid].ListConversationScopedWebhook(conv, nil)
	return mapped(items, err, func(w twconv.ConversationsV1ConversationScopedWebhook) twconv.ConversationsV1ServiceConversationScopedWebhook {
		return twconv.ConversationsV1ServiceConversationScopedWebhook{Target: w.Target, Configuration: w.Configuration}
	})
}
func (f fakeConvServiceSource) FetchServiceConfiguration(sid string) (*twconv.ConversationsV1ServiceConfiguration, error) {
	cfg := f.configs[sid]
	return &cfg, f.configurationErr
}
func (f fakeConvServiceSource) FetchServiceNotification(string) (*twconv.ConversationsV1ServiceNotification, error) {
	return &f.notification, f.notificationErr
}
func (f fakeConvServiceSource) FetchServiceWebhookConfiguration(string) (*twconv.ConversationsV1ServiceWebhookConfiguration, error) {
	return &f.webhook, f.webhookConfigErr
}

// fakeConvServiceDest embeds the account-level fake, which nothing here may
// write to. Using a Service that is not in content fails the test.
type fakeConvServiceDest struct {
	*fakeConvDest
	t             *testing.T
	content       map[string]*fakeConvDest
	configs       map[string]voiceml.UpdateServiceConfigurationRequest
	notifications map[string]voiceml.UpdateServiceNotificationRequest
	webhooks      map[string]voiceml.UpdateServiceWebhookConfigurationRequest
	updateErr     error
}

func newFakeConvServiceDest(t *testing.T, content map[string]*fakeConvDest, existing ...voiceml.ConversationsV1ChatService) *fakeConvServiceDest {
	return &fakeConvServiceDest{
		fakeConvDest:  &fakeConvDest{existingServices: existing},
		t:             t,
		content:       content,
		configs:       map[string]voiceml.UpdateServiceConfigurationRequest{},
		notifications: map[string]voiceml.UpdateServiceNotificationRequest{},
		webhooks:      map[string]voiceml.UpdateServiceWebhookConfigurationRequest{},
	}
}

func (f *fakeConvServiceDest) in(sid string) *fakeConvDest {
	f.t.Helper()
	d, ok := f.content[sid]
	if !ok {
		f.t.Fatalf("call to unknown service %q", sid)
	}
	return d
}

func (f *fakeConvServiceDest) ListServiceRoles(ctx context.Context, sid string, p voiceml.V1PageParams) (*voiceml.ConversationsV1ServiceRoleList, error) {
	l, err := f.in(sid).ListRoles(ctx, p)
	if err != nil {
		return nil, err
	}
	items, err := mapped(l.Roles, nil, func(r voiceml.ConversationsV1Role) voiceml.ConversationsV1ServiceRole {
		return voiceml.ConversationsV1ServiceRole(r)
	})
	return &voiceml.ConversationsV1ServiceRoleList{Roles: items, Meta: l.Meta}, err
}
func (f *fakeConvServiceDest) CreateServiceRole(ctx context.Context, sid string, p voiceml.CreateServiceRoleRequest) (*voiceml.ConversationsV1ServiceRole, error) {
	r, err := f.in(sid).CreateRole(ctx, voiceml.CreateRoleRequest(p))
	return (*voiceml.ConversationsV1ServiceRole)(r), err
}
func (f *fakeConvServiceDest) ListServiceUsers(ctx context.Context, sid string, p voiceml.V1PageParams) (*voiceml.ConversationsV1ServiceUserList, error) {
	l, err := f.in(sid).ListUsers(ctx, p)
	if err != nil {
		return nil, err
	}
	items, err := mapped(l.Users, nil, func(u voiceml.ConversationsV1User) voiceml.ConversationsV1ServiceUser {
		return voiceml.ConversationsV1ServiceUser(u)
	})
	return &voiceml.ConversationsV1ServiceUserList{Users: items, Meta: l.Meta}, err
}
func (f *fakeConvServiceDest) CreateServiceUser(ctx context.Context, sid string, p voiceml.CreateServiceUserRequest) (*voiceml.ConversationsV1ServiceUser, error) {
	u, err := f.in(sid).CreateUser(ctx, voiceml.CreateUserRequest(p))
	return (*voiceml.ConversationsV1ServiceUser)(u), err
}
func (f *fakeConvServiceDest) ListServiceConversations(ctx context.Context, sid string, p voiceml.V1PageParams) (*voiceml.ConversationsV1ServiceConversationList, error) {
	l, err := f.in(sid).ListConversations(ctx, p)
	if err != nil {
		return nil, err
	}
	items, err := mapped(l.Conversations, nil, func(c voiceml.ConversationsV1Conversation) voiceml.ConversationsV1ServiceConversation {
		return voiceml.ConversationsV1ServiceConversation(c)
	})
	return &voiceml.ConversationsV1ServiceConversationList{Conversations: items, Meta: l.Meta}, err
}
func (f *fakeConvServiceDest) CreateServiceConversation(ctx context.Context, sid string, p voiceml.CreateServiceConversationRequest) (*voiceml.ConversationsV1ServiceConversation, error) {
	c, err := f.in(sid).CreateConversation(ctx, voiceml.CreateConversationRequest{
		FriendlyName: p.FriendlyName, UniqueName: p.UniqueName, MessagingServiceSid: p.MessagingServiceSid, Attributes: p.Attributes,
	})
	return (*voiceml.ConversationsV1ServiceConversation)(c), err
}
func (f *fakeConvServiceDest) UpdateServiceConversation(ctx context.Context, sid, conv string, p voiceml.UpdateServiceConversationRequest) (*voiceml.ConversationsV1ServiceConversation, error) {
	c, err := f.in(sid).UpdateConversation(ctx, conv, voiceml.UpdateConversationRequest{State: p.State})
	return (*voiceml.ConversationsV1ServiceConversation)(c), err
}
func (f *fakeConvServiceDest) ListServiceParticipants(ctx context.Context, sid, conv string, p voiceml.V1PageParams) (*voiceml.ConversationsV1ServiceConversationParticipantList, error) {
	l, err := f.in(sid).ListParticipants(ctx, conv, p)
	if err != nil {
		return nil, err
	}
	items, err := mapped(l.Participants, nil, func(p voiceml.ConversationsV1ConversationParticipant) voiceml.ConversationsV1ServiceConversationParticipant {
		return voiceml.ConversationsV1ServiceConversationParticipant{Sid: p.Sid, Identity: p.Identity, MessagingBinding: p.MessagingBinding}
	})
	return &voiceml.ConversationsV1ServiceConversationParticipantList{Participants: items, Meta: l.Meta}, err
}
func (f *fakeConvServiceDest) CreateServiceParticipant(ctx context.Context, sid, conv string, p voiceml.CreateServiceParticipantRequest) (*voiceml.ConversationsV1ServiceConversationParticipant, error) {
	_, err := f.in(sid).CreateParticipant(ctx, conv, voiceml.CreateParticipantRequest(p))
	return &voiceml.ConversationsV1ServiceConversationParticipant{Sid: strp("MB")}, err
}
func (f *fakeConvServiceDest) ListServiceMessages(ctx context.Context, sid, conv string, p voiceml.V1PageParams) (*voiceml.ConversationsV1ServiceConversationMessageList, error) {
	l, err := f.in(sid).ListMessages(ctx, conv, p)
	if err != nil {
		return nil, err
	}
	items, err := mapped(l.Messages, nil, func(m voiceml.ConversationsV1ConversationMessage) voiceml.ConversationsV1ServiceConversationMessage {
		return voiceml.ConversationsV1ServiceConversationMessage{Sid: m.Sid}
	})
	return &voiceml.ConversationsV1ServiceConversationMessageList{Messages: items, Meta: l.Meta}, err
}
func (f *fakeConvServiceDest) CreateServiceMessage(ctx context.Context, sid, conv string, p voiceml.CreateServiceMessageRequest) (*voiceml.ConversationsV1ServiceConversationMessage, error) {
	_, err := f.in(sid).CreateMessage(ctx, conv, voiceml.CreateMessageRequest(p))
	return &voiceml.ConversationsV1ServiceConversationMessage{Sid: strp("IM")}, err
}
func (f *fakeConvServiceDest) ListServiceScopedWebhooks(ctx context.Context, sid, conv string, p voiceml.V1PageParams) (*voiceml.ConversationsV1ServiceConversationScopedWebhookList, error) {
	l, err := f.in(sid).ListScopedWebhooks(ctx, conv, p)
	if err != nil {
		return nil, err
	}
	items, err := mapped(l.Webhooks, nil, func(w voiceml.ConversationsV1ConversationScopedWebhook) voiceml.ConversationsV1ServiceConversationScopedWebhook {
		return voiceml.ConversationsV1ServiceConversationScopedWebhook{Sid: w.Sid, Target: w.Target, Configuration: w.Configuration}
	})
	return &voiceml.ConversationsV1ServiceConversationScopedWebhookList{Webhooks: items, Meta: l.Meta}, err
}
func (f *fakeConvServiceDest) CreateServiceScopedWebhook(ctx context.Context, sid, conv string, p voiceml.CreateServiceScopedWebhookRequest) (*voiceml.ConversationsV1ServiceConversationScopedWebhook, error) {
	_, err := f.in(sid).CreateScopedWebhook(ctx, conv, voiceml.CreateScopedWebhookRequest(p))
	return &voiceml.ConversationsV1ServiceConversationScopedWebhook{Sid: strp("WH")}, err
}
func (f *fakeConvServiceDest) UpdateServiceConfiguration(_ context.Context, sid string, p voiceml.UpdateServiceConfigurationRequest) (*voiceml.ConversationsV1ServiceConfiguration, error) {
	f.in(sid).calls = append(f.in(sid).calls, "UpdateServiceConfiguration")
	f.configs[sid] = p
	return nil, f.updateErr
}
func (f *fakeConvServiceDest) UpdateServiceNotification(_ context.Context, sid string, p voiceml.UpdateServiceNotificationRequest) (*voiceml.ConversationsV1ServiceNotification, error) {
	f.in(sid)
	f.notifications[sid] = p
	return nil, f.updateErr
}
func (f *fakeConvServiceDest) UpdateServiceWebhookConfiguration(_ context.Context, sid string, p voiceml.UpdateServiceWebhookConfigurationRequest) (*voiceml.ConversationsV1ServiceWebhookConfiguration, error) {
	f.in(sid)
	f.webhooks[sid] = p
	return nil, f.updateErr
}

func runConvServices(src convServiceSource, dst convServiceDest, pager messagingPager, opts Options) (Result, error) {
	return migrateConversationServices(context.Background(), src, dst, convClients{
		msgSrc: fakeMsgSource{}, msgDst: &fakeMsgDest{}, pager: pager,
	}, opts)
}

// --- tests ---

func voicemlService(sid, name string) voiceml.ConversationsV1ChatService {
	return voiceml.ConversationsV1ChatService{Sid: &sid, FriendlyName: &name}
}

// fullConvServiceSource has a default Service, whose content must be left to
// Conversations, and the Service "Shop" with one of everything.
func fullConvServiceSource() fakeConvServiceSource {
	shop := fullConvSource()
	shop.services, shop.configuration, shop.configWebhook, shop.configAddrs = nil, nil, nil, nil
	shop.conversations = append(shop.conversations, twconv.ConversationsV1Conversation{Sid: strp("CH3"), UniqueName: strp("old"), State: strp("closed")})
	return fakeConvServiceSource{
		fakeConvSource: fakeConvSource{
			services: []twconv.ConversationsV1Service{
				{Sid: strp("ISdef"), FriendlyName: strp("Default")}, {Sid: strp("ISshop"), FriendlyName: strp("Shop")},
			},
			configuration: &twconv.ConversationsV1Configuration{DefaultChatServiceSid: strp("ISdef")},
		},
		content: map[string]fakeConvSource{"ISdef": fullConvSource(), "ISshop": shop},
		configs: map[string]twconv.ConversationsV1ServiceConfiguration{"ISshop": {
			DefaultConversationRoleSid: strp("RLold"), DefaultConversationCreatorRoleSid: strp("RLold"),
			DefaultChatServiceRoleSid: strp("RLold"), ReachabilityEnabled: voiceml.Bool(true),
		}},
		notification: twconv.ConversationsV1ServiceNotification{
			LogEnabled: voiceml.Bool(true),
			NewMessage: jsonObject(map[string]any{
				"enabled": true, "template": "new", "sound": "ping", "badge_count_enabled": false,
				"with_media": map[string]any{"enabled": true, "template": "media"},
			}),
			AddedToConversation:     jsonObject(map[string]any{"enabled": false, "template": "added", "sound": "a"}),
			RemovedFromConversation: jsonObject(map[string]any{"enabled": true, "template": "", "sound": "r"}),
		},
		webhook: twconv.ConversationsV1ServiceWebhookConfiguration{
			PreWebhookUrl: strp(""), PostWebhookUrl: strp("https://example.com/post"), Method: strp("POST"), Filters: &[]string{"onMessageAdded"},
		},
	}
}

func TestMigrateConversationServices_FullSuccess(t *testing.T) {
	def, shop := &fakeConvDest{}, &fakeConvDest{}
	dst := newFakeConvServiceDest(t, map[string]*fakeConvDest{"IS1": def, "IS2": shop}, voicemlService("IS1", "Default"), voicemlService("IS2", "Shop"))
	res, err := runConvServices(fullConvServiceSource(), dst, jsonPager{}, Options{})
	if err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if res.HasFailures() {
		t.Errorf("expected no failures, got %+v", res.Items)
	}

	if len(dst.calls) != 0 {
		t.Errorf("written to the account's default scope: %v", dst.calls)
	}
	if want := []string{"CreateRole", "UpdateServiceConfiguration"}; !slices.Equal(def.calls, want) {
		t.Errorf("default service writes = %v, want %v", def.calls, want)
	}
	for name, c := range map[string]struct{ got, want any }{
		"roles": {shop.createdRoles, []voiceml.CreateRoleRequest{{FriendlyName: "admin", Type: "conversation", Permission: []string{"sendMessage"}}}},
		"users": {shop.createdUsers, []voiceml.CreateUserRequest{{Identity: "alice", FriendlyName: strp("Alice"), RoleSid: strp("RLnew")}}},
		"conversations": {shop.createdConversations, []voiceml.CreateConversationRequest{
			{UniqueName: strp("old")}, {UniqueName: strp("support")}, {FriendlyName: strp("texts")},
		}},
		"states": {shop.updatedConversations, map[string]voiceml.UpdateConversationRequest{"new:old": {State: strp("closed")}}},
		"participants": {shop.createdParticipants, map[string][]voiceml.CreateParticipantRequest{
			"new:support": {{Identity: strp("alice"), RoleSid: strp("RLnew")}},
			"new:texts":   {{MessagingBindingAddress: strp("+15551234567"), MessagingBindingProxyAddress: strp("+15559876543")}},
		}},
		// None in "texts": VoiceML would send them.
		"messages": {shop.createdMessages, map[string][]voiceml.CreateMessageRequest{"new:support": {{Author: strp("alice"), Body: strp("hi")}}}},
		"webhooks": {shop.createdWebhooks, map[string][]voiceml.CreateScopedWebhookRequest{
			"new:support": {{Target: "webhook", ConfigurationURL: strp("https://example.com/hook"), ConfigurationMethod: strp("POST"), ConfigurationFilters: []string{"onMessageAdded"}}},
		}},
		"configuration": {dst.configs["IS2"], voiceml.UpdateServiceConfigurationRequest{
			DefaultChatServiceRoleSid: strp("RLnew"), DefaultConversationCreatorRoleSid: strp("RLnew"),
			DefaultConversationRoleSid: strp("RLnew"), ReachabilityEnabled: voiceml.Bool(true),
		}},
		"notification": {dst.notifications["IS2"], voiceml.UpdateServiceNotificationRequest{
			LogEnabled:        voiceml.Bool(true),
			NewMessageEnabled: voiceml.Bool(true), NewMessageTemplate: strp("new"), NewMessageSound: strp("ping"), NewMessageBadgeCountEnabled: voiceml.Bool(false),
			NewMessageWithMediaEnabled: voiceml.Bool(true), NewMessageWithMediaTemplate: strp("media"),
			AddedToConversationEnabled: voiceml.Bool(false), AddedToConversationTemplate: strp("added"), AddedToConversationSound: strp("a"),
			RemovedFromConversationEnabled: voiceml.Bool(true), RemovedFromConversationSound: strp("r"),
		}},
		"webhook configuration": {dst.webhooks["IS2"], voiceml.UpdateServiceWebhookConfigurationRequest{
			PostWebhookURL: strp("https://example.com/post"), Method: strp("POST"), Filters: []string{"onMessageAdded"},
		}},
	} {
		if !reflect.DeepEqual(c.got, c.want) {
			t.Errorf("%s = %+v, want %+v", name, c.got, c.want)
		}
	}
	wantItem(t, res, "[Shop] messages (texts)", StatusSkipped, "SMS")
	wantItem(t, res, "[Default] role admin", StatusCreated, "")
}

func TestMigrateConversationServices_ReadsEveryPage(t *testing.T) {
	src := fullConvServiceSource()
	shop := src.content["ISshop"]
	shop.conversations = shop.conversations[:1]
	src.content["ISshop"], src.services = shop, src.services[1:]
	there := &fakeConvDest{meta: nextMeta("p2")}
	dst := newFakeConvServiceDest(t, map[string]*fakeConvDest{"IS2": there})
	dst.meta = nextMeta("services2")
	res, err := runConvServices(src, dst, jsonPager{
		"services2": `{"services": [{"sid":"IS2","friendly_name":"Shop"}]}`,
		"p2": `{
			"roles": [{"sid":"RL1","friendly_name":"admin","type":"conversation"}],
			"users": [{"identity":"alice"}],
			"conversations": [{"sid":"CHthere","unique_name":"support"}],
			"participants": [{"identity":"alice"}],
			"messages": [{"sid":"IM1"}],
			"webhooks": [{"target":"webhook","configuration":{"url":"https://example.com/hook"}}]
		}`,
	}, Options{})
	if err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if want := []string{"UpdateServiceConfiguration"}; !slices.Equal(there.calls, want) {
		t.Errorf("writes = %v, want %v", there.calls, want)
	}
	if res.Count(StatusSkipped) != 6 || res.HasFailures() {
		t.Errorf("expected 6 skipped items, got %+v", res.Items)
	}
}

// TestMigrateConversationServices_ExistingContent has everything on VoiceML on
// the first page, including an SMS participant that Twilio does not have.
func TestMigrateConversationServices_ExistingContent(t *testing.T) {
	src := fullConvServiceSource()
	shop := src.content["ISshop"]
	shop.conversations = shop.conversations[:1]
	src.content["ISshop"], src.services = shop, src.services[1:]
	there := &fakeConvDest{
		existingRoles:         []voiceml.ConversationsV1Role{{Sid: strp("RL1"), FriendlyName: strp("admin"), Type: "conversation"}},
		existingUsers:         []voiceml.ConversationsV1User{{Identity: strp("alice")}},
		existingConversations: []voiceml.ConversationsV1Conversation{{Sid: strp("CHthere"), UniqueName: strp("support")}},
		existingParticipants: map[string][]voiceml.ConversationsV1ConversationParticipant{"CHthere": {
			{Identity: strp("alice")}, {MessagingBinding: map[string]any{"address": "+15551234567"}},
		}},
		existingWebhooks: map[string][]voiceml.ConversationsV1ConversationScopedWebhook{"CHthere": {
			{Target: strp("webhook"), Configuration: map[string]any{"url": "https://example.com/hook"}},
		}},
	}
	dst := newFakeConvServiceDest(t, map[string]*fakeConvDest{"IS2": there}, voicemlService("IS2", "Shop"))
	res, err := runConvServices(src, dst, jsonPager{}, Options{})
	if err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if want := []string{"UpdateServiceConfiguration"}; !slices.Equal(there.calls, want) {
		t.Errorf("writes = %v, want %v", there.calls, want)
	}
	wantItem(t, res, "[Shop] messages (support)", StatusSkipped, "not migrated")

	// Without that participant the count of messages decides.
	there.existingParticipants = nil
	there.existingMessages = map[string][]voiceml.ConversationsV1ConversationMessage{"CHthere": {{Sid: strp("IM1")}}}
	if res, err = runConvServices(src, dst, jsonPager{}, Options{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	wantItem(t, res, "[Shop] messages (support)", StatusSkipped, "already present on VoiceML")
}

func TestMigrateConversationServices_DryRunOfPlannedService(t *testing.T) {
	// No Service exists on VoiceML, so any scoped call fails the test.
	dst := newFakeConvServiceDest(t, nil)
	res, err := runConvServices(fullConvServiceSource(), dst, jsonPager{}, Options{DryRun: true})
	if err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if len(dst.calls) != 0 {
		t.Errorf("dry run must not write: %v", dst.calls)
	}
	for _, id := range []string{
		"role admin", "configuration", "user alice", "conversation old", "conversation support", "participant alice (support)",
		"messages (support)", "webhook webhook https://example.com/hook (support)", "conversation texts",
		"participant +15551234567 (texts)", "notification", "webhook-configuration",
	} {
		wantItem(t, res, "[Shop] "+id, StatusPlanned, "")
	}
}

func TestMigrateConversationServices_UnmatchedServiceFails(t *testing.T) {
	src := fullConvServiceSource()
	src.services = append(src.services, twconv.ConversationsV1Service{Sid: strp("IS4"), FriendlyName: strp("Shop")},
		twconv.ConversationsV1Service{Sid: strp("IS5"), FriendlyName: strp("Missing")})
	dst := newFakeConvServiceDest(t, map[string]*fakeConvDest{"IS1": {}}, voicemlService("IS1", "Default"), voicemlService("IS2", "Shop"))
	res, err := runConvServices(src, dst, jsonPager{}, Options{})
	if err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if res.Count(StatusFailed) != 3 {
		t.Errorf("want both services named Shop and the missing one to fail, got %+v", res.Items)
	}
	wantItem(t, res, "service Missing", StatusFailed, "migrate conversations first")
	if len(dst.calls) != 0 {
		t.Errorf("services must not be created here: %v", dst.calls)
	}
}

func TestMigrateConversationServices_WriteErrors(t *testing.T) {
	boom := errors.New("boom")
	src := fullConvServiceSource()
	src.services = src.services[1:]
	run := func(shop *fakeConvDest, updateErr error) (Result, *fakeConvServiceDest) {
		t.Helper()
		dst := newFakeConvServiceDest(t, map[string]*fakeConvDest{"IS2": shop}, voicemlService("IS2", "Shop"))
		dst.updateErr = updateErr
		res, err := runConvServices(src, dst, jsonPager{}, Options{})
		if err != nil {
			t.Fatalf("migrate: %v", err)
		}
		return res, dst
	}

	res, _ := run(&fakeConvDest{createUserErr: boom, createParticipantErr: boom, createMessageErr: boom, createWebhookErr: boom, updateConvErr: boom}, boom)
	for _, id := range []string{
		"configuration", "notification", "webhook-configuration", "user alice", "participant alice (support)", "message 0 (support)",
		"webhook webhook https://example.com/hook (support)", "state of conversation old",
	} {
		wantItem(t, res, "[Shop] "+id, StatusFailed, "boom")
	}

	res, dst := run(&fakeConvDest{createRoleErr: boom, createConvErr: boom}, nil)
	wantItem(t, res, "[Shop] conversation support", StatusFailed, "boom")
	it := itemOf(t, res, "[Shop] configuration")
	if it.Status != StatusFailed || strings.Count(it.Detail, "role RLold has no match on VoiceML") != 3 {
		t.Errorf("configuration should fail naming its three roles, got %+v", it)
	}
	if len(dst.configs) != 0 {
		t.Errorf("configuration applied without its roles: %+v", dst.configs)
	}
}

func TestMigrateConversationServices_ReadErrors(t *testing.T) {
	x := errors.New("x")
	inShop := func(set func(*fakeConvSource)) func(*fakeConvServiceSource, *fakeConvServiceDest) {
		return func(s *fakeConvServiceSource, _ *fakeConvServiceDest) {
			shop := s.content["ISshop"]
			set(&shop)
			s.content["ISshop"] = shop
		}
	}
	for name, breakIt := range map[string]func(*fakeConvServiceSource, *fakeConvServiceDest){
		"twilio services":              func(s *fakeConvServiceSource, _ *fakeConvServiceDest) { s.serviceErr = x },
		"voiceml services":             func(_ *fakeConvServiceSource, d *fakeConvServiceDest) { d.listServiceErr = x },
		"twilio account configuration": func(s *fakeConvServiceSource, _ *fakeConvServiceDest) { s.configErr = x },
		"twilio configuration":         func(s *fakeConvServiceSource, _ *fakeConvServiceDest) { s.configurationErr = x },
		"twilio notification":          func(s *fakeConvServiceSource, _ *fakeConvServiceDest) { s.notificationErr = x },
		"twilio webhook configuration": func(s *fakeConvServiceSource, _ *fakeConvServiceDest) { s.webhookConfigErr = x },
		"twilio roles":                 inShop(func(s *fakeConvSource) { s.roleErr = x }),
		"twilio users":                 inShop(func(s *fakeConvSource) { s.userErr = x }),
		"twilio conversations":         inShop(func(s *fakeConvSource) { s.conversationErr = x }),
		"twilio participants":          inShop(func(s *fakeConvSource) { s.participantErr = x }),
		"twilio messages":              inShop(func(s *fakeConvSource) { s.messageErr = x }),
		"twilio webhooks":              inShop(func(s *fakeConvSource) { s.webhookErr = x }),
		"voiceml roles":                func(_ *fakeConvServiceSource, d *fakeConvServiceDest) { d.in("IS2").listRoleErr = x },
		"voiceml users":                func(_ *fakeConvServiceSource, d *fakeConvServiceDest) { d.in("IS2").listUserErr = x },
		"voiceml conversations":        func(_ *fakeConvServiceSource, d *fakeConvServiceDest) { d.in("IS2").listConvErr = x },
		"voiceml participants":         func(_ *fakeConvServiceSource, d *fakeConvServiceDest) { d.in("IS2").listParticipantErr = x },
		"voiceml messages":             func(_ *fakeConvServiceSource, d *fakeConvServiceDest) { d.in("IS2").listMessageErr = x },
		"voiceml webhooks":             func(_ *fakeConvServiceSource, d *fakeConvServiceDest) { d.in("IS2").listWebhookErr = x },
	} {
		t.Run(name, func(t *testing.T) {
			src := fullConvServiceSource()
			dst := newFakeConvServiceDest(t, map[string]*fakeConvDest{"IS1": {}, "IS2": {}}, voicemlService("IS1", "Default"), voicemlService("IS2", "Shop"))
			breakIt(&src, dst)
			if _, err := runConvServices(src, dst, jsonPager{}, Options{}); !errors.Is(err, x) {
				t.Errorf("err = %v, want x", err)
			}
		})
	}

	_, err := migrateConversationServices(context.Background(), fullConvServiceSource(), newFakeConvServiceDest(t, nil),
		convClients{msgSrc: fakeMsgSource{err: x}, msgDst: &fakeMsgDest{}, pager: jsonPager{}}, Options{})
	if !errors.Is(err, x) {
		t.Errorf("twilio messaging services: err = %v, want x", err)
	}
}

func TestConversationServices_Migrate(t *testing.T) {
	clients, cleanup := newWiringTestClients(t)
	defer cleanup()
	res, err := ConversationServices{}.Migrate(context.Background(), clients, Options{})
	if err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	if res.Resource != (ConversationServices{}).Name() || len(res.Items) != 0 {
		t.Errorf("an empty account should give an empty %q result, got %+v", ConversationServices{}.Name(), res)
	}
}

func TestNotificationFields_MissingOrMistyped(t *testing.T) {
	m := map[string]any{"enabled": "true", "template": 1}
	for _, field := range []string{"enabled", "absent"} {
		if got := boolField(m, field); got != nil {
			t.Errorf("boolField(%q) = %v, want nil", field, *got)
		}
	}
	for _, field := range []string{"template", "absent"} {
		if got := textField(m, field); got != nil {
			t.Errorf("textField(%q) = %q, want nil", field, *got)
		}
	}
}
