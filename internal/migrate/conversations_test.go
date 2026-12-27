package migrate

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	twconv "github.com/twilio/twilio-go/rest/conversations/v1"
	twmsg "github.com/twilio/twilio-go/rest/messaging/v1"
	voiceml "github.com/voicetel/voiceml-go-sdk"
)

// --- fakes ---

type fakeConvSource struct {
	services      []twconv.ConversationsV1Service
	roles         []twconv.ConversationsV1Role
	users         []twconv.ConversationsV1User
	conversations []twconv.ConversationsV1Conversation
	participants  map[string][]twconv.ConversationsV1ConversationParticipant
	messages      map[string][]twconv.ConversationsV1ConversationMessage
	webhooks      map[string][]twconv.ConversationsV1ConversationScopedWebhook
	configAddrs   []twconv.ConversationsV1ConfigurationAddress
	configuration *twconv.ConversationsV1Configuration
	configWebhook *twconv.ConversationsV1ConfigurationWebhook

	serviceErr, roleErr, userErr, conversationErr, participantErr,
	messageErr, webhookErr, configAddrErr, configErr, configWebhookErr error
}

func (f fakeConvSource) ListService(*twconv.ListServiceParams) ([]twconv.ConversationsV1Service, error) {
	if f.serviceErr != nil {
		return nil, f.serviceErr
	}
	return f.services, nil
}
func (f fakeConvSource) ListRole(*twconv.ListRoleParams) ([]twconv.ConversationsV1Role, error) {
	if f.roleErr != nil {
		return nil, f.roleErr
	}
	return f.roles, nil
}
func (f fakeConvSource) ListUser(*twconv.ListUserParams) ([]twconv.ConversationsV1User, error) {
	if f.userErr != nil {
		return nil, f.userErr
	}
	return f.users, nil
}
func (f fakeConvSource) ListConversation(*twconv.ListConversationParams) ([]twconv.ConversationsV1Conversation, error) {
	if f.conversationErr != nil {
		return nil, f.conversationErr
	}
	return f.conversations, nil
}
func (f fakeConvSource) ListConversationParticipant(sid string, _ *twconv.ListConversationParticipantParams) ([]twconv.ConversationsV1ConversationParticipant, error) {
	if f.participantErr != nil {
		return nil, f.participantErr
	}
	return f.participants[sid], nil
}
func (f fakeConvSource) ListConversationMessage(sid string, _ *twconv.ListConversationMessageParams) ([]twconv.ConversationsV1ConversationMessage, error) {
	if f.messageErr != nil {
		return nil, f.messageErr
	}
	return f.messages[sid], nil
}
func (f fakeConvSource) ListConversationScopedWebhook(sid string, _ *twconv.ListConversationScopedWebhookParams) ([]twconv.ConversationsV1ConversationScopedWebhook, error) {
	if f.webhookErr != nil {
		return nil, f.webhookErr
	}
	return f.webhooks[sid], nil
}
func (f fakeConvSource) ListConfigurationAddress(*twconv.ListConfigurationAddressParams) ([]twconv.ConversationsV1ConfigurationAddress, error) {
	if f.configAddrErr != nil {
		return nil, f.configAddrErr
	}
	return f.configAddrs, nil
}
func (f fakeConvSource) FetchConfiguration() (*twconv.ConversationsV1Configuration, error) {
	if f.configErr != nil {
		return nil, f.configErr
	}
	if f.configuration != nil {
		return f.configuration, nil
	}
	return &twconv.ConversationsV1Configuration{}, nil
}
func (f fakeConvSource) FetchConfigurationWebhook() (*twconv.ConversationsV1ConfigurationWebhook, error) {
	if f.configWebhookErr != nil {
		return nil, f.configWebhookErr
	}
	if f.configWebhook != nil {
		return f.configWebhook, nil
	}
	return &twconv.ConversationsV1ConfigurationWebhook{}, nil
}

type fakeConvDest struct {
	existingServices      []voiceml.ConversationsV1ChatService
	existingRoles         []voiceml.ConversationsV1Role
	existingUsers         []voiceml.ConversationsV1User
	existingConversations []voiceml.ConversationsV1Conversation
	existingParticipants  map[string][]voiceml.ConversationsV1ConversationParticipant
	existingMessages      map[string][]voiceml.ConversationsV1ConversationMessage
	existingWebhooks      map[string][]voiceml.ConversationsV1ConversationScopedWebhook
	existingConfigAddrs   []voiceml.ConversationsV1ConfigAddress

	createdServices      []voiceml.CreateServiceRequest
	createdRoles         []voiceml.CreateRoleRequest
	createdUsers         []voiceml.CreateUserRequest
	createdConversations []voiceml.CreateConversationRequest
	createdParticipants  map[string][]voiceml.CreateParticipantRequest
	createdMessages      map[string][]voiceml.CreateMessageRequest
	createdWebhooks      map[string][]voiceml.CreateScopedWebhookRequest
	createdConfigAddrs   []voiceml.CreateConfigAddressRequest
	updatedConfig        *voiceml.UpdateConfigurationRequest
	updatedConfigWebhook *voiceml.UpdateConfigurationWebhookRequest
	updatedConversations map[string]voiceml.UpdateConversationRequest

	configuration voiceml.ConversationsV1Configuration
	// meta is returned with the first page of every list.
	meta voiceml.VoiceV1Meta
	// messagesBeforeErr is how many messages are created before
	// createMessageErr applies.
	messagesBeforeErr int
	// calls names the write calls in order.
	calls []string

	listServiceErr, createServiceErr,
	listRoleErr, createRoleErr,
	listUserErr, createUserErr,
	listConvErr, createConvErr, updateConvErr,
	listParticipantErr, createParticipantErr,
	listMessageErr, createMessageErr,
	listWebhookErr, createWebhookErr,
	listConfigAddrErr, createConfigAddrErr,
	fetchConfigErr, updateConfigErr,
	updateConfigWebhookErr error
}

func (f *fakeConvDest) ListServices(context.Context, voiceml.V1PageParams) (*voiceml.ConversationsV1ChatServiceList, error) {
	if f.listServiceErr != nil {
		return nil, f.listServiceErr
	}
	return &voiceml.ConversationsV1ChatServiceList{Services: f.existingServices, Meta: f.meta}, nil
}
func (f *fakeConvDest) CreateService(_ context.Context, p voiceml.CreateServiceRequest) (*voiceml.ConversationsV1ChatService, error) {
	f.calls = append(f.calls, "CreateService")
	if f.createServiceErr != nil {
		return nil, f.createServiceErr
	}
	f.createdServices = append(f.createdServices, p)
	return &voiceml.ConversationsV1ChatService{Sid: strp("CHnew"), FriendlyName: &p.FriendlyName}, nil
}
func (f *fakeConvDest) ListRoles(context.Context, voiceml.V1PageParams) (*voiceml.ConversationsV1RoleList, error) {
	if f.listRoleErr != nil {
		return nil, f.listRoleErr
	}
	return &voiceml.ConversationsV1RoleList{Roles: f.existingRoles, Meta: f.meta}, nil
}
func (f *fakeConvDest) CreateRole(_ context.Context, p voiceml.CreateRoleRequest) (*voiceml.ConversationsV1Role, error) {
	f.calls = append(f.calls, "CreateRole")
	if f.createRoleErr != nil {
		return nil, f.createRoleErr
	}
	f.createdRoles = append(f.createdRoles, p)
	return &voiceml.ConversationsV1Role{Sid: strp("RLnew"), FriendlyName: &p.FriendlyName}, nil
}
func (f *fakeConvDest) ListUsers(context.Context, voiceml.V1PageParams) (*voiceml.ConversationsV1UserList, error) {
	if f.listUserErr != nil {
		return nil, f.listUserErr
	}
	return &voiceml.ConversationsV1UserList{Users: f.existingUsers, Meta: f.meta}, nil
}
func (f *fakeConvDest) CreateUser(_ context.Context, p voiceml.CreateUserRequest) (*voiceml.ConversationsV1User, error) {
	f.calls = append(f.calls, "CreateUser")
	if f.createUserErr != nil {
		return nil, f.createUserErr
	}
	f.createdUsers = append(f.createdUsers, p)
	return &voiceml.ConversationsV1User{Sid: strp("USnew"), Identity: &p.Identity}, nil
}
func (f *fakeConvDest) ListConversations(context.Context, voiceml.V1PageParams) (*voiceml.ConversationsV1ConversationList, error) {
	if f.listConvErr != nil {
		return nil, f.listConvErr
	}
	return &voiceml.ConversationsV1ConversationList{Conversations: f.existingConversations, Meta: f.meta}, nil
}
func (f *fakeConvDest) CreateConversation(_ context.Context, p voiceml.CreateConversationRequest) (*voiceml.ConversationsV1Conversation, error) {
	f.calls = append(f.calls, "CreateConversation")
	if f.createConvErr != nil {
		return nil, f.createConvErr
	}
	f.createdConversations = append(f.createdConversations, p)
	return &voiceml.ConversationsV1Conversation{Sid: strp("new:" + deref(p.UniqueName) + deref(p.FriendlyName)), FriendlyName: p.FriendlyName, UniqueName: p.UniqueName}, nil
}
func (f *fakeConvDest) UpdateConversation(_ context.Context, convSid string, p voiceml.UpdateConversationRequest) (*voiceml.ConversationsV1Conversation, error) {
	f.calls = append(f.calls, "UpdateConversation")
	if f.updateConvErr != nil {
		return nil, f.updateConvErr
	}
	if f.updatedConversations == nil {
		f.updatedConversations = map[string]voiceml.UpdateConversationRequest{}
	}
	f.updatedConversations[convSid] = p
	return &voiceml.ConversationsV1Conversation{Sid: &convSid}, nil
}
func (f *fakeConvDest) ListParticipants(_ context.Context, convSid string, _ voiceml.V1PageParams) (*voiceml.ConversationsV1ConversationParticipantList, error) {
	if f.listParticipantErr != nil {
		return nil, f.listParticipantErr
	}
	return &voiceml.ConversationsV1ConversationParticipantList{Participants: f.existingParticipants[convSid], Meta: f.meta}, nil
}
func (f *fakeConvDest) CreateParticipant(_ context.Context, convSid string, p voiceml.CreateParticipantRequest) (*voiceml.ConversationsV1ConversationParticipant, error) {
	f.calls = append(f.calls, "CreateParticipant")
	if f.createParticipantErr != nil {
		return nil, f.createParticipantErr
	}
	if f.createdParticipants == nil {
		f.createdParticipants = map[string][]voiceml.CreateParticipantRequest{}
	}
	f.createdParticipants[convSid] = append(f.createdParticipants[convSid], p)
	return &voiceml.ConversationsV1ConversationParticipant{Sid: strp("PTnew")}, nil
}
func (f *fakeConvDest) ListMessages(_ context.Context, convSid string, _ voiceml.V1PageParams) (*voiceml.ConversationsV1ConversationMessageList, error) {
	if f.listMessageErr != nil {
		return nil, f.listMessageErr
	}
	return &voiceml.ConversationsV1ConversationMessageList{Messages: f.existingMessages[convSid], Meta: f.meta}, nil
}
func (f *fakeConvDest) CreateMessage(_ context.Context, convSid string, p voiceml.CreateMessageRequest) (*voiceml.ConversationsV1ConversationMessage, error) {
	f.calls = append(f.calls, "CreateMessage")
	if f.createMessageErr != nil && len(f.createdMessages[convSid]) >= f.messagesBeforeErr {
		return nil, f.createMessageErr
	}
	if f.createdMessages == nil {
		f.createdMessages = map[string][]voiceml.CreateMessageRequest{}
	}
	f.createdMessages[convSid] = append(f.createdMessages[convSid], p)
	return &voiceml.ConversationsV1ConversationMessage{Sid: strp("MSnew")}, nil
}
func (f *fakeConvDest) ListScopedWebhooks(_ context.Context, convSid string, _ voiceml.V1PageParams) (*voiceml.ConversationsV1ConversationScopedWebhookList, error) {
	if f.listWebhookErr != nil {
		return nil, f.listWebhookErr
	}
	return &voiceml.ConversationsV1ConversationScopedWebhookList{Webhooks: f.existingWebhooks[convSid], Meta: f.meta}, nil
}
func (f *fakeConvDest) CreateScopedWebhook(_ context.Context, convSid string, p voiceml.CreateScopedWebhookRequest) (*voiceml.ConversationsV1ConversationScopedWebhook, error) {
	f.calls = append(f.calls, "CreateScopedWebhook")
	if f.createWebhookErr != nil {
		return nil, f.createWebhookErr
	}
	if f.createdWebhooks == nil {
		f.createdWebhooks = map[string][]voiceml.CreateScopedWebhookRequest{}
	}
	f.createdWebhooks[convSid] = append(f.createdWebhooks[convSid], p)
	return &voiceml.ConversationsV1ConversationScopedWebhook{Sid: strp("WHnew")}, nil
}
func (f *fakeConvDest) ListConfigAddresses(context.Context, voiceml.V1PageParams) (*voiceml.ConversationsV1ConfigAddressList, error) {
	if f.listConfigAddrErr != nil {
		return nil, f.listConfigAddrErr
	}
	return &voiceml.ConversationsV1ConfigAddressList{AddressConfigurations: f.existingConfigAddrs, Meta: f.meta}, nil
}
func (f *fakeConvDest) CreateConfigAddress(_ context.Context, p voiceml.CreateConfigAddressRequest) (*voiceml.ConversationsV1ConfigAddress, error) {
	f.calls = append(f.calls, "CreateConfigAddress")
	if f.createConfigAddrErr != nil {
		return nil, f.createConfigAddrErr
	}
	f.createdConfigAddrs = append(f.createdConfigAddrs, p)
	return &voiceml.ConversationsV1ConfigAddress{Sid: strp("IGnew")}, nil
}
func (f *fakeConvDest) FetchConfiguration(context.Context) (*voiceml.ConversationsV1Configuration, error) {
	if f.fetchConfigErr != nil {
		return nil, f.fetchConfigErr
	}
	return &f.configuration, nil
}
func (f *fakeConvDest) UpdateConfiguration(_ context.Context, p voiceml.UpdateConfigurationRequest) (*voiceml.ConversationsV1Configuration, error) {
	f.calls = append(f.calls, "UpdateConfiguration")
	if f.updateConfigErr != nil {
		return nil, f.updateConfigErr
	}
	f.updatedConfig = &p
	return &voiceml.ConversationsV1Configuration{}, nil
}
func (f *fakeConvDest) UpdateConfigurationWebhook(_ context.Context, p voiceml.UpdateConfigurationWebhookRequest) (*voiceml.ConversationsV1ConfigurationWebhook, error) {
	f.calls = append(f.calls, "UpdateConfigurationWebhook")
	if f.updateConfigWebhookErr != nil {
		return nil, f.updateConfigWebhookErr
	}
	f.updatedConfigWebhook = &p
	return &voiceml.ConversationsV1ConfigurationWebhook{}, nil
}

// runConv migrates src to dst, with no messaging services on either side and no
// list longer than one page.
func runConv(src conversationsSource, dst *fakeConvDest, opts Options) (Result, error) {
	return migrateConversations(context.Background(), convClients{
		src: src, dst: dst, msgSrc: fakeMsgSource{}, msgDst: &fakeMsgDest{}, pager: jsonPager{},
	}, opts)
}

func mustRunConv(t *testing.T, src conversationsSource, dst *fakeConvDest, opts Options) Result {
	t.Helper()
	res, err := runConv(src, dst, opts)
	if err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return res
}

// itemOf returns the item with the ID, which must be there exactly once.
func itemOf(t *testing.T, res Result, id string) ItemResult {
	t.Helper()
	var found []ItemResult
	for _, it := range res.Items {
		if it.ID == id {
			found = append(found, it)
		}
	}
	if len(found) != 1 {
		t.Fatalf("%d item(s) %q, want one, in %+v", len(found), id, res.Items)
	}
	return found[0]
}

func wantItem(t *testing.T, res Result, id string, status ItemStatus, detail string) {
	t.Helper()
	it := itemOf(t, res, id)
	if it.Status != status || !strings.Contains(it.Detail, detail) {
		t.Errorf("item %q = %s %q, want %s with detail containing %q", id, it.Status, it.Detail, status, detail)
	}
}

func jsonObject(m map[string]any) *interface{} {
	v := interface{}(m)
	return &v
}

func smsParticipant(address, proxy string) twconv.ConversationsV1ConversationParticipant {
	return twconv.ConversationsV1ConversationParticipant{
		MessagingBinding: jsonObject(map[string]any{"type": "sms", "address": address, "proxy_address": proxy}),
	}
}

// fullConvSource is an account with one of everything. "support" is a chat
// conversation, "texts" has an SMS participant.
func fullConvSource() fakeConvSource {
	return fakeConvSource{
		services: []twconv.ConversationsV1Service{{Sid: strp("ISold"), FriendlyName: strp("Default Conversations Service")}},
		roles:    []twconv.ConversationsV1Role{{Sid: strp("RLold"), FriendlyName: strp("admin"), Type: strp("conversation"), Permissions: &[]string{"sendMessage"}}},
		users:    []twconv.ConversationsV1User{{Identity: strp("alice"), FriendlyName: strp("Alice"), RoleSid: strp("RLold")}},
		conversations: []twconv.ConversationsV1Conversation{
			{Sid: strp("CH1"), UniqueName: strp("support"), State: strp("active")},
			{Sid: strp("CH2"), FriendlyName: strp("texts")},
		},
		participants: map[string][]twconv.ConversationsV1ConversationParticipant{
			"CH1": {{Identity: strp("alice"), RoleSid: strp("RLold")}},
			"CH2": {smsParticipant("+15551234567", "+15559876543")},
		},
		messages: map[string][]twconv.ConversationsV1ConversationMessage{
			"CH1": {{Author: strp("alice"), Body: strp("hi")}},
			"CH2": {{Author: strp("+15551234567"), Body: strp("hello")}},
		},
		webhooks: map[string][]twconv.ConversationsV1ConversationScopedWebhook{
			"CH1": {{Target: strp("webhook"), Configuration: jsonObject(map[string]any{
				"url": "https://example.com/hook", "method": "POST", "filters": []any{"onMessageAdded"},
			})}},
		},
		configAddrs: []twconv.ConversationsV1ConfigurationAddress{{
			Type: strp("sms"), Address: strp("+15559876543"), FriendlyName: strp("Main line"), AddressCountry: strp("US"),
			AutoCreation: jsonObject(map[string]any{"enabled": true, "type": "default", "conversation_service_sid": "ISold"}),
		}},
		configuration: &twconv.ConversationsV1Configuration{
			DefaultChatServiceSid: strp("ISold"),
			DefaultInactiveTimer:  strp("PT1H"),
			DefaultClosedTimer:    strp(""),
		},
		configWebhook: &twconv.ConversationsV1ConfigurationWebhook{
			Method:         strp("POST"),
			Filters:        &[]string{"onMessageAdded"},
			PreWebhookUrl:  strp(""),
			PostWebhookUrl: strp("https://example.com/post"),
			Target:         strp("webhook"),
		},
	}
}

func TestMigrateConversations_FullSuccess(t *testing.T) {
	dst := &fakeConvDest{}
	res := mustRunConv(t, fullConvSource(), dst, Options{})
	if res.HasFailures() {
		t.Errorf("expected no failures, got %+v", res.Items)
	}

	for name, c := range map[string]struct{ got, want any }{
		"services": {dst.createdServices, []voiceml.CreateServiceRequest{{FriendlyName: "Default Conversations Service"}}},
		"configuration": {dst.updatedConfig, &voiceml.UpdateConfigurationRequest{
			DefaultChatServiceSid: strp("CHnew"), DefaultInactiveTimer: strp("PT1H"),
		}},
		"configuration webhook": {dst.updatedConfigWebhook, &voiceml.UpdateConfigurationWebhookRequest{
			Method: strp("POST"), Filters: []string{"onMessageAdded"}, PostWebhookURL: strp("https://example.com/post"), Target: strp("webhook"),
		}},
		"roles": {dst.createdRoles, []voiceml.CreateRoleRequest{{FriendlyName: "admin", Type: "conversation", Permission: []string{"sendMessage"}}}},
		"users": {dst.createdUsers, []voiceml.CreateUserRequest{{Identity: "alice", FriendlyName: strp("Alice"), RoleSid: strp("RLnew")}}},
		"conversations": {dst.createdConversations, []voiceml.CreateConversationRequest{
			{UniqueName: strp("support")}, {FriendlyName: strp("texts")},
		}},
		"participants": {dst.createdParticipants, map[string][]voiceml.CreateParticipantRequest{
			"new:support": {{Identity: strp("alice"), RoleSid: strp("RLnew")}},
			"new:texts":   {{MessagingBindingAddress: strp("+15551234567"), MessagingBindingProxyAddress: strp("+15559876543")}},
		}},
		"messages": {dst.createdMessages, map[string][]voiceml.CreateMessageRequest{
			"new:support": {{Author: strp("alice"), Body: strp("hi")}},
		}},
		"webhooks": {dst.createdWebhooks, map[string][]voiceml.CreateScopedWebhookRequest{
			"new:support": {{Target: "webhook", ConfigurationURL: strp("https://example.com/hook"), ConfigurationMethod: strp("POST"), ConfigurationFilters: []string{"onMessageAdded"}}},
		}},
		"config addresses": {dst.createdConfigAddrs, []voiceml.CreateConfigAddressRequest{{
			Type: "sms", Address: "+15559876543", FriendlyName: strp("Main line"), AddressCountry: strp("US"),
			AutoCreationEnabled: voiceml.Bool(true), AutoCreationType: strp("default"),
		}}},
	} {
		if !reflect.DeepEqual(c.got, c.want) {
			t.Errorf("%s = %+v, want %+v", name, c.got, c.want)
		}
	}
	// The default Service decides where the roles and all that follows go.
	if want := []string{"CreateService", "UpdateConfiguration", "UpdateConfigurationWebhook", "CreateRole"}; !slices.Equal(dst.calls[:4], want) {
		t.Errorf("first writes = %v, want %v", dst.calls[:4], want)
	}
}

func TestMigrateConversations_DryRun(t *testing.T) {
	dst := &fakeConvDest{}
	res := mustRunConv(t, fullConvSource(), dst, Options{DryRun: true})
	if len(dst.calls) != 0 {
		t.Errorf("dry run must not write: %v", dst.calls)
	}
	for _, id := range []string{
		"service Default Conversations Service", "configuration", "configuration-webhook", "role admin", "user alice",
		"conversation support", "participant alice (support)", "messages (support)", "webhook webhook https://example.com/hook (support)",
		"conversation texts", "participant +15551234567 (texts)", "config-address +15559876543 (sms)",
	} {
		wantItem(t, res, id, StatusPlanned, "")
	}
	wantItem(t, res, "messages (texts)", StatusSkipped, "SMS")
	if len(res.Items) != 13 {
		t.Errorf("expected 13 items, got %+v", res.Items)
	}
}

// TestMigrateConversations_ReadsEveryPage puts everything that exists on
// VoiceML on the second page of its list, so a second run has nothing to do.
func TestMigrateConversations_ReadsEveryPage(t *testing.T) {
	src := fullConvSource()
	src.conversations = src.conversations[:1]
	dst := &fakeConvDest{meta: nextMeta("p2")}
	res, err := migrateConversations(context.Background(), convClients{
		src: src, dst: dst, msgSrc: fakeMsgSource{}, msgDst: &fakeMsgDest{},
		pager: jsonPager{"p2": `{
			"services": [{"sid":"IS1","friendly_name":"Default Conversations Service"}],
			"roles": [{"sid":"RL1","friendly_name":"admin","type":"conversation"}],
			"users": [{"identity":"alice"}],
			"conversations": [{"sid":"CHthere","unique_name":"support"}],
			"participants": [{"identity":"alice"}],
			"messages": [{"sid":"IM1"}],
			"webhooks": [{"target":"webhook","configuration":{"url":"https://example.com/hook"}}],
			"address_configurations": [{"type":"sms","address":"+15559876543"}]
		}`},
	}, Options{})
	if err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if want := []string{"UpdateConfiguration", "UpdateConfigurationWebhook"}; !slices.Equal(dst.calls, want) {
		t.Errorf("writes = %v, want %v", dst.calls, want)
	}
	if res.Count(StatusSkipped) != 8 || res.HasFailures() {
		t.Errorf("expected 8 skipped items, got %+v", res.Items)
	}
}

// --- messages are never replayed to people outside the platform ---

func TestMigrateConversations_NeverReplaysToChannelParticipants(t *testing.T) {
	message := map[string][]twconv.ConversationsV1ConversationMessage{"CH1": {{Body: strp("hi")}, {Body: strp("again")}}}
	conversations := []twconv.ConversationsV1Conversation{{Sid: strp("CH1"), UniqueName: strp("x")}}
	there := []voiceml.ConversationsV1Conversation{{Sid: strp("CHthere"), UniqueName: strp("x")}}
	chat := []twconv.ConversationsV1ConversationParticipant{{Identity: strp("alice")}}
	onSMS := map[string]any{"address": "+15551234567", "proxy_address": "+15559876543"}

	for _, tc := range []struct {
		name         string
		participants []twconv.ConversationsV1ConversationParticipant
		dst          *fakeConvDest
		pager        jsonPager
	}{
		{"on Twilio", []twconv.ConversationsV1ConversationParticipant{smsParticipant("+1555", "+1556")}, &fakeConvDest{}, nil},
		{"on Twilio, and it cannot be created", []twconv.ConversationsV1ConversationParticipant{smsParticipant("+1555", "+1556")},
			&fakeConvDest{createParticipantErr: errors.New("x")}, nil},
		{"on another channel", []twconv.ConversationsV1ConversationParticipant{smsParticipant("whatsapp:+1555", "whatsapp:+1556")}, &fakeConvDest{}, nil},
		{"chat identity in a group text", []twconv.ConversationsV1ConversationParticipant{
			{Identity: strp("alice"), MessagingBinding: jsonObject(map[string]any{"projected_address": "+1555"})},
		}, &fakeConvDest{}, nil},
		{"only on VoiceML", chat, &fakeConvDest{
			existingConversations: there,
			existingParticipants:  map[string][]voiceml.ConversationsV1ConversationParticipant{"CHthere": {{Identity: strp("alice")}, {MessagingBinding: onSMS}}},
		}, nil},
		{"only on VoiceML, second page", chat, &fakeConvDest{existingConversations: there, meta: nextMeta("p2")},
			jsonPager{"p2": `{"participants":[{"messaging_binding":{"address":"+15551234567"}}]}`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := fakeConvSource{conversations: conversations, messages: message,
				participants: map[string][]twconv.ConversationsV1ConversationParticipant{"CH1": tc.participants}}
			res, err := migrateConversations(context.Background(), convClients{
				src: src, dst: tc.dst, msgSrc: fakeMsgSource{}, msgDst: &fakeMsgDest{}, pager: tc.pager,
			}, Options{})
			if err != nil {
				t.Fatalf("migrate: %v", err)
			}
			if slices.Contains(tc.dst.calls, "CreateMessage") {
				t.Error("a message was created, which VoiceML would send out")
			}
			wantItem(t, res, "messages (x)", StatusSkipped, "2 message(s) not migrated")
		})
	}
}

func TestMigrateConversations_MessagesResume(t *testing.T) {
	src := fakeConvSource{
		conversations: []twconv.ConversationsV1Conversation{{Sid: strp("CH1"), UniqueName: strp("x")}},
		messages: map[string][]twconv.ConversationsV1ConversationMessage{"CH1": {
			{Body: strp("0")}, {Body: strp("1")}, {Body: strp("2"), Media: &[]interface{}{map[string]any{"sid": "ME1"}}}, {Body: strp("3")}, {Body: strp("4")},
		}},
	}
	dst := &fakeConvDest{
		existingConversations: []voiceml.ConversationsV1Conversation{{Sid: strp("CHthere"), UniqueName: strp("x")}},
		existingMessages:      map[string][]voiceml.ConversationsV1ConversationMessage{"CHthere": {{Sid: strp("IM0")}}},
		createMessageErr:      errors.New("boom"),
		messagesBeforeErr:     2,
	}

	res := mustRunConv(t, src, dst, Options{DryRun: true})
	wantItem(t, res, "messages (x)", StatusPlanned, "4 message(s) would be created")

	res = mustRunConv(t, src, dst, Options{})
	want := []voiceml.CreateMessageRequest{{Body: strp("1")}, {Body: strp("2")}}
	if got := dst.createdMessages["CHthere"]; !reflect.DeepEqual(got, want) {
		t.Errorf("created %+v, want %+v", got, want)
	}
	wantItem(t, res, "message 1 (x)", StatusCreated, "")
	wantItem(t, res, "message 2 (x)", StatusCreated, "without its media")
	wantItem(t, res, "message 3 (x)", StatusFailed, "boom; 1 later message(s) held back")
}

// --- references ---

func TestMigrateConversations_MessagingServices(t *testing.T) {
	src := fakeConvSource{
		conversations: []twconv.ConversationsV1Conversation{
			{Sid: strp("CH1"), UniqueName: strp("ok"), MessagingServiceSid: strp("MGa")},
			{Sid: strp("CH2"), UniqueName: strp("missing"), MessagingServiceSid: strp("MGb")},
			{Sid: strp("CH3"), UniqueName: strp("shared"), MessagingServiceSid: strp("MGc1")},
		},
		configuration: &twconv.ConversationsV1Configuration{DefaultMessagingServiceSid: strp("MGa")},
	}
	msgSrc := fakeMsgSource{services: []twmsg.MessagingV1Service{
		{Sid: strp("MGa"), FriendlyName: strp("A")}, {Sid: strp("MGb"), FriendlyName: strp("B")},
		{Sid: strp("MGc1"), FriendlyName: strp("C")}, {Sid: strp("MGc2"), FriendlyName: strp("C")},
		{Sid: strp("MGnone")},
	}}
	run := func(t *testing.T, existing []voiceml.MessagingService, dst *fakeConvDest, opts Options) Result {
		t.Helper()
		res, err := migrateConversations(context.Background(), convClients{
			src: src, dst: dst, msgSrc: msgSrc, msgDst: &fakeMsgDest{existing: existing}, pager: jsonPager{},
		}, opts)
		if err != nil {
			t.Fatalf("migrate: %v", err)
		}
		return res
	}
	one := []voiceml.MessagingService{{Sid: strp("MG1"), FriendlyName: strp("A")}}
	two := append(one, voiceml.MessagingService{Sid: strp("MG2"), FriendlyName: strp("A")})

	t.Run("matched by name", func(t *testing.T) {
		dst := &fakeConvDest{}
		res := run(t, one, dst, Options{})
		if got := deref(dst.updatedConfig.DefaultMessagingServiceSid); got != "MG1" {
			t.Errorf("default messaging service = %q, want MG1", got)
		}
		want := []voiceml.CreateConversationRequest{{UniqueName: strp("ok"), MessagingServiceSid: strp("MG1")}}
		if !reflect.DeepEqual(dst.createdConversations, want) {
			t.Errorf("created %+v, want %+v", dst.createdConversations, want)
		}
		wantItem(t, res, "conversation missing", StatusFailed, "messaging service MGb has no match on VoiceML")
		wantItem(t, res, "conversation shared", StatusFailed, "messaging service MGc1 has no match on VoiceML")
	})
	t.Run("the configured default wins among equals", func(t *testing.T) {
		dst := &fakeConvDest{configuration: voiceml.ConversationsV1Configuration{DefaultMessagingServiceSid: strp("MG2")}}
		run(t, two, dst, Options{})
		if got := deref(dst.updatedConfig.DefaultMessagingServiceSid); got != "MG2" {
			t.Errorf("default messaging service = %q, want MG2", got)
		}
	})
	t.Run("equals without a default are not guessed", func(t *testing.T) {
		dst := &fakeConvDest{}
		res := run(t, two, dst, Options{})
		if len(dst.createdConversations) != 0 || dst.updatedConfig.DefaultMessagingServiceSid != nil {
			t.Errorf("nothing should refer to a guess: %+v %+v", dst.createdConversations, dst.updatedConfig)
		}
		wantItem(t, res, "configuration default messaging service", StatusFailed, "messaging service MGa")
	})
	t.Run("a dry run counts what is still to be migrated", func(t *testing.T) {
		res := run(t, nil, &fakeConvDest{}, Options{DryRun: true})
		wantItem(t, res, "conversation ok", StatusPlanned, "")
		wantItem(t, res, "conversation missing", StatusPlanned, "")
		wantItem(t, res, "conversation shared", StatusFailed, "MGc1")
	})
}

func TestMigrateConversations_UnresolvedRoleFails(t *testing.T) {
	dst := &fakeConvDest{createRoleErr: errors.New("x")}
	res := mustRunConv(t, fullConvSource(), dst, Options{})
	wantItem(t, res, "role admin", StatusFailed, "x")
	wantItem(t, res, "user alice", StatusFailed, "role RLold has no match on VoiceML")
	wantItem(t, res, "participant alice (support)", StatusFailed, "role RLold has no match on VoiceML")
	if len(dst.createdUsers) != 0 || len(dst.createdParticipants["new:support"]) != 0 {
		t.Errorf("nothing should be created without its role: %+v %+v", dst.createdUsers, dst.createdParticipants)
	}
}

func TestMigrateConversations_DefaultService(t *testing.T) {
	two := []voiceml.ConversationsV1ChatService{
		{Sid: strp("IS1"), FriendlyName: strp("Default Conversations Service")},
		{Sid: strp("IS2"), FriendlyName: strp("Default Conversations Service")},
	}
	t.Run("the configured default wins among equals", func(t *testing.T) {
		dst := &fakeConvDest{existingServices: two, configuration: voiceml.ConversationsV1Configuration{DefaultChatServiceSid: strp("IS2")}}
		mustRunConv(t, fullConvSource(), dst, Options{})
		if got := deref(dst.updatedConfig.DefaultChatServiceSid); got != "IS2" {
			t.Errorf("default service = %q, want IS2", got)
		}
	})
	for name, dst := range map[string]*fakeConvDest{
		"equals without a default": {existingServices: two},
		"not created":              {createServiceErr: errors.New("x")},
		"cannot be set":            {updateConfigErr: errors.New("x")},
	} {
		t.Run(name+" stops the run", func(t *testing.T) {
			if _, err := runConv(fullConvSource(), dst, Options{}); err == nil {
				t.Fatal("want an error")
			}
			if slices.Contains(dst.calls, "CreateRole") {
				t.Error("roles were created in a service that may be the wrong one")
			}
		})
	}
}

// --- names ---

func TestMigrateConversations_SharedNames(t *testing.T) {
	src := fakeConvSource{
		services: []twconv.ConversationsV1Service{{Sid: strp("IS1"), FriendlyName: strp("S")}, {Sid: strp("IS2"), FriendlyName: strp("S")}},
		roles: []twconv.ConversationsV1Role{
			{Sid: strp("RL1"), FriendlyName: strp("r"), Type: strp("service")}, {Sid: strp("RL2"), FriendlyName: strp("r"), Type: strp("service")},
			{Sid: strp("RL3"), FriendlyName: strp("r"), Type: strp("conversation")},
		},
		conversations: []twconv.ConversationsV1Conversation{
			{Sid: strp("CH1"), FriendlyName: strp("twice")}, {Sid: strp("CH2"), FriendlyName: strp("twice")},
			{Sid: strp("CH3"), FriendlyName: strp("twice there")},
			// A unique name and a friendly name are different names.
			{Sid: strp("CH4"), FriendlyName: strp("foo")}, {Sid: strp("CH5"), UniqueName: strp("foo"), FriendlyName: strp("foo")},
		},
	}
	dst := &fakeConvDest{existingConversations: []voiceml.ConversationsV1Conversation{
		{Sid: strp("CHa"), FriendlyName: strp("twice there")}, {Sid: strp("CHb"), FriendlyName: strp("twice there")},
	}}
	res := mustRunConv(t, src, dst, Options{})

	if len(dst.createdServices) != 0 || len(dst.createdRoles) != 1 || dst.createdRoles[0].Type != "conversation" {
		t.Errorf("services and roles that share a name must not be created: %+v %+v", dst.createdServices, dst.createdRoles)
	}
	want := []voiceml.CreateConversationRequest{{FriendlyName: strp("foo")}, {UniqueName: strp("foo"), FriendlyName: strp("foo")}}
	if !reflect.DeepEqual(dst.createdConversations, want) {
		t.Errorf("created %+v, want %+v", dst.createdConversations, want)
	}
	if n := res.Count(StatusFailed); n != 7 { // two services, two roles, three conversations
		t.Errorf("expected 7 failures, got %d: %+v", n, res.Items)
	}
	wantItem(t, res, "conversation twice there", StatusFailed, "give each a unique_name")
}

func TestMigrateConversations_NoKey(t *testing.T) {
	src := fakeConvSource{
		services:      []twconv.ConversationsV1Service{{Sid: strp("IS1")}},
		roles:         []twconv.ConversationsV1Role{{Sid: strp("RL1")}},
		users:         []twconv.ConversationsV1User{{Sid: strp("US1")}},
		conversations: []twconv.ConversationsV1Conversation{{Sid: strp("CH1")}, {Sid: strp("CH2"), UniqueName: strp("x")}},
		participants:  map[string][]twconv.ConversationsV1ConversationParticipant{"CH2": {{}}},
		webhooks:      map[string][]twconv.ConversationsV1ConversationScopedWebhook{"CH2": {{}}},
		configAddrs:   []twconv.ConversationsV1ConfigurationAddress{{Sid: strp("IG1")}},
	}
	// An item without a name on VoiceML matches none of them.
	dst := &fakeConvDest{existingConversations: []voiceml.ConversationsV1Conversation{{Sid: strp("CHunnamed")}}}
	res := mustRunConv(t, src, dst, Options{})
	for _, id := range []string{"service", "role", "user", "conversation CH1", "participant (x)", "webhook (x)", "config-address"} {
		wantItem(t, res, id, StatusFailed, "source")
	}
}

// --- state ---

func TestMigrateConversations_State(t *testing.T) {
	src := fakeConvSource{
		conversations: []twconv.ConversationsV1Conversation{
			{Sid: strp("CH1"), UniqueName: strp("open"), State: strp("active")},
			{Sid: strp("CH2"), UniqueName: strp("old"), State: strp("closed")},
			{Sid: strp("CH3"), UniqueName: strp("there"), State: strp("closed")},
		},
		participants: map[string][]twconv.ConversationsV1ConversationParticipant{
			"CH1": {smsParticipant("+1555", "+1556")}, "CH2": {smsParticipant("+1555", "+1556")},
		},
	}
	there := []voiceml.ConversationsV1Conversation{{Sid: strp("CHthere"), UniqueName: strp("there"), State: "active"}}

	dst := &fakeConvDest{existingConversations: there}
	mustRunConv(t, src, dst, Options{})
	if want := map[string]voiceml.UpdateConversationRequest{"new:old": {State: strp("closed")}}; !reflect.DeepEqual(dst.updatedConversations, want) {
		t.Errorf("states set = %+v, want %+v", dst.updatedConversations, want)
	}
	// The closed one is closed before the open one claims the same addresses.
	want := []string{"UpdateConfiguration", "UpdateConfigurationWebhook",
		"CreateConversation", "CreateParticipant", "UpdateConversation", "CreateConversation", "CreateParticipant"}
	if !slices.Equal(dst.calls, want) {
		t.Errorf("writes = %v, want %v", dst.calls, want)
	}

	res := mustRunConv(t, src, &fakeConvDest{existingConversations: there, updateConvErr: errors.New("boom")}, Options{})
	wantItem(t, res, "state of conversation old", StatusFailed, "set it to closed by hand: boom")
}

// --- webhooks and addresses ---

func TestMigrateConversations_Webhooks(t *testing.T) {
	src := fakeConvSource{
		conversations: []twconv.ConversationsV1Conversation{{Sid: strp("CH1"), UniqueName: strp("x")}},
		webhooks: map[string][]twconv.ConversationsV1ConversationScopedWebhook{"CH1": {
			{Target: strp("webhook"), Configuration: jsonObject(map[string]any{"url": "https://a.example"})},
			{Target: strp("webhook"), Configuration: jsonObject(map[string]any{"url": "https://b.example", "filters": []any{"onMessageAdded", 7}})},
			{Target: strp("trigger"), Configuration: jsonObject(map[string]any{"url": "https://a.example", "triggers": []any{"help"}, "replay_after": 3})},
			{Target: strp("studio"), Configuration: jsonObject(map[string]any{"flow_sid": "FW1"})},
		}},
	}
	dst := &fakeConvDest{
		existingConversations: []voiceml.ConversationsV1Conversation{{Sid: strp("CHthere"), UniqueName: strp("x")}},
		existingWebhooks: map[string][]voiceml.ConversationsV1ConversationScopedWebhook{"CHthere": {
			{Target: strp("webhook"), Configuration: map[string]any{"url": "https://a.example"}},
		}},
	}
	mustRunConv(t, src, dst, Options{})
	want := []voiceml.CreateScopedWebhookRequest{
		{Target: "webhook", ConfigurationURL: strp("https://b.example"), ConfigurationFilters: []string{"onMessageAdded"}},
		{Target: "trigger", ConfigurationURL: strp("https://a.example"), ConfigurationTriggers: []string{"help"}},
		{Target: "studio", ConfigurationFlowSid: strp("FW1")},
	}
	if got := dst.createdWebhooks["CHthere"]; !reflect.DeepEqual(got, want) {
		t.Errorf("created %+v, want %+v", got, want)
	}
}

func TestConfigAddressParams(t *testing.T) {
	for _, tc := range []struct {
		name string
		auto map[string]any
		want voiceml.CreateConfigAddressRequest
		lost string
	}{
		{name: "none"},
		{name: "disabled, whatever else it says", auto: map[string]any{"enabled": false, "studio_flow_sid": "FW1"}},
		{name: "webhook", auto: map[string]any{"enabled": true, "type": "webhook", "webhook_url": "https://a.example", "webhook_method": "post"},
			want: voiceml.CreateConfigAddressRequest{AutoCreationEnabled: voiceml.Bool(true), AutoCreationType: strp("webhook"), AutoCreationWebhookURL: strp("https://a.example")}},
		{name: "default service", auto: map[string]any{"enabled": true, "conversation_service_sid": "ISdefault"},
			want: voiceml.CreateConfigAddressRequest{AutoCreationEnabled: voiceml.Bool(true)}},
		{name: "another service", auto: map[string]any{"enabled": true, "conversation_service_sid": "ISother"}, lost: "(conversation_service_sid)"},
		{name: "method, flow and filters", auto: map[string]any{"enabled": true, "webhook_method": "GET", "studio_flow_sid": "FW1", "webhook_filters": []any{"onMessageAdded"}},
			lost: "(webhook_method, studio_flow_sid, webhook_filters)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := twconv.ConversationsV1ConfigurationAddress{Type: strp("sms"), Address: strp("+1555")}
			if tc.auto != nil {
				a.AutoCreation = jsonObject(tc.auto)
			}
			got, err := configAddressParams(a, "ISdefault")
			if tc.lost != "" {
				if !errors.Is(err, errAutoCreation) || !strings.Contains(err.Error(), tc.lost) {
					t.Errorf("err = %v, want one naming %s", err, tc.lost)
				}
				return
			}
			tc.want.Type, tc.want.Address = "sms", "+1555"
			if err != nil || !reflect.DeepEqual(got, tc.want) {
				t.Errorf("params = %+v, %v, want %+v", got, err, tc.want)
			}
		})
	}
}

func TestMigrateConversations_UnsupportedAutoCreationFails(t *testing.T) {
	src := fakeConvSource{configAddrs: []twconv.ConversationsV1ConfigurationAddress{{
		Type: strp("sms"), Address: strp("+1555"), AutoCreation: jsonObject(map[string]any{"enabled": true, "studio_flow_sid": "FW1"}),
	}}}
	dst := &fakeConvDest{}
	res := mustRunConv(t, src, dst, Options{})
	wantItem(t, res, "config-address +1555 (sms)", StatusFailed, "create this address by hand")
	if len(dst.createdConfigAddrs) != 0 {
		t.Errorf("created %+v", dst.createdConfigAddrs)
	}
}

// --- errors ---

func TestMigrateConversations_CreateErrors(t *testing.T) {
	boom := errors.New("boom")
	dst := &fakeConvDest{
		createUserErr: boom, createParticipantErr: boom, createMessageErr: boom, createWebhookErr: boom,
		createConfigAddrErr: boom, updateConfigWebhookErr: boom,
	}
	res := mustRunConv(t, fullConvSource(), dst, Options{})
	for _, id := range []string{
		"configuration-webhook", "user alice", "participant alice (support)", "message 0 (support)",
		"webhook webhook https://example.com/hook (support)", "config-address +15559876543 (sms)",
	} {
		wantItem(t, res, id, StatusFailed, "boom")
	}

	dst = &fakeConvDest{createConvErr: boom}
	res = mustRunConv(t, fullConvSource(), dst, Options{})
	wantItem(t, res, "conversation support", StatusFailed, "boom")
	if len(dst.createdParticipants) != 0 {
		t.Errorf("a conversation that was not created cannot hold anything: %+v", dst.createdParticipants)
	}
}

func TestMigrateConversations_ReadErrors(t *testing.T) {
	x := errors.New("x")
	for name, breakIt := range map[string]func(*fakeConvSource, *fakeConvDest){
		"twilio services":              func(s *fakeConvSource, _ *fakeConvDest) { s.serviceErr = x },
		"voiceml services":             func(_ *fakeConvSource, d *fakeConvDest) { d.listServiceErr = x },
		"twilio configuration":         func(s *fakeConvSource, _ *fakeConvDest) { s.configErr = x },
		"twilio configuration webhook": func(s *fakeConvSource, _ *fakeConvDest) { s.configWebhookErr = x },
		"voiceml configuration": func(_ *fakeConvSource, d *fakeConvDest) {
			d.fetchConfigErr = x
			d.existingServices = []voiceml.ConversationsV1ChatService{{Sid: strp("IS1"), FriendlyName: strp("S")}, {Sid: strp("IS2"), FriendlyName: strp("S")}}
		},
		"twilio roles":             func(s *fakeConvSource, _ *fakeConvDest) { s.roleErr = x },
		"voiceml roles":            func(_ *fakeConvSource, d *fakeConvDest) { d.listRoleErr = x },
		"twilio users":             func(s *fakeConvSource, _ *fakeConvDest) { s.userErr = x },
		"voiceml users":            func(_ *fakeConvSource, d *fakeConvDest) { d.listUserErr = x },
		"twilio conversations":     func(s *fakeConvSource, _ *fakeConvDest) { s.conversationErr = x },
		"voiceml conversations":    func(_ *fakeConvSource, d *fakeConvDest) { d.listConvErr = x },
		"twilio participants":      func(s *fakeConvSource, _ *fakeConvDest) { s.participantErr = x },
		"voiceml participants":     func(_ *fakeConvSource, d *fakeConvDest) { d.listParticipantErr = x },
		"twilio messages":          func(s *fakeConvSource, _ *fakeConvDest) { s.messageErr = x },
		"voiceml messages":         func(_ *fakeConvSource, d *fakeConvDest) { d.listMessageErr = x },
		"twilio webhooks":          func(s *fakeConvSource, _ *fakeConvDest) { s.webhookErr = x },
		"voiceml webhooks":         func(_ *fakeConvSource, d *fakeConvDest) { d.listWebhookErr = x },
		"twilio config addresses":  func(s *fakeConvSource, _ *fakeConvDest) { s.configAddrErr = x },
		"voiceml config addresses": func(_ *fakeConvSource, d *fakeConvDest) { d.listConfigAddrErr = x },
	} {
		t.Run(name, func(t *testing.T) {
			src, dst := fullConvSource(), &fakeConvDest{}
			breakIt(&src, dst)
			if _, err := runConv(src, dst, Options{}); !errors.Is(err, x) {
				t.Errorf("err = %v, want x", err)
			}
		})
	}
}

func TestMigrateConversations_MessagingServiceReadErrors(t *testing.T) {
	x := errors.New("x")
	two := []voiceml.MessagingService{{Sid: strp("MG1"), FriendlyName: strp("A")}, {Sid: strp("MG2"), FriendlyName: strp("A")}}
	for name, c := range map[string]convClients{
		"twilio":        {msgSrc: fakeMsgSource{err: x}, msgDst: &fakeMsgDest{}, dst: &fakeConvDest{}},
		"voiceml":       {msgSrc: fakeMsgSource{}, msgDst: &fakeMsgDest{listErr: x}, dst: &fakeConvDest{}},
		"configuration": {msgSrc: fakeMsgSource{}, msgDst: &fakeMsgDest{existing: two}, dst: &fakeConvDest{fetchConfigErr: x}},
	} {
		t.Run(name, func(t *testing.T) {
			c.src, c.pager = fakeConvSource{}, jsonPager{}
			if _, err := migrateConversations(context.Background(), c, Options{}); !errors.Is(err, x) {
				t.Errorf("err = %v, want x", err)
			}
		})
	}
}

// failSecondParticipantRead fails the read that guards the replay of messages.
type failSecondParticipantRead struct {
	*fakeConvDest
	reads int
}

func (f *failSecondParticipantRead) ListParticipants(ctx context.Context, sid string, p voiceml.V1PageParams) (*voiceml.ConversationsV1ConversationParticipantList, error) {
	if f.reads++; f.reads > 1 {
		return nil, errors.New("x")
	}
	return f.fakeConvDest.ListParticipants(ctx, sid, p)
}

func TestMigrateConversations_NoReplayWhenParticipantsCannotBeRead(t *testing.T) {
	dst := &failSecondParticipantRead{fakeConvDest: &fakeConvDest{}}
	_, err := migrateConversations(context.Background(), convClients{
		src: fullConvSource(), dst: dst, msgSrc: fakeMsgSource{}, msgDst: &fakeMsgDest{}, pager: jsonPager{},
	}, Options{})
	if err == nil {
		t.Fatal("want an error")
	}
	if len(dst.createdMessages) != 0 {
		t.Errorf("messages were created without knowing who would get them: %+v", dst.createdMessages)
	}
}

func TestConversationsName(t *testing.T) {
	if (Conversations{}).Name() != "conversations" {
		t.Errorf("name=%q", (Conversations{}).Name())
	}
}
