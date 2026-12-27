package migrate

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"

	twclient "github.com/twilio/twilio-go/client"
	twvoicev2 "github.com/twilio/twilio-go/rest/voice/v2"
	voiceml "github.com/voicetel/voiceml-go-sdk"

	"github.com/voicetel/twilio-migration/internal/config"
)

func recordingConfigPtr(s string) *string { return &s }

type recordingConfigTransportFunc func(*http.Request) (*http.Response, error)

func (f recordingConfigTransportFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func recordingConfigHTTPResponse(status int, body string) *http.Response {
	return &http.Response{
		StatusCode:    status,
		Status:        http.StatusText(status),
		Proto:         "HTTP/1.1",
		ProtoMajor:    1,
		ProtoMinor:    1,
		Header:        http.Header{"Content-Type": []string{"application/json"}},
		Body:          io.NopCloser(strings.NewReader(body)),
		ContentLength: int64(len(body)),
	}
}

func recordingConfigTwilioAPI(rt http.RoundTripper) *twvoicev2.ApiService {
	return twvoicev2.NewApiServiceWithClient(&twclient.Client{
		Credentials: twclient.NewCredentials("AC00000000000000000000000000abcd", "twiliotoken0000000000000000000"),
		HTTPClient:  &http.Client{Transport: rt},
	})
}

func recordingConfigSourceFromItems(t *testing.T, items []recordingConfigSourceItem) recordingConfigSource {
	t.Helper()
	body, err := json.Marshal(recordingConfigSourcePage{Content: items})
	if err != nil {
		t.Fatalf("marshal source page: %v", err)
	}
	return recordingConfigTwilioAPI(recordingConfigTransportFunc(func(*http.Request) (*http.Response, error) {
		return recordingConfigHTTPResponse(http.StatusOK, string(body)), nil
	}))
}

type fakeRecordingConfigDest struct {
	pages     []*voiceml.VoiceV2RecordingConfigurationList
	listErr   error
	createErr map[string]error

	listCalls []voiceml.ListVoiceV2RecordingConfigurationsParams
	created   []voiceml.CreateVoiceV2RecordingConfigurationParams
}

func (f *fakeRecordingConfigDest) List(_ context.Context, params *voiceml.ListVoiceV2RecordingConfigurationsParams) (*voiceml.VoiceV2RecordingConfigurationList, error) {
	f.listCalls = append(f.listCalls, *params)
	idx := len(f.listCalls) - 1
	if idx >= len(f.pages) {
		if f.listErr != nil {
			return nil, f.listErr
		}
		return &voiceml.VoiceV2RecordingConfigurationList{}, nil
	}
	return f.pages[idx], nil
}

func (f *fakeRecordingConfigDest) Create(_ context.Context, params voiceml.CreateVoiceV2RecordingConfigurationParams) (*voiceml.VoiceV2RecordingConfiguration, error) {
	f.created = append(f.created, params)
	if err, ok := f.createErr[deref(params.UniqueName)]; ok {
		return nil, err
	}
	return &voiceml.VoiceV2RecordingConfiguration{UniqueName: params.UniqueName, Description: params.Description}, nil
}

func TestRecordingConfigurations_NameAndEmptyWiring(t *testing.T) {
	m := RecordingConfigurations{}
	if got := m.Name(); got != "recording-configurations" {
		t.Fatalf("Name() = %q, want %q", got, "recording-configurations")
	}

	clients, cleanup := newWiringTestClients(t)
	defer cleanup()

	res, err := m.Migrate(context.Background(), clients, Options{})
	if err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	if res.Resource != "recording-configurations" {
		t.Errorf("Resource = %q, want recording-configurations", res.Resource)
	}
	if len(res.Items) != 0 {
		t.Errorf("expected no items against empty source, got %+v", res.Items)
	}
}

func TestRecordingConfigurations_MigrateErrorBranchesWithRealClients(t *testing.T) {
	t.Setenv("TWILIO_EDGE", "")
	t.Setenv("TWILIO_REGION", "")

	newTestClients := func(t *testing.T, twRT http.RoundTripper, vmHandler http.Handler) *Clients {
		t.Helper()
		restore := SetTestTwilioTransport(twRT)
		t.Cleanup(restore)

		var vmURL string
		if vmHandler != nil {
			srv := httptest.NewServer(vmHandler)
			t.Cleanup(srv.Close)
			vmURL = srv.URL
		}
		c, err := NewClients(config.Config{
			TwilioAccountSid:  "AC00000000000000000000000000abcd",
			TwilioAuthToken:   "twiliotoken0000000000000000000",
			VoiceMLAccountSid: "AC00000000000000000000000000efgh",
			VoiceMLAuthToken:  "voicemltoken000000000000000000",
			VoiceMLBaseURL:    vmURL,
		})
		if err != nil {
			t.Fatalf("NewClients: %v", err)
		}
		return c
	}

	t.Run("source transport error", func(t *testing.T) {
		c := newTestClients(t, recordingConfigTransportFunc(func(*http.Request) (*http.Response, error) {
			return nil, errors.New("twilio connection refused")
		}), nil)
		res, err := (RecordingConfigurations{}).Migrate(context.Background(), c, Options{})
		if err == nil || !strings.Contains(err.Error(), "list Twilio recording configurations:") {
			t.Fatalf("expected wrapped Twilio list error, got %v", err)
		}
		if res.Resource != "recording-configurations" {
			t.Errorf("Resource = %q, want recording-configurations", res.Resource)
		}
	})

	t.Run("source HTTP error", func(t *testing.T) {
		c := newTestClients(t, recordingConfigTransportFunc(func(*http.Request) (*http.Response, error) {
			return recordingConfigHTTPResponse(http.StatusInternalServerError, `{"code":20500,"message":"server error","status":500}`), nil
		}), nil)
		_, err := (RecordingConfigurations{}).Migrate(context.Background(), c, Options{})
		if err == nil || !strings.Contains(err.Error(), "list Twilio recording configurations:") {
			t.Fatalf("expected Twilio list error on HTTP 500, got %v", err)
		}
	})

	t.Run("source invalid JSON", func(t *testing.T) {
		c := newTestClients(t, recordingConfigTransportFunc(func(*http.Request) (*http.Response, error) {
			return recordingConfigHTTPResponse(http.StatusOK, "{not-json"), nil
		}), nil)
		_, err := (RecordingConfigurations{}).Migrate(context.Background(), c, Options{})
		if err == nil || !strings.Contains(err.Error(), "list Twilio recording configurations:") || !strings.Contains(err.Error(), "invalid character") {
			t.Fatalf("expected Twilio decode error, got %v", err)
		}
	})

	t.Run("VoiceML list HTTP error", func(t *testing.T) {
		c := newTestClients(t, emptyJSONTransport{}, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet || r.URL.Path != "/v2/Configurations/Recording" {
				t.Errorf("unexpected VoiceML request %s %s", r.Method, r.URL.String())
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"code":20001,"message":"bad list query","status":400}`))
		}))
		_, err := (RecordingConfigurations{}).Migrate(context.Background(), c, Options{})
		if err == nil || !strings.Contains(err.Error(), "list VoiceML recording configurations:") {
			t.Fatalf("expected wrapped VoiceML list error, got %v", err)
		}
	})
}

func TestRecordingConfigurations_MigrateEndToEndWireRoundTrip(t *testing.T) {
	t.Setenv("TWILIO_EDGE", "")
	t.Setenv("TWILIO_REGION", "")

	var twRequests []string
	twRT := recordingConfigTransportFunc(func(req *http.Request) (*http.Response, error) {
		twRequests = append(twRequests, req.URL.RequestURI())
		if req.URL.Host != "voice.twilio.com" || req.URL.Path != "/v2/Configurations/Recording" {
			t.Errorf("unexpected Twilio URL %s", req.URL.String())
		}
		q := req.URL.Query()
		if q.Get("pageSize") != "1000" {
			t.Errorf("Twilio pageSize = %q, want 1000", q.Get("pageSize"))
		}
		switch q.Get("pageToken") {
		case "":
			return recordingConfigHTTPResponse(http.StatusOK, `{
				"content": [
					{
						"id": "voice_recordingconfiguration_01aaaa",
						"unique_name": "full_cfg",
						"description": "full config",
						"configuration": {
							"configurationType": "Recording",
							"compositionPolicy": {"channels": "dual", "trim": "trim-silence", "track": "both"},
							"callRecordingStatusCallback": {"url": "https://example.com/call", "method": "POST", "events": ["in-progress", "completed"]},
							"conferenceRecordingStatusCallback": {"url": "https://example.com/conf", "method": "GET", "events": ["completed"]},
							"features": [{"type": "transcriptionConfiguration", "featureId": "FT123", "description": "transcribe"}],
							"mediaTransformations": [{"type": "redactionConfiguration", "mediaTransformationId": "MT123", "description": "redact"}]
						}
					},
					{
						"id": "voice_recordingconfiguration_01bbbb",
						"unique_name": "bad_enum",
						"configuration": {"configurationType": "Recording", "compositionPolicy": {"channels": "stereo"}}
					}
				],
				"meta": {"next_token": "tw_page_2", "previous_token": ""}
			}`), nil
		case "tw_page_2":
			return recordingConfigHTTPResponse(http.StatusOK, `{
				"content": [
					{"id": "voice_recordingconfiguration_01cccc", "unique_name": "already_there", "configuration": {"configurationType": "Recording"}}
				],
				"meta": {"next_token": ""}
			}`), nil
		default:
			t.Errorf("unexpected Twilio pageToken %q", q.Get("pageToken"))
			return recordingConfigHTTPResponse(http.StatusBadRequest, `{}`), nil
		}
	})

	var vmListTokens []string
	var vmCreatedBodies []map[string]any
	vmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.Method {
		case http.MethodGet:
			if r.URL.Path != "/v2/Configurations/Recording" {
				t.Errorf("unexpected VoiceML GET path %s", r.URL.Path)
			}
			if r.URL.Query().Get("pageSize") != "1000" {
				t.Errorf("VoiceML pageSize = %q, want 1000", r.URL.Query().Get("pageSize"))
			}
			tok := r.URL.Query().Get("pageToken")
			vmListTokens = append(vmListTokens, tok)
			if tok == "" {
				_, _ = w.Write([]byte(`{"content":[{"unique_name":"other_cfg"}],"meta":{"next_token":"vm_page_2"}}`))
				return
			}
			_, _ = w.Write([]byte(`{"content":[{"unique_name":"already_there"}],"meta":{"next_token":""}}`))
		case http.MethodPost:
			if ct := r.Header.Get("Content-Type"); ct != "application/json" {
				t.Errorf("POST Content-Type = %q, want application/json", ct)
			}
			bodyBytes, err := io.ReadAll(r.Body)
			if err != nil {
				t.Errorf("read POST body: %v", err)
			}
			var body map[string]any
			if err := json.Unmarshal(bodyBytes, &body); err != nil {
				t.Errorf("POST body is not JSON: %v", err)
			}
			vmCreatedBodies = append(vmCreatedBodies, body)
			name, _ := body["unique_name"].(string)
			if name == "bad_enum" {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"code":46001,"message":"Invalid value for field 'configuration.compositionPolicy.channels': Unexpected value 'stereo', expected one of [dual, mono]","status":400}`))
				return
			}
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write(bodyBytes)
		default:
			t.Errorf("unexpected VoiceML method %s", r.Method)
		}
	}))
	defer vmSrv.Close()

	restore := SetTestTwilioTransport(twRT)
	defer restore()

	c, err := NewClients(config.Config{
		TwilioAccountSid:  "AC00000000000000000000000000abcd",
		TwilioAuthToken:   "twiliotoken0000000000000000000",
		VoiceMLAccountSid: "AC00000000000000000000000000efgh",
		VoiceMLAuthToken:  "voicemltoken000000000000000000",
		VoiceMLBaseURL:    vmSrv.URL,
	})
	if err != nil {
		t.Fatalf("NewClients: %v", err)
	}

	res, err := (RecordingConfigurations{}).Migrate(context.Background(), c, Options{})
	if err != nil {
		t.Fatalf("Migrate: %v (twRequests=%v, vmCreated=%d, vmList=%v)", err, twRequests, len(vmCreatedBodies), vmListTokens)
	}

	wantItems := []ItemResult{
		{ID: "full_cfg", Status: StatusCreated},
		{
			ID:     "bad_enum",
			Status: StatusFailed,
			Detail: "voiceml: HTTP 400 (code 46001): Invalid value for field 'configuration.compositionPolicy.channels': Unexpected value 'stereo', expected one of [dual, mono]",
		},
		{ID: "already_there", Status: StatusSkipped, Detail: "already present on VoiceML"},
	}
	if !reflect.DeepEqual(res.Items, wantItems) {
		t.Errorf("Items =\n%+v\nwant\n%+v", res.Items, wantItems)
	}
	if !reflect.DeepEqual(vmListTokens, []string{"", "vm_page_2"}) {
		t.Errorf("VoiceML list page tokens = %v, want [\"\" \"vm_page_2\"]", vmListTokens)
	}
	wantTwReqs := []string{
		"/v2/Configurations/Recording?pageSize=1000",
		"/v2/Configurations/Recording?pageSize=1000&pageToken=tw_page_2",
	}
	if !reflect.DeepEqual(twRequests, wantTwReqs) {
		t.Errorf("Twilio requests = %v, want %v", twRequests, wantTwReqs)
	}
	if len(vmCreatedBodies) != 2 {
		t.Fatalf("expected 2 POST bodies (full_cfg and bad_enum), got %d", len(vmCreatedBodies))
	}

	full := vmCreatedBodies[0]
	if full["description"] != "full config" || full["unique_name"] != "full_cfg" {
		t.Errorf("unexpected top-level create body: %v", full)
	}
	cfg, ok := full["configuration"].(map[string]any)
	if !ok {
		t.Fatalf("configuration missing or not an object: %v", full["configuration"])
	}
	if cfg["configurationType"] != "Recording" {
		t.Errorf("configurationType = %v, want Recording", cfg["configurationType"])
	}
	pol := cfg["compositionPolicy"].(map[string]any)
	if pol["channels"] != "dual" || pol["trim"] != "trim-silence" || pol["track"] != "both" {
		t.Errorf("compositionPolicy on wire = %v", pol)
	}
	callCB := cfg["callRecordingStatusCallback"].(map[string]any)
	if callCB["url"] != "https://example.com/call" || callCB["method"] != "POST" ||
		!reflect.DeepEqual(callCB["events"], []any{"in-progress", "completed"}) {
		t.Errorf("callRecordingStatusCallback on wire = %v", callCB)
	}
	confCB := cfg["conferenceRecordingStatusCallback"].(map[string]any)
	if confCB["url"] != "https://example.com/conf" || confCB["method"] != "GET" ||
		!reflect.DeepEqual(confCB["events"], []any{"completed"}) {
		t.Errorf("conferenceRecordingStatusCallback on wire = %v", confCB)
	}
	feats := cfg["features"].([]any)
	feat0 := feats[0].(map[string]any)
	if feat0["type"] != "transcriptionConfiguration" || feat0["featureId"] != "FT123" || feat0["description"] != "transcribe" {
		t.Errorf("feature on wire = %v", feat0)
	}
	medias := cfg["mediaTransformations"].([]any)
	med0 := medias[0].(map[string]any)
	if med0["type"] != "redactionConfiguration" || med0["mediaTransformationId"] != "MT123" || med0["description"] != "redact" {
		t.Errorf("mediaTransformation on wire = %v", med0)
	}
}

func TestRecordingConfigurations_MigrateItemRules(t *testing.T) {
	cfg := &twvoicev2.VoiceV2Configuration{ConfigurationType: "Recording"}
	longName := strings.Repeat("a", 129)

	tests := []struct {
		name     string
		items    []recordingConfigSourceItem
		existing []voiceml.VoiceV2RecordingConfiguration
		dryRun   bool
		want     []ItemResult
		wantPost int
	}{
		{
			name:  "nil unique_name reported not created",
			items: []recordingConfigSourceItem{{ID: "voice_recordingconfiguration_nil", UniqueName: nil, Configuration: cfg}},
			want: []ItemResult{{
				ID:     "voice_recordingconfiguration_nil",
				Status: StatusFailed,
				Detail: "source recording configuration has no unique_name to key the migration by",
			}},
		},
		{
			name:  "empty unique_name with id reported not created",
			items: []recordingConfigSourceItem{{ID: "voice_recordingconfiguration_empty", UniqueName: recordingConfigPtr(""), Configuration: cfg}},
			want: []ItemResult{{
				ID:     "voice_recordingconfiguration_empty",
				Status: StatusFailed,
				Detail: "source recording configuration has no unique_name to key the migration by",
			}},
		},
		{
			name:  "empty unique_name and empty id uses fallback label",
			items: []recordingConfigSourceItem{{UniqueName: recordingConfigPtr(""), Configuration: cfg}},
			want: []ItemResult{{
				ID:     "recording configuration",
				Status: StatusFailed,
				Detail: "source recording configuration has no unique_name to key the migration by",
			}},
		},
		{
			name: "reserved default prefix refused locally in live run",
			items: []recordingConfigSourceItem{
				{UniqueName: recordingConfigPtr("default")},
				{UniqueName: recordingConfigPtr("Default")},
				{UniqueName: recordingConfigPtr("DEFAULT_acct")},
			},
			want: []ItemResult{
				{ID: "default", Status: StatusFailed, Detail: "unique_name \"default\" uses the reserved default prefix: VoiceML refuses it (code 46002) and has no account-default recording configuration counterpart"},
				{ID: "Default", Status: StatusFailed, Detail: "unique_name \"Default\" uses the reserved default prefix: VoiceML refuses it (code 46002) and has no account-default recording configuration counterpart"},
				{ID: "DEFAULT_acct", Status: StatusFailed, Detail: "unique_name \"DEFAULT_acct\" uses the reserved default prefix: VoiceML refuses it (code 46002) and has no account-default recording configuration counterpart"},
			},
		},
		{
			name:   "reserved default prefix refused locally in dry run",
			dryRun: true,
			items:  []recordingConfigSourceItem{{UniqueName: recordingConfigPtr("default_custom"), Configuration: cfg}},
			want: []ItemResult{{
				ID:     "default_custom",
				Status: StatusFailed,
				Detail: "unique_name \"default_custom\" uses the reserved default prefix: VoiceML refuses it (code 46002) and has no account-default recording configuration counterpart",
			}},
		},
		{
			name:     "already on VoiceML is skipped",
			items:    []recordingConfigSourceItem{{UniqueName: recordingConfigPtr("dup"), Configuration: cfg}},
			existing: []voiceml.VoiceV2RecordingConfiguration{{UniqueName: recordingConfigPtr("dup")}, {UniqueName: nil}},
			want:     []ItemResult{{ID: "dup", Status: StatusSkipped, Detail: "already present on VoiceML"}},
		},
		{
			name:   "dry run plans missing item without writing",
			dryRun: true,
			items: []recordingConfigSourceItem{
				{UniqueName: recordingConfigPtr("planned_ok"), Configuration: cfg},
				{UniqueName: recordingConfigPtr("a b"), Configuration: cfg},
			},
			want: []ItemResult{
				{ID: "planned_ok", Status: StatusPlanned},
				{ID: "a b", Status: StatusPlanned},
			},
		},
		{
			name:   "dry run still applies local empty and reserved checks",
			dryRun: true,
			items: []recordingConfigSourceItem{
				{ID: "id-only", UniqueName: nil},
				{UniqueName: recordingConfigPtr("defaultx")},
			},
			want: []ItemResult{
				{ID: "id-only", Status: StatusFailed, Detail: "source recording configuration has no unique_name to key the migration by"},
				{ID: "defaultx", Status: StatusFailed, Detail: "unique_name \"defaultx\" uses the reserved default prefix: VoiceML refuses it (code 46002) and has no account-default recording configuration counterpart"},
			},
		},
		{
			name:  "nil configuration is sent to server which refuses it",
			items: []recordingConfigSourceItem{{UniqueName: recordingConfigPtr("no_cfg"), Configuration: nil}},
			want: []ItemResult{{
				ID:     "no_cfg",
				Status: StatusFailed,
				Detail: "voiceml: HTTP 400 (code 20001): Bad request: configuration: must not be null",
			}},
			wantPost: 1,
		},
		{
			name: "partial configuration copies set fields and leaves unset nil",
			items: []recordingConfigSourceItem{{
				UniqueName: recordingConfigPtr("partial_cfg"),
				Configuration: &twvoicev2.VoiceV2Configuration{
					ConfigurationType: "Recording",
					CompositionPolicy: &twvoicev2.VoiceV2CompositionPolicy{Channels: recordingConfigPtr("mono")},
					CallRecordingStatusCallback: &twvoicev2.VoiceV2StatusCallback{
						Url: recordingConfigPtr("https://example.com/cb"),
					},
					Features:             &[]twvoicev2.VoiceV2Feature{},
					MediaTransformations: nil,
				},
			}},
			want:     []ItemResult{{ID: "partial_cfg", Status: StatusCreated}},
			wantPost: 1,
		},
		{
			name: "duplicate unique_name within one source run creates once then skips",
			items: []recordingConfigSourceItem{
				{UniqueName: recordingConfigPtr("twice"), Configuration: cfg},
				{UniqueName: recordingConfigPtr("twice"), Configuration: cfg},
			},
			want: []ItemResult{
				{ID: "twice", Status: StatusCreated},
				{ID: "twice", Status: StatusSkipped, Detail: "already present on VoiceML"},
			},
			wantPost: 1,
		},
		{
			name:  "long invalid name reaches server validation on live run",
			items: []recordingConfigSourceItem{{UniqueName: &longName, Configuration: cfg}},
			want: []ItemResult{{
				ID:     longName,
				Status: StatusFailed,
				Detail: "voiceml: HTTP 400 (code 46002): uniqueName size must be between 1 and 128",
			}},
			wantPost: 1,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			src := recordingConfigSourceFromItems(t, tc.items)
			dst := &fakeRecordingConfigDest{
				pages: []*voiceml.VoiceV2RecordingConfigurationList{{
					Content: tc.existing,
					Meta:    &voiceml.VoiceV2RecordingConfigurationListMeta{},
				}},
				createErr: map[string]error{
					"no_cfg": &voiceml.APIError{StatusCode: 400, Code: 20001, Message: "Bad request: configuration: must not be null"},
					longName: &voiceml.APIError{StatusCode: 400, Code: 46002, Message: "uniqueName size must be between 1 and 128"},
				},
			}
			res, err := migrateRecordingConfigs(context.Background(), src, dst, Options{DryRun: tc.dryRun})
			if err != nil {
				t.Fatalf("migrateRecordingConfigs: %v", err)
			}
			if !reflect.DeepEqual(res.Items, tc.want) {
				t.Errorf("Items =\n%+v\nwant\n%+v", res.Items, tc.want)
			}
			if len(dst.created) != tc.wantPost {
				t.Errorf("Create called %d times, want %d", len(dst.created), tc.wantPost)
			}
		})
	}

	// Extra assertions on captured params for the partial-configuration case.
	t.Run("partial configuration params", func(t *testing.T) {
		src := recordingConfigSourceFromItems(t, []recordingConfigSourceItem{{
			UniqueName: recordingConfigPtr("partial_cfg"),
			Configuration: &twvoicev2.VoiceV2Configuration{
				ConfigurationType: "Recording",
				CompositionPolicy: &twvoicev2.VoiceV2CompositionPolicy{Channels: recordingConfigPtr("mono")},
				CallRecordingStatusCallback: &twvoicev2.VoiceV2StatusCallback{
					Url: recordingConfigPtr("https://example.com/cb"),
				},
			},
		}})
		dst := &fakeRecordingConfigDest{}
		if _, err := migrateRecordingConfigs(context.Background(), src, dst, Options{}); err != nil {
			t.Fatalf("migrateRecordingConfigs: %v", err)
		}
		want := voiceml.CreateVoiceV2RecordingConfigurationParams{
			UniqueName: recordingConfigPtr("partial_cfg"),
			Configuration: &voiceml.VoiceV2RecordingConfigurationObject{
				ConfigurationType:           "Recording",
				CompositionPolicy:           &voiceml.VoiceV2RecordingCompositionPolicy{Channels: recordingConfigPtr("mono")},
				CallRecordingStatusCallback: &voiceml.VoiceV2RecordingStatusCallback{URL: recordingConfigPtr("https://example.com/cb")},
			},
		}
		if len(dst.created) != 1 || !reflect.DeepEqual(dst.created[0], want) {
			t.Errorf("created params =\n%+v\nwant\n%+v", dst.created, want)
		}
	})
}

func TestRecordingConfigurations_FullConfigurationParams(t *testing.T) {
	events := []string{"in-progress", "completed", "absent", "failed"}
	in := twvoicev2.VoiceV2Configuration{
		ConfigurationType: "Recording",
		CompositionPolicy: &twvoicev2.VoiceV2CompositionPolicy{
			Channels: recordingConfigPtr("dual"),
			Trim:     recordingConfigPtr("do-not-trim"),
			Track:    recordingConfigPtr("inbound"),
		},
		CallRecordingStatusCallback: &twvoicev2.VoiceV2StatusCallback{
			Url:    recordingConfigPtr("https://example.com/call-status"),
			Method: recordingConfigPtr("POST"),
			Events: &events,
		},
		ConferenceRecordingStatusCallback: &twvoicev2.VoiceV2StatusCallback{
			Url:    recordingConfigPtr("https://example.com/conf-status"),
			Method: recordingConfigPtr("GET"),
			Events: &[]string{"completed"},
		},
		Features: &[]twvoicev2.VoiceV2Feature{
			{Type: "transcriptionConfiguration", FeatureId: "FT1", Description: recordingConfigPtr("first")},
			{Type: "transcriptionConfiguration", FeatureId: "FT2"},
		},
		MediaTransformations: &[]twvoicev2.VoiceV2MediaTransformation{
			{Type: "redactionConfiguration", MediaTransformationId: "MT1", Description: recordingConfigPtr("redact")},
		},
	}
	src := recordingConfigSourceFromItems(t, []recordingConfigSourceItem{{
		ID:            "voice_recordingconfiguration_full",
		UniqueName:    recordingConfigPtr("full_one"),
		Description:   recordingConfigPtr("description text"),
		Configuration: &in,
	}})
	dst := &fakeRecordingConfigDest{}

	res, err := migrateRecordingConfigs(context.Background(), src, dst, Options{})
	if err != nil {
		t.Fatalf("migrateRecordingConfigs: %v", err)
	}
	if !reflect.DeepEqual(res.Items, []ItemResult{{ID: "full_one", Status: StatusCreated}}) {
		t.Fatalf("Items = %+v", res.Items)
	}

	wantCfg := voiceml.VoiceV2RecordingConfigurationObject{
		ConfigurationType: "Recording",
		CompositionPolicy: &voiceml.VoiceV2RecordingCompositionPolicy{
			Channels: recordingConfigPtr("dual"),
			Track:    recordingConfigPtr("inbound"),
			Trim:     recordingConfigPtr("do-not-trim"),
		},
		CallRecordingStatusCallback: &voiceml.VoiceV2RecordingStatusCallback{
			URL:    recordingConfigPtr("https://example.com/call-status"),
			Method: recordingConfigPtr("POST"),
			Events: &events,
		},
		ConferenceRecordingStatusCallback: &voiceml.VoiceV2RecordingStatusCallback{
			URL:    recordingConfigPtr("https://example.com/conf-status"),
			Method: recordingConfigPtr("GET"),
			Events: &[]string{"completed"},
		},
		Features: []voiceml.VoiceV2RecordingFeature{
			{Type: recordingConfigPtr("transcriptionConfiguration"), FeatureID: recordingConfigPtr("FT1"), Description: recordingConfigPtr("first")},
			{Type: recordingConfigPtr("transcriptionConfiguration"), FeatureID: recordingConfigPtr("FT2")},
		},
		MediaTransformations: []voiceml.VoiceV2RecordingMediaTransformation{
			{Type: recordingConfigPtr("redactionConfiguration"), MediaTransformationID: recordingConfigPtr("MT1"), Description: recordingConfigPtr("redact")},
		},
	}
	want := voiceml.CreateVoiceV2RecordingConfigurationParams{
		UniqueName:    recordingConfigPtr("full_one"),
		Description:   recordingConfigPtr("description text"),
		Configuration: &wantCfg,
	}
	if len(dst.created) != 1 || !reflect.DeepEqual(dst.created[0], want) {
		t.Errorf("created params =\n%+v\nwant\n%+v", dst.created, want)
	}
}

func TestRecordingConfigurations_CreateRefusalsPreserveServerMessage(t *testing.T) {
	tests := []struct {
		name   string
		item   recordingConfigSourceItem
		apiErr error
		code   string
		msg    string
	}{
		{
			name: "46001 invalid enum",
			item: recordingConfigSourceItem{UniqueName: recordingConfigPtr("e46001"), Configuration: &twvoicev2.VoiceV2Configuration{
				ConfigurationType: "Recording",
				CompositionPolicy: &twvoicev2.VoiceV2CompositionPolicy{Trim: recordingConfigPtr("bogus")},
			}},
			apiErr: &voiceml.APIError{StatusCode: 400, Code: 46001, Message: "Invalid value for field 'configuration.compositionPolicy.trim': Unexpected value 'bogus', expected one of [trim-silence, do-not-trim]"},
			code:   "46001",
			msg:    "Unexpected value 'bogus'",
		},
		{
			name: "46002 invalid callback URL",
			item: recordingConfigSourceItem{UniqueName: recordingConfigPtr("e46002url"), Configuration: &twvoicev2.VoiceV2Configuration{
				ConfigurationType:           "Recording",
				CallRecordingStatusCallback: &twvoicev2.VoiceV2StatusCallback{Url: recordingConfigPtr("not-a-url")},
			}},
			apiErr: &voiceml.APIError{StatusCode: 400, Code: 46002, Message: "Recording: Invalid callRecordingStatusCallback.url attribute: A valid webhook URL must be provided."},
			code:   "46002",
			msg:    "A valid webhook URL must be provided.",
		},
		{
			name: "46002 invalid unique_name characters",
			item: recordingConfigSourceItem{UniqueName: recordingConfigPtr("bad name"), Configuration: &twvoicev2.VoiceV2Configuration{ConfigurationType: "Recording"}},
			apiErr: &voiceml.APIError{StatusCode: 400, Code: 46002,
				Message: `uniqueName must match "^(?![Dd][Ee][Ff][Aa][Uu][Ll][Tt])[a-zA-Z0-9-_]+$"`},
			code: "46002",
			msg:  "uniqueName must match",
		},
		{
			name:   "46004 not found code passed through",
			item:   recordingConfigSourceItem{UniqueName: recordingConfigPtr("e46004"), Configuration: &twvoicev2.VoiceV2Configuration{ConfigurationType: "Recording"}},
			apiErr: &voiceml.APIError{StatusCode: 404, Code: 46004, Message: "Recording: Configuration not found in account"},
			code:   "46004",
			msg:    "Recording: Configuration not found in account",
		},
		{
			name:   "46007 unique_name write refusal passed through",
			item:   recordingConfigSourceItem{UniqueName: recordingConfigPtr("e46007"), Configuration: &twvoicev2.VoiceV2Configuration{ConfigurationType: "Recording"}},
			apiErr: &voiceml.APIError{StatusCode: 400, Code: 46007, Message: "Recording: Unique name can only be used to retrieve a configuration. Update operations must use the configuration ID"},
			code:   "46007",
			msg:    "Unique name can only be used to retrieve",
		},
		{
			name:   "20422 unsupported media type",
			item:   recordingConfigSourceItem{UniqueName: recordingConfigPtr("e20422"), Configuration: &twvoicev2.VoiceV2Configuration{ConfigurationType: "Recording"}},
			apiErr: &voiceml.APIError{StatusCode: 415, Code: 20422, Message: "The requested resource /v2/Configurations/Recording does not support this payload format"},
			code:   "20422",
			msg:    "does not support this payload format",
		},
		{
			name:   "400 code 400 name taken race",
			item:   recordingConfigSourceItem{UniqueName: recordingConfigPtr("race_name"), Configuration: &twvoicev2.VoiceV2Configuration{ConfigurationType: "Recording"}},
			apiErr: &voiceml.APIError{StatusCode: 400, Code: 400, Message: "Version number does not match, or friendly name already exists"},
			code:   "400",
			msg:    "friendly name already exists",
		},
		{
			name:   "20001 feature type refused",
			item:   recordingConfigSourceItem{UniqueName: recordingConfigPtr("bad_feat"), Configuration: &twvoicev2.VoiceV2Configuration{ConfigurationType: "Recording"}},
			apiErr: &voiceml.APIError{StatusCode: 400, Code: 20001, Message: "request body field configuration.features.null.type must be one of [transcriptionConfiguration]"},
			code:   "20001",
			msg:    "must be one of [transcriptionConfiguration]",
		},
		{
			name:   "non-APIError transport failure",
			item:   recordingConfigSourceItem{UniqueName: recordingConfigPtr("transport_fail"), Configuration: &twvoicev2.VoiceV2Configuration{ConfigurationType: "Recording"}},
			apiErr: errors.New("dial tcp: connection refused"),
			msg:    "connection refused",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			src := recordingConfigSourceFromItems(t, []recordingConfigSourceItem{tc.item})
			dst := &fakeRecordingConfigDest{createErr: map[string]error{deref(tc.item.UniqueName): tc.apiErr}}
			res, err := migrateRecordingConfigs(context.Background(), src, dst, Options{})
			if err != nil {
				t.Fatalf("per-item create refusal must not fail whole run: %v", err)
			}
			if len(res.Items) != 1 {
				t.Fatalf("Items = %+v", res.Items)
			}
			got := res.Items[0]
			if got.Status != StatusFailed {
				t.Errorf("Status = %q, want failed", got.Status)
			}
			if got.Detail != tc.apiErr.Error() {
				t.Errorf("Detail = %q, want %q", got.Detail, tc.apiErr.Error())
			}
			if !strings.Contains(got.Detail, tc.msg) {
				t.Errorf("Detail %q does not contain server message %q", got.Detail, tc.msg)
			}
			if tc.code != "" && !strings.Contains(got.Detail, tc.code) {
				t.Errorf("Detail %q does not contain code %s", got.Detail, tc.code)
			}
			if !res.HasFailures() || res.Count(StatusFailed) != 1 {
				t.Errorf("expected HasFailures and Count(failed)==1, got %+v", res)
			}
		})
	}
}

func TestRecordingConfigurations_SourcePagination(t *testing.T) {
	t.Run("follows next_token across three pages", func(t *testing.T) {
		var gotQueries []url.Values
		rt := recordingConfigTransportFunc(func(req *http.Request) (*http.Response, error) {
			gotQueries = append(gotQueries, req.URL.Query())
			switch len(gotQueries) {
			case 1:
				return recordingConfigHTTPResponse(http.StatusOK, `{"content":[{"id":"a","unique_name":"first"}],"meta":{"next_token":"tok2"}}`), nil
			case 2:
				return recordingConfigHTTPResponse(http.StatusOK, `{"content":[{"id":"b","unique_name":"second"}],"meta":{"next_token":"tok3"}}`), nil
			default:
				return recordingConfigHTTPResponse(http.StatusOK, `{"content":[{"id":"c"}],"meta":{"next_token":""}}`), nil
			}
		})
		items, err := listTwilioRecordingConfigs(recordingConfigTwilioAPI(rt).RequestHandler())
		if err != nil {
			t.Fatalf("listTwilioRecordingConfigs: %v", err)
		}
		if len(items) != 3 || items[0].ID != "a" || items[1].ID != "b" || items[2].ID != "c" {
			t.Errorf("items = %+v, want ids a, b, c", items)
		}
		if len(gotQueries) != 3 {
			t.Fatalf("got %d requests, want 3", len(gotQueries))
		}
		if _, ok := gotQueries[0]["pageToken"]; ok {
			t.Errorf("first page must omit pageToken, got %v", gotQueries[0])
		}
		if gotQueries[1].Get("pageToken") != "tok2" || gotQueries[2].Get("pageToken") != "tok3" {
			t.Errorf("subsequent pageTokens = %q, %q", gotQueries[1].Get("pageToken"), gotQueries[2].Get("pageToken"))
		}
	})

	t.Run("missing meta ends pagination", func(t *testing.T) {
		calls := 0
		rt := recordingConfigTransportFunc(func(*http.Request) (*http.Response, error) {
			calls++
			return recordingConfigHTTPResponse(http.StatusOK, `{"content":[{"id":"only"}]}`), nil
		})
		items, err := listTwilioRecordingConfigs(recordingConfigTwilioAPI(rt).RequestHandler())
		if err != nil {
			t.Fatalf("listTwilioRecordingConfigs: %v", err)
		}
		if len(items) != 1 || calls != 1 {
			t.Errorf("got %d items and %d calls, want 1 item and 1 call", len(items), calls)
		}
	})

	t.Run("repeated non-empty token terminates loop", func(t *testing.T) {
		calls := 0
		rt := recordingConfigTransportFunc(func(*http.Request) (*http.Response, error) {
			calls++
			return recordingConfigHTTPResponse(http.StatusOK, `{"content":[{"id":"x"}],"meta":{"next_token":"stuck"}}`), nil
		})
		items, err := listTwilioRecordingConfigs(recordingConfigTwilioAPI(rt).RequestHandler())
		if err != nil {
			t.Fatalf("listTwilioRecordingConfigs: %v", err)
		}
		if calls != 2 || len(items) != 2 {
			t.Errorf("expected loop to stop after 2 calls on repeated token, got %d calls and %d items", calls, len(items))
		}
	})

	t.Run("page two HTTP error aborts source listing", func(t *testing.T) {
		calls := 0
		rt := recordingConfigTransportFunc(func(*http.Request) (*http.Response, error) {
			calls++
			if calls == 1 {
				return recordingConfigHTTPResponse(http.StatusOK, `{"content":[{"id":"p1"}],"meta":{"next_token":"tok2"}}`), nil
			}
			return recordingConfigHTTPResponse(http.StatusBadRequest, `{"code":20001,"message":"bad token","status":400}`), nil
		})
		src := recordingConfigTwilioAPI(rt)
		res, err := migrateRecordingConfigs(context.Background(), src, &fakeRecordingConfigDest{}, Options{})
		if err == nil || !strings.Contains(err.Error(), "list Twilio recording configurations:") {
			t.Fatalf("expected page-2 source list error, got %v", err)
		}
		if len(res.Items) != 0 {
			t.Errorf("no items should be processed when source listing fails, got %+v", res.Items)
		}
	})
}

func TestRecordingConfigurations_DestinationPagination(t *testing.T) {
	t.Run("follows NextToken to page two", func(t *testing.T) {
		dst := &fakeRecordingConfigDest{
			pages: []*voiceml.VoiceV2RecordingConfigurationList{
				{
					Content: []voiceml.VoiceV2RecordingConfiguration{{UniqueName: recordingConfigPtr("one")}},
					Meta:    &voiceml.VoiceV2RecordingConfigurationListMeta{NextToken: recordingConfigPtr("next-2")},
				},
				{
					Content: []voiceml.VoiceV2RecordingConfiguration{{UniqueName: recordingConfigPtr("two")}},
					Meta:    &voiceml.VoiceV2RecordingConfigurationListMeta{NextToken: nil},
				},
			},
		}
		existing, err := listVoiceMLRecordingConfigs(context.Background(), dst)
		if err != nil {
			t.Fatalf("listVoiceMLRecordingConfigs: %v", err)
		}
		if len(existing) != 2 || deref(existing[0].UniqueName) != "one" || deref(existing[1].UniqueName) != "two" {
			t.Errorf("existing = %+v, want one, two", existing)
		}
		if len(dst.listCalls) != 2 {
			t.Fatalf("List called %d times, want 2", len(dst.listCalls))
		}
		if dst.listCalls[0].PageToken != nil {
			t.Errorf("first List PageToken = %v, want nil", *dst.listCalls[0].PageToken)
		}
		if dst.listCalls[1].PageToken == nil || *dst.listCalls[1].PageToken != "next-2" {
			t.Errorf("second List PageToken = %v, want next-2", dst.listCalls[1].PageToken)
		}
	})

	t.Run("nil page and nil Meta end pagination cleanly", func(t *testing.T) {
		dstNilPage := &fakeRecordingConfigDest{
			pages: []*voiceml.VoiceV2RecordingConfigurationList{
				{
					Content: []voiceml.VoiceV2RecordingConfiguration{{UniqueName: recordingConfigPtr("kept")}},
					Meta:    &voiceml.VoiceV2RecordingConfigurationListMeta{NextToken: recordingConfigPtr("more")},
				},
				nil,
			},
		}
		got, err := listVoiceMLRecordingConfigs(context.Background(), dstNilPage)
		if err != nil {
			t.Fatalf("nil page: %v", err)
		}
		if len(got) != 1 || deref(got[0].UniqueName) != "kept" {
			t.Errorf("nil page result = %+v, want the first page's item", got)
		}

		dstNilMeta := &fakeRecordingConfigDest{
			pages: []*voiceml.VoiceV2RecordingConfigurationList{{
				Content: []voiceml.VoiceV2RecordingConfiguration{{UniqueName: recordingConfigPtr("only")}},
			}},
		}
		got, err = listVoiceMLRecordingConfigs(context.Background(), dstNilMeta)
		if err != nil {
			t.Fatalf("nil meta: %v", err)
		}
		if len(got) != 1 || len(dstNilMeta.listCalls) != 1 {
			t.Errorf("nil meta result = %+v, calls = %d", got, len(dstNilMeta.listCalls))
		}
	})

	t.Run("repeated NextToken terminates loop", func(t *testing.T) {
		dst := &fakeRecordingConfigDest{
			pages: []*voiceml.VoiceV2RecordingConfigurationList{
				{Meta: &voiceml.VoiceV2RecordingConfigurationListMeta{NextToken: recordingConfigPtr("loop")}},
				{Meta: &voiceml.VoiceV2RecordingConfigurationListMeta{NextToken: recordingConfigPtr("loop")}},
			},
		}
		if _, err := listVoiceMLRecordingConfigs(context.Background(), dst); err != nil {
			t.Fatalf("listVoiceMLRecordingConfigs: %v", err)
		}
		if len(dst.listCalls) != 2 {
			t.Errorf("expected stop after 2 calls on repeated token, got %d", len(dst.listCalls))
		}
	})

	t.Run("page one and page two list errors abort migration", func(t *testing.T) {
		src := recordingConfigSourceFromItems(t, []recordingConfigSourceItem{{UniqueName: recordingConfigPtr("a")}})

		dstFirst := &fakeRecordingConfigDest{listErr: errors.New("destination page 1 down")}
		if _, err := migrateRecordingConfigs(context.Background(), src, dstFirst, Options{}); err == nil ||
			!strings.Contains(err.Error(), "list VoiceML recording configurations:") {
			t.Fatalf("expected first-page destination list error, got %v", err)
		}

		dstSecond := &fakeRecordingConfigDest{
			pages: []*voiceml.VoiceV2RecordingConfigurationList{{
				Meta: &voiceml.VoiceV2RecordingConfigurationListMeta{NextToken: recordingConfigPtr("tok2")},
			}},
			listErr: errors.New("destination page 2 down"),
		}
		res, err := migrateRecordingConfigs(context.Background(), src, dstSecond, Options{})
		if err == nil || !strings.Contains(err.Error(), "destination page 2 down") {
			t.Fatalf("expected second-page destination list error, got %v", err)
		}
		if len(res.Items) != 0 || len(dstSecond.created) != 0 {
			t.Errorf("nothing should be created when destination listing fails, got %+v", res.Items)
		}
	})
}
