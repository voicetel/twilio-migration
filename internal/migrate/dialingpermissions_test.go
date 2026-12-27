package migrate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	twilio "github.com/twilio/twilio-go"
	twclient "github.com/twilio/twilio-go/client"
	twvoice "github.com/twilio/twilio-go/rest/voice/v1"
	voiceml "github.com/voicetel/voiceml-go-sdk"
)

const dialingPermTestSID = "AC00000000000000000000000000abcd"

type dialingPermRoundTripFunc func(*http.Request) (*http.Response, error)

func (f dialingPermRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type fakeDialingPermSource struct {
	countries   []twvoice.VoiceV1DialingPermissionsCountry
	listErr     error
	settings    *twvoice.VoiceV1DialingPermissionsSettings
	settingsErr error

	listCalls     int
	settingsCalls int
}

func (f *fakeDialingPermSource) ListDialingPermissionsCountry(_ *twvoice.ListDialingPermissionsCountryParams) ([]twvoice.VoiceV1DialingPermissionsCountry, error) {
	f.listCalls++
	return f.countries, f.listErr
}

func (f *fakeDialingPermSource) FetchDialingPermissionsSettings() (*twvoice.VoiceV1DialingPermissionsSettings, error) {
	f.settingsCalls++
	return f.settings, f.settingsErr
}

type fakeDialingPermDest struct {
	listFn func(call int, params voiceml.ListVoiceV1DialingPermissionsCountriesParams) (*voiceml.VoiceV1DialingPermissionsCountryList, error)

	bulkErr error

	settings    *voiceml.VoiceV1DialingPermissionsSettings
	settingsErr error
	updateErr   error

	listParams []voiceml.ListVoiceV1DialingPermissionsCountriesParams
	bulkCalls  []voiceml.CreateVoiceV1DialingPermissionsBulkCountryUpdateParams
	updates    []voiceml.UpdateVoiceV1SettingsParams
	fetchCalls int
}

func (f *fakeDialingPermDest) ListDialingPermissionsCountries(_ context.Context, params voiceml.ListVoiceV1DialingPermissionsCountriesParams) (*voiceml.VoiceV1DialingPermissionsCountryList, error) {
	f.listParams = append(f.listParams, params)
	if f.listFn != nil {
		return f.listFn(len(f.listParams), params)
	}
	return &voiceml.VoiceV1DialingPermissionsCountryList{}, nil
}

func (f *fakeDialingPermDest) CreateDialingPermissionsBulkCountryUpdate(_ context.Context, params voiceml.CreateVoiceV1DialingPermissionsBulkCountryUpdateParams) (*voiceml.VoiceV1DialingPermissionsCountryBulkUpdate, error) {
	f.bulkCalls = append(f.bulkCalls, params)
	if f.bulkErr != nil {
		return nil, f.bulkErr
	}
	return &voiceml.VoiceV1DialingPermissionsCountryBulkUpdate{UpdateCount: 1, UpdateRequest: strp("accepted")}, nil
}

func (f *fakeDialingPermDest) FetchSettings(_ context.Context) (*voiceml.VoiceV1DialingPermissionsSettings, error) {
	f.fetchCalls++
	return f.settings, f.settingsErr
}

func (f *fakeDialingPermDest) UpdateSettings(_ context.Context, params voiceml.UpdateVoiceV1SettingsParams) (*voiceml.VoiceV1DialingPermissionsSettings, error) {
	f.updates = append(f.updates, params)
	if f.updateErr != nil {
		return nil, f.updateErr
	}
	return &voiceml.VoiceV1DialingPermissionsSettings{DialingPermissionsInheritance: params.DialingPermissionsInheritance}, nil
}

func dialingPermTwCountry(iso string, low, special, toll bool) twvoice.VoiceV1DialingPermissionsCountry {
	return twvoice.VoiceV1DialingPermissionsCountry{
		IsoCode:                         strp(iso),
		LowRiskNumbersEnabled:           boolp(low),
		HighRiskSpecialNumbersEnabled:   boolp(special),
		HighRiskTollfraudNumbersEnabled: boolp(toll),
	}
}

func dialingPermVMCountry(iso string, low, special, toll bool) voiceml.VoiceV1DialingPermissionsCountry {
	return voiceml.VoiceV1DialingPermissionsCountry{
		IsoCode:                         strp(iso),
		LowRiskNumbersEnabled:           voiceml.Bool(low),
		HighRiskSpecialNumbersEnabled:   voiceml.Bool(special),
		HighRiskTollfraudNumbersEnabled: voiceml.Bool(toll),
	}
}

func dialingPermFindItem(t *testing.T, items []ItemResult, id string) ItemResult {
	t.Helper()
	for _, it := range items {
		if it.ID == id {
			return it
		}
	}
	t.Fatalf("item %q not found in %+v", id, items)
	return ItemResult{}
}

// decodeBulkEntriesStrict unmarshals UpdateRequest into maps and verifies that
// every entry carries exactly the four required keys and that all three flag
// values are non-null JSON booleans.
func decodeBulkEntriesStrict(t *testing.T, raw string) []map[string]any {
	t.Helper()
	var entries []map[string]any
	if err := json.Unmarshal([]byte(raw), &entries); err != nil {
		t.Fatalf("UpdateRequest is not a JSON array of objects: %v (raw=%q)", err, raw)
	}
	for i, e := range entries {
		if len(e) != 4 {
			t.Fatalf("entry %d has %d keys, want 4: %v", i, len(e), e)
		}
		iso, ok := e["iso_code"].(string)
		if !ok || iso == "" {
			t.Fatalf("entry %d iso_code is not a non-empty string: %v", i, e["iso_code"])
		}
		for _, key := range []string{"low_risk_numbers_enabled", "high_risk_special_numbers_enabled", "high_risk_tollfraud_numbers_enabled"} {
			if _, ok := e[key].(bool); !ok {
				t.Fatalf("entry %d (%s) key %s is not a non-null JSON boolean: %v", i, iso, key, e[key])
			}
		}
	}
	return entries
}

func TestDialingPermissions_NameAndEmptyWiring(t *testing.T) {
	m := DialingPermissions{}
	if got := m.Name(); got != "dialing-permissions" {
		t.Fatalf("Name() = %q, want dialing-permissions", got)
	}

	clients, cleanup := newWiringTestClients(t)
	defer cleanup()

	res, err := m.Migrate(context.Background(), clients, Options{})
	if err != nil {
		t.Fatalf("Migrate against empty {} doubles: %v", err)
	}
	if res.Resource != "dialing-permissions" {
		t.Errorf("Resource = %q, want dialing-permissions", res.Resource)
	}
	if len(res.Items) != 1 || res.Items[0].ID != dialingPermInheritanceID || res.Items[0].Status != StatusSkipped {
		t.Fatalf("empty {} items = %+v, want one skipped inheritance item", res.Items)
	}
	if res.Items[0].Detail != "already equal on VoiceML" {
		t.Errorf("inheritance skip detail = %q", res.Items[0].Detail)
	}

	// Dry-run also writes nothing and plans cleanly on empty responses.
	resDry, err := m.Migrate(context.Background(), clients, Options{DryRun: true})
	if err != nil || len(resDry.Items) != 1 || resDry.Items[0].Status != StatusSkipped {
		t.Fatalf("dry-run empty {} = %+v, err=%v", resDry, err)
	}
}

// newDialingPermRealClients wires the REAL twilio-go Voice v1 service (over a
// local in-process RoundTripper) and REAL voiceml-go-sdk client (over a local
// httptest.Server) into Clients, for testing DialingPermissions{}.Migrate.
func newDialingPermRealClients(t *testing.T, twRT http.RoundTripper, vmHandler http.Handler) *Clients {
	t.Helper()

	srv := httptest.NewServer(vmHandler)
	t.Cleanup(srv.Close)

	rc := twilio.NewRestClientWithParams(twilio.ClientParams{
		Client: &twclient.Client{
			Credentials: twclient.NewCredentials(dialingPermTestSID, "twiliotoken0000000000000000000"),
			HTTPClient:  &http.Client{Transport: twRT},
		},
	})

	vc, err := voiceml.NewClient(voiceml.ClientOptions{
		AccountSid: dialingPermTestSID,
		AuthToken:  "voicemltoken000000000000000000",
		BaseURL:    srv.URL,
		MaxRetries: voiceml.Int(0),
	})
	if err != nil {
		t.Fatalf("voiceml.NewClient: %v", err)
	}

	return &Clients{
		TwilioVoice: rc.VoiceV1,
		VoiceML:     vc,
	}
}

func dialingPermHTTPResponse(req *http.Request, status int, body string) *http.Response {
	return &http.Response{
		Request:    req,
		StatusCode: status,
		Status:     fmt.Sprintf("%d %s", status, http.StatusText(status)),
		Proto:      "HTTP/1.1",
		ProtoMajor: 1,
		ProtoMinor: 1,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func TestDialingPermissions_MigrateRealClientsMultiPage(t *testing.T) {
	var twPageTokens []string
	twRT := dialingPermRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		switch {
		case req.Method == http.MethodGet && req.URL.Path == "/v1/DialingPermissions/Countries":
			tok := req.URL.Query().Get("PageToken")
			twPageTokens = append(twPageTokens, tok)
			switch tok {
			case "":
				return dialingPermHTTPResponse(req, http.StatusOK, `{
					"content": [
						{"iso_code":"GB","low_risk_numbers_enabled":false,"high_risk_special_numbers_enabled":true,"high_risk_tollfraud_numbers_enabled":false},
						{"iso_code":"US","low_risk_numbers_enabled":true,"high_risk_special_numbers_enabled":false,"high_risk_tollfraud_numbers_enabled":true}
					],
					"meta": {"next_page_url":"https://voice.twilio.com/v1/DialingPermissions/Countries?PageSize=50&PageToken=PT2&Page=1"}
				}`), nil
			case "PT2":
				return dialingPermHTTPResponse(req, http.StatusOK, `{
					"content": [
						{"iso_code":"DE","low_risk_numbers_enabled":false,"high_risk_special_numbers_enabled":false,"high_risk_tollfraud_numbers_enabled":false}
					],
					"meta": {"next_page_url":null}
				}`), nil
			default:
				return dialingPermHTTPResponse(req, http.StatusBadRequest, `{"message":"unexpected page token"}`), nil
			}
		case req.Method == http.MethodGet && req.URL.Path == "/v1/Settings":
			return dialingPermHTTPResponse(req, http.StatusOK, `{"dialing_permissions_inheritance":false,"url":"https://voice.twilio.com/v1/Settings"}`), nil
		default:
			return nil, fmt.Errorf("unexpected Twilio request %s %s", req.Method, req.URL.String())
		}
	})

	var vmTokens []string
	bulkPayloads := make([]string, 0)
	settingsPosts := make([]string, 0)

	vmHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/DialingPermissions/Countries":
			tok := r.URL.Query().Get("PageToken")
			vmTokens = append(vmTokens, tok)
			switch tok {
			case "":
				_, _ = w.Write([]byte(`{
					"content": [
						{"iso_code":"GB","low_risk_numbers_enabled":false,"high_risk_special_numbers_enabled":false,"high_risk_tollfraud_numbers_enabled":false},
						{"iso_code":"US","low_risk_numbers_enabled":true,"high_risk_special_numbers_enabled":false,"high_risk_tollfraud_numbers_enabled":true}
					],
					"meta": {"next_page_url":"https://voice.twilio.com/v1/DialingPermissions/Countries?PageSize=1000&PageToken=vmTok2&Page=1"}
				}`))
			case "vmTok2":
				_, _ = w.Write([]byte(`{
					"content": [
						{"iso_code":"DE","low_risk_numbers_enabled":true,"high_risk_special_numbers_enabled":false,"high_risk_tollfraud_numbers_enabled":false},
						{"iso_code":"FR","low_risk_numbers_enabled":true,"high_risk_special_numbers_enabled":false,"high_risk_tollfraud_numbers_enabled":true}
					],
					"meta": {"next_page_url":null}
				}`))
			default:
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"code":20001,"message":"unexpected token","status":400}`))
			}
		case r.Method == http.MethodGet && r.URL.Path == "/v1/Settings":
			_, _ = w.Write([]byte(`{"dialing_permissions_inheritance":true}`))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/DialingPermissions/BulkCountryUpdates":
			if err := r.ParseForm(); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			bulkPayloads = append(bulkPayloads, r.PostForm.Get("UpdateRequest"))
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"update_count":2,"update_request":"accepted"}`))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/Settings":
			if err := r.ParseForm(); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			settingsPosts = append(settingsPosts, r.PostForm.Get("DialingPermissionsInheritance"))
			w.WriteHeader(http.StatusAccepted)
			_, _ = w.Write([]byte(`{"dialing_permissions_inheritance":false}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"code":20404,"message":"not found","status":404}`))
		}
	})

	clients := newDialingPermRealClients(t, twRT, vmHandler)
	res, err := (DialingPermissions{}).Migrate(context.Background(), clients, Options{})
	if err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	if res.Resource != "dialing-permissions" || res.HasFailures() {
		t.Fatalf("unexpected result: %+v", res)
	}

	// Twilio source pages both read (auto-paginated by twilio-go), and VoiceML
	// pages both read (PageToken and Page forwarded from NextPageURL).
	if len(twPageTokens) != 2 || twPageTokens[0] != "" || twPageTokens[1] != "PT2" {
		t.Errorf("Twilio page tokens = %v, want ['', 'PT2']", twPageTokens)
	}
	if len(vmTokens) != 2 || vmTokens[0] != "" || vmTokens[1] != "vmTok2" {
		t.Errorf("VoiceML page tokens = %v, want ['', 'vmTok2']", vmTokens)
	}

	if len(bulkPayloads) != 1 {
		t.Fatalf("bulk POST count = %d, want exactly 1", len(bulkPayloads))
	}
	entries := decodeBulkEntriesStrict(t, bulkPayloads[0])
	if len(entries) != 2 || entries[0]["iso_code"] != "GB" || entries[1]["iso_code"] != "DE" {
		t.Fatalf("bulk entries = %+v, want only differing GB and DE in source order", entries)
	}
	if entries[0]["high_risk_special_numbers_enabled"] != true || entries[1]["low_risk_numbers_enabled"] != false {
		t.Errorf("bulk flags wrong: %+v", entries)
	}

	// US is equal on VoiceML -> skipped. FR exists only on VoiceML -> untouched, no item.
	if len(res.Items) != 4 {
		t.Fatalf("item count = %d, want 4 (GB, US, DE, inheritance): %+v", len(res.Items), res.Items)
	}
	if res.Items[0].ID != "GB" || res.Items[0].Status != StatusCreated {
		t.Errorf("item 0 = %+v, want created GB", res.Items[0])
	}
	if res.Items[1].ID != "US" || res.Items[1].Status != StatusSkipped || res.Items[1].Detail != "already equal on VoiceML" {
		t.Errorf("item 1 = %+v, want skipped US", res.Items[1])
	}
	if res.Items[2].ID != "DE" || res.Items[2].Status != StatusCreated || !strings.Contains(res.Items[2].Detail, "WARNING") {
		t.Errorf("item 2 = %+v, want created DE with low-risk phone_regions warning", res.Items[2])
	}
	if res.Items[3].ID != dialingPermInheritanceID || res.Items[3].Status != StatusCreated {
		t.Errorf("item 3 = %+v, want created inheritance", res.Items[3])
	}
	if len(settingsPosts) != 1 || settingsPosts[0] != "false" {
		t.Errorf("settings POST values = %v, want [false]", settingsPosts)
	}
}

func TestDialingPermissions_MigrateRealClientsErrors(t *testing.T) {
	t.Run("Twilio page two failure returned by Migrate", func(t *testing.T) {
		twRT := dialingPermRoundTripFunc(func(req *http.Request) (*http.Response, error) {
			if req.URL.Query().Get("PageToken") == "" {
				return dialingPermHTTPResponse(req, http.StatusOK, `{"content":[{"iso_code":"US"}],"meta":{"next_page_url":"https://voice.twilio.com/v1/DialingPermissions/Countries?PageToken=p2"}}`), nil
			}
			return dialingPermHTTPResponse(req, http.StatusOK, `{not-valid-json`), nil
		})
		clients := newDialingPermRealClients(t, twRT, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{}`))
		}))

		res, err := (DialingPermissions{}).Migrate(context.Background(), clients, Options{})
		if err == nil || !strings.Contains(err.Error(), "list Twilio dialing permissions countries") {
			t.Fatalf("err = %v, want wrapped Twilio list error", err)
		}
		if res.Resource != "dialing-permissions" || len(res.Items) != 0 {
			t.Errorf("result on list failure = %+v", res)
		}
	})

	t.Run("VoiceML list refusal returned by Migrate with server message and no writes", func(t *testing.T) {
		twRT := dialingPermRoundTripFunc(func(req *http.Request) (*http.Response, error) {
			return dialingPermHTTPResponse(req, http.StatusOK, `{"content":[],"meta":{"next_page_url":null}}`), nil
		})
		posts := 0
		vmHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if r.Method == http.MethodPost {
				posts++
			}
			if r.URL.Path == "/v1/DialingPermissions/Countries" {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"code":20001,"message":"countries unavailable for tenant","status":400}`))
				return
			}
			_, _ = w.Write([]byte(`{}`))
		})
		clients := newDialingPermRealClients(t, twRT, vmHandler)

		res, err := (DialingPermissions{}).Migrate(context.Background(), clients, Options{})
		if err == nil || !strings.Contains(err.Error(), "list VoiceML dialing permissions countries") ||
			!strings.Contains(err.Error(), "countries unavailable for tenant") {
			t.Fatalf("err = %v, want wrapped VoiceML APIError message", err)
		}
		if len(res.Items) != 0 || posts != 0 {
			t.Errorf("expected no items and zero POST writes, got items=%+v posts=%d", res.Items, posts)
		}
	})
}

func TestMigrateDialingPermissions_Countries(t *testing.T) {
	defaultSettings := &twvoice.VoiceV1DialingPermissionsSettings{DialingPermissionsInheritance: boolp(true)}
	defaultVMSettings := &voiceml.VoiceV1DialingPermissionsSettings{DialingPermissionsInheritance: voiceml.Bool(true)}

	cases := []struct {
		name       string
		src        []twvoice.VoiceV1DialingPermissionsCountry
		dst        []voiceml.VoiceV1DialingPermissionsCountry
		dryRun     bool
		bulkErr    error
		wantErr    bool
		wantCounts map[ItemStatus]int
		check      func(t *testing.T, res Result, dst *fakeDialingPermDest)
	}{
		{
			name:       "all equal skips every country and sends no bulk call",
			src:        []twvoice.VoiceV1DialingPermissionsCountry{dialingPermTwCountry("US", true, false, true), dialingPermTwCountry("GB", false, true, false)},
			dst:        []voiceml.VoiceV1DialingPermissionsCountry{dialingPermVMCountry("US", true, false, true), dialingPermVMCountry("gb", false, true, false)},
			wantCounts: map[ItemStatus]int{StatusSkipped: 3},
			check: func(t *testing.T, res Result, dst *fakeDialingPermDest) {
				t.Helper()
				if len(dst.bulkCalls) != 0 {
					t.Errorf("bulk calls = %d, want 0 when nothing differs", len(dst.bulkCalls))
				}
				if got := dialingPermFindItem(t, res.Items, "US"); got.Detail != "already equal on VoiceML" {
					t.Errorf("skip detail = %q", got.Detail)
				}
			},
		},
		{
			name: "one bulk call with only differing countries and all three non-null flags",
			src: []twvoice.VoiceV1DialingPermissionsCountry{
				dialingPermTwCountry("GB", true, true, false),  // low off->on
				dialingPermTwCountry("US", false, true, true),  // low on->off
				dialingPermTwCountry("FR", false, false, true), // toll off->on only
				dialingPermTwCountry("DE", false, false, false),
				dialingPermTwCountry("AU", true, false, true), // low+toll
			},
			dst: []voiceml.VoiceV1DialingPermissionsCountry{
				dialingPermVMCountry("GB", false, true, false),
				dialingPermVMCountry("US", true, true, true),
				dialingPermVMCountry("FR", false, false, false),
				dialingPermVMCountry("DE", false, false, false),
				dialingPermVMCountry("AU", false, false, false),
			},
			wantCounts: map[ItemStatus]int{StatusCreated: 4, StatusSkipped: 2},
			check: func(t *testing.T, res Result, dst *fakeDialingPermDest) {
				t.Helper()
				if len(dst.bulkCalls) != 1 {
					t.Fatalf("bulk calls = %d, want 1", len(dst.bulkCalls))
				}
				entries := decodeBulkEntriesStrict(t, dst.bulkCalls[0].UpdateRequest)
				wantOrder := []string{"GB", "US", "FR", "AU"}
				if len(entries) != len(wantOrder) {
					t.Fatalf("entries = %v, want %d entries", entries, len(wantOrder))
				}
				for i, iso := range wantOrder {
					if entries[i]["iso_code"] != iso {
						t.Errorf("entry %d iso = %v, want %s (source order)", i, entries[i]["iso_code"], iso)
					}
				}
				// FR changed only toll-fraud: no low-risk phone_regions note, but toll-fraud enforcement note present.
				fr := dialingPermFindItem(t, res.Items, "FR")
				if strings.Contains(fr.Detail, "phone_regions") || !strings.Contains(fr.Detail, "not enforced") {
					t.Errorf("FR detail = %q", fr.Detail)
				}
				// GB low-risk on: appended to phone_regions note.
				gb := dialingPermFindItem(t, res.Items, "GB")
				if !strings.Contains(gb.Detail, "appended") || !strings.Contains(gb.Detail, "phone_regions") {
					t.Errorf("GB detail = %q", gb.Detail)
				}
				// US low-risk off: phone_regions removal warning naming national-format default and empty-list effect.
				us := dialingPermFindItem(t, res.Items, "US")
				for _, wantSub := range []string{"phone_regions", "WARNING", "first phone_regions entry", "national-format default", "disables outbound calls"} {
					if !strings.Contains(us.Detail, wantSub) {
						t.Errorf("US low-risk-off detail missing %q: %q", wantSub, us.Detail)
					}
				}
			},
		},
		{
			name: "dry-run plans differing countries and never calls bulk write",
			src: []twvoice.VoiceV1DialingPermissionsCountry{
				dialingPermTwCountry("GB", true, true, false),
				dialingPermTwCountry("US", false, false, false),
			},
			dst: []voiceml.VoiceV1DialingPermissionsCountry{
				dialingPermVMCountry("GB", false, true, false),
				dialingPermVMCountry("US", false, false, false),
			},
			dryRun:     true,
			wantCounts: map[ItemStatus]int{StatusPlanned: 1, StatusSkipped: 2},
			check: func(t *testing.T, res Result, dst *fakeDialingPermDest) {
				t.Helper()
				if len(dst.bulkCalls) != 0 || len(dst.updates) != 0 {
					t.Errorf("dry-run wrote to VoiceML: bulk=%d updates=%d", len(dst.bulkCalls), len(dst.updates))
				}
				gb := dialingPermFindItem(t, res.Items, "GB")
				if gb.Status != StatusPlanned || !strings.Contains(gb.Detail, "apply low_risk=true") {
					t.Errorf("dry-run GB = %+v", gb)
				}
			},
		},
		{
			name: "bulk API error fails every batch item with server message and does not poison other items",
			src: []twvoice.VoiceV1DialingPermissionsCountry{
				dialingPermTwCountry("GB", true, false, false),
				dialingPermTwCountry("US", true, false, true),
				dialingPermTwCountry("DE", false, false, false),
			},
			dst: []voiceml.VoiceV1DialingPermissionsCountry{
				dialingPermVMCountry("GB", false, false, false),
				dialingPermVMCountry("US", false, false, false),
				dialingPermVMCountry("DE", false, false, false),
			},
			bulkErr:    &voiceml.APIError{StatusCode: http.StatusBadRequest, Code: 400, Message: "Duplicate entry found in request for GB"},
			wantCounts: map[ItemStatus]int{StatusFailed: 2, StatusSkipped: 2},
			check: func(t *testing.T, res Result, dst *fakeDialingPermDest) {
				t.Helper()
				if len(dst.bulkCalls) != 1 {
					t.Fatalf("bulk calls = %d, want 1", len(dst.bulkCalls))
				}
				for _, iso := range []string{"GB", "US"} {
					it := dialingPermFindItem(t, res.Items, iso)
					if it.Status != StatusFailed || !strings.Contains(it.Detail, "Duplicate entry found in request for GB") {
						t.Errorf("batch item %s = %+v, want failed with server message", iso, it)
					}
				}
				if got := dialingPermFindItem(t, res.Items, "DE"); got.Status != StatusSkipped {
					t.Errorf("equal item DE status = %s, want skipped despite bulk failure", got.Status)
				}
				// Inheritance (already equal) is still reconciled independently.
				if got := dialingPermFindItem(t, res.Items, dialingPermInheritanceID); got.Status != StatusSkipped {
					t.Errorf("inheritance status = %s, want skipped", got.Status)
				}
			},
		},
		{
			name: "countries not listed by VoiceML are skipped with reason and never sent in bulk; VoiceML-only untouched",
			src: []twvoice.VoiceV1DialingPermissionsCountry{
				dialingPermTwCountry("CA", false, false, false), // all-false but absent on VoiceML: not "already equal"
				dialingPermTwCountry("US", true, false, false),
			},
			dst: []voiceml.VoiceV1DialingPermissionsCountry{
				dialingPermVMCountry("US", false, false, false),
				dialingPermVMCountry("GB", true, true, true), // only on VoiceML: left alone, no item
			},
			wantCounts: map[ItemStatus]int{StatusSkipped: 2, StatusCreated: 1},
			check: func(t *testing.T, res Result, dst *fakeDialingPermDest) {
				t.Helper()
				if len(res.Items) != 3 {
					t.Fatalf("items = %+v, want US, CA, inheritance (no item for VoiceML-only GB)", res.Items)
				}
				ca := dialingPermFindItem(t, res.Items, "CA")
				if !strings.Contains(ca.Detail, "not listed by VoiceML") {
					t.Errorf("CA detail = %q, want not-listed reason", ca.Detail)
				}
				entries := decodeBulkEntriesStrict(t, dst.bulkCalls[0].UpdateRequest)
				if len(entries) != 1 || entries[0]["iso_code"] != "US" {
					t.Errorf("bulk entries = %+v, want only US (unsupported CA excluded so batch cannot fail)", entries)
				}
			},
		},
		{
			name: "duplicate source ISO codes are de-duplicated case-insensitively and never repeated in bulk",
			src: []twvoice.VoiceV1DialingPermissionsCountry{
				dialingPermTwCountry("US", false, false, false),
				dialingPermTwCountry("us", true, true, true),
				dialingPermTwCountry("GB", true, false, false),
				dialingPermTwCountry("gb", false, false, false),
			},
			dst: []voiceml.VoiceV1DialingPermissionsCountry{
				dialingPermVMCountry("US", true, false, false),
				dialingPermVMCountry("GB", true, false, false),
			},
			wantCounts: map[ItemStatus]int{StatusCreated: 1, StatusSkipped: 2},
			check: func(t *testing.T, res Result, dst *fakeDialingPermDest) {
				t.Helper()
				if len(res.Items) != 3 {
					t.Fatalf("items = %+v, want one per unique ISO plus inheritance", res.Items)
				}
				entries := decodeBulkEntriesStrict(t, dst.bulkCalls[0].UpdateRequest)
				if len(entries) != 1 || entries[0]["iso_code"] != "US" || entries[0]["low_risk_numbers_enabled"] != false {
					t.Errorf("entries = %+v, want single US entry using first source occurrence flags", entries)
				}
			},
		},
		{
			name: "empty and nil source ISO codes fail cleanly and never reach bulk",
			src: []twvoice.VoiceV1DialingPermissionsCountry{
				{IsoCode: nil, LowRiskNumbersEnabled: boolp(true)},
				{IsoCode: strp(""), LowRiskNumbersEnabled: boolp(false)},
				dialingPermTwCountry("GB", true, false, false),
			},
			dst: []voiceml.VoiceV1DialingPermissionsCountry{
				{IsoCode: nil, LowRiskNumbersEnabled: voiceml.Bool(true)},
				{IsoCode: strp(""), LowRiskNumbersEnabled: voiceml.Bool(true)},
				dialingPermVMCountry("GB", false, false, false),
			},
			wantCounts: map[ItemStatus]int{StatusFailed: 1, StatusCreated: 1, StatusSkipped: 1},
			check: func(t *testing.T, res Result, dst *fakeDialingPermDest) {
				t.Helper()
				failed := dialingPermFindItem(t, res.Items, "")
				if failed.Status != StatusFailed || failed.Detail != "source country has no iso_code" {
					t.Errorf("empty ISO item = %+v", failed)
				}
				entries := decodeBulkEntriesStrict(t, dst.bulkCalls[0].UpdateRequest)
				if len(entries) != 1 || entries[0]["iso_code"] != "GB" {
					t.Errorf("entries = %+v, want only GB", entries)
				}
			},
		},
		{
			name: "nil flag pointers compare as false and send concrete booleans when changed",
			src: []twvoice.VoiceV1DialingPermissionsCountry{
				{IsoCode: strp("US")}, // all nil -> false
				{IsoCode: strp("GB"), LowRiskNumbersEnabled: boolp(true)},
			},
			dst: []voiceml.VoiceV1DialingPermissionsCountry{
				{IsoCode: strp("US")},
				{IsoCode: strp("GB")},
			},
			wantCounts: map[ItemStatus]int{StatusSkipped: 2, StatusCreated: 1},
			check: func(t *testing.T, res Result, dst *fakeDialingPermDest) {
				t.Helper()
				entries := decodeBulkEntriesStrict(t, dst.bulkCalls[0].UpdateRequest)
				if len(entries) != 1 || entries[0]["low_risk_numbers_enabled"] != true ||
					entries[0]["high_risk_special_numbers_enabled"] != false || entries[0]["high_risk_tollfraud_numbers_enabled"] != false {
					t.Errorf("entries = %+v", entries)
				}
			},
		},
		{
			name: "QY and VA low-risk stored on country row detail caveats",
			src: []twvoice.VoiceV1DialingPermissionsCountry{
				dialingPermTwCountry("QY", true, false, false),
				dialingPermTwCountry("VA", false, false, false),
			},
			dst: []voiceml.VoiceV1DialingPermissionsCountry{
				dialingPermVMCountry("QY", false, false, false),
				dialingPermVMCountry("VA", true, false, false),
			},
			wantCounts: map[ItemStatus]int{StatusCreated: 2, StatusSkipped: 1},
			check: func(t *testing.T, res Result, _ *fakeDialingPermDest) {
				t.Helper()
				for _, iso := range []string{"QY", "VA"} {
					d := dialingPermFindItem(t, res.Items, iso).Detail
					if !strings.Contains(d, "country row") || !strings.Contains(d, "phone_regions") || strings.Contains(d, "WARNING") {
						t.Errorf("%s detail = %q", iso, d)
					}
				}
			},
		},
		{
			name: "US high-risk special turning on notes premium 900 block; turning off does not",
			src: []twvoice.VoiceV1DialingPermissionsCountry{
				dialingPermTwCountry("US", false, true, false),
				dialingPermTwCountry("GB", false, false, false),
			},
			dst: []voiceml.VoiceV1DialingPermissionsCountry{
				dialingPermVMCountry("US", false, false, false),
				dialingPermVMCountry("GB", false, true, false),
			},
			wantCounts: map[ItemStatus]int{StatusCreated: 2, StatusSkipped: 1},
			check: func(t *testing.T, res Result, _ *fakeDialingPermDest) {
				t.Helper()
				if d := dialingPermFindItem(t, res.Items, "US").Detail; !strings.Contains(d, "+1 900") {
					t.Errorf("US special-on detail = %q", d)
				}
				if d := dialingPermFindItem(t, res.Items, "GB").Detail; strings.Contains(d, "+1 900") {
					t.Errorf("GB special detail should not mention US premium 900: %q", d)
				}
			},
		},
		{
			name:    "Twilio list failure returns wrapped error and touches nothing else",
			src:     nil,
			dst:     nil,
			wantErr: true,
		},
	}

	// Handle the standalone source-list error case cleanly inside the runner.
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			src := &fakeDialingPermSource{
				countries: tc.src,
				settings:  defaultSettings,
			}
			if tc.wantErr {
				src.listErr = errors.New("twilio voice v1 unreachable")
			}
			dst := &fakeDialingPermDest{
				settings: defaultVMSettings,
				bulkErr:  tc.bulkErr,
			}
			if !tc.wantErr {
				countries := tc.dst
				dst.listFn = func(_ int, _ voiceml.ListVoiceV1DialingPermissionsCountriesParams) (*voiceml.VoiceV1DialingPermissionsCountryList, error) {
					return &voiceml.VoiceV1DialingPermissionsCountryList{Content: countries}, nil
				}
			}

			res, err := migrateDialingPermissions(context.Background(), src, dst, Options{DryRun: tc.dryRun})
			if tc.wantErr {
				if err == nil || !strings.Contains(err.Error(), "list Twilio dialing permissions countries") || !errors.Is(err, src.listErr) {
					t.Fatalf("err = %v, want wrapped Twilio list error", err)
				}
				if len(dst.listParams) != 0 || src.settingsCalls != 0 {
					t.Errorf("calls after source list failure: dst lists=%d src settings=%d", len(dst.listParams), src.settingsCalls)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			for status, want := range tc.wantCounts {
				if got := res.Count(status); got != want {
					t.Errorf("count(%s) = %d, want %d; items=%+v", status, got, want, res.Items)
				}
			}
			totalCounted := 0
			for _, n := range tc.wantCounts {
				totalCounted += n
			}
			if totalCounted != len(res.Items) {
				t.Errorf("item statuses %v do not account for all %d items: %+v", tc.wantCounts, len(res.Items), res.Items)
			}
			if tc.check != nil {
				tc.check(t, res, dst)
			}
		})
	}

	// US special turning off never mentions premium 900 (covers iso == US with want.special false).
	t.Run("US special off has no premium-on note", func(t *testing.T) {
		src := &fakeDialingPermSource{
			countries: []twvoice.VoiceV1DialingPermissionsCountry{dialingPermTwCountry("US", false, false, false)},
			settings:  defaultSettings,
		}
		dst := &fakeDialingPermDest{
			settings: defaultVMSettings,
			listFn: func(_ int, _ voiceml.ListVoiceV1DialingPermissionsCountriesParams) (*voiceml.VoiceV1DialingPermissionsCountryList, error) {
				return &voiceml.VoiceV1DialingPermissionsCountryList{Content: []voiceml.VoiceV1DialingPermissionsCountry{
					dialingPermVMCountry("US", false, true, false),
				}}, nil
			},
		}
		res, err := migrateDialingPermissions(context.Background(), src, dst, Options{})
		if err != nil {
			t.Fatal(err)
		}
		if d := dialingPermFindItem(t, res.Items, "US").Detail; strings.Contains(d, "+1 900") {
			t.Errorf("US special-off detail = %q", d)
		}
	})
}

func TestMigrateDialingPermissions_DestinationPagingAndErrors(t *testing.T) {
	tw := []twvoice.VoiceV1DialingPermissionsCountry{
		dialingPermTwCountry("GB", true, false, false),
		dialingPermTwCountry("FR", false, true, false),
	}

	cases := []struct {
		name      string
		listFn    func(call int, params voiceml.ListVoiceV1DialingPermissionsCountriesParams) (*voiceml.VoiceV1DialingPermissionsCountryList, error)
		wantErr   string
		wantCalls int
		check     func(t *testing.T, res Result, dst *fakeDialingPermDest)
	}{
		{
			name: "item on page two is seen and skipped not duplicated; token and page forwarded",
			listFn: func(call int, params voiceml.ListVoiceV1DialingPermissionsCountriesParams) (*voiceml.VoiceV1DialingPermissionsCountryList, error) {
				switch call {
				case 1:
					if voiceml.IntValue(params.PageSize) != 1000 {
						return nil, fmt.Errorf("PageSize = %v, want 1000", params.PageSize)
					}
					return &voiceml.VoiceV1DialingPermissionsCountryList{
						Content: []voiceml.VoiceV1DialingPermissionsCountry{dialingPermVMCountry("GB", true, false, false)},
						Meta: voiceml.VoiceV1Meta{
							NextPageURL: strp("https://voice.twilio.com/v1/DialingPermissions/Countries?PageSize=1000&PageToken=tok2&Page=1"),
						},
					}, nil
				case 2:
					if params.PageToken != "tok2" || voiceml.IntValue(params.Page) != 1 {
						return nil, fmt.Errorf("page 2 params = %+v, want PageToken=tok2 Page=1", params.ListPageParams)
					}
					return &voiceml.VoiceV1DialingPermissionsCountryList{
						Content: []voiceml.VoiceV1DialingPermissionsCountry{dialingPermVMCountry("FR", false, true, false)},
						Meta:    voiceml.VoiceV1Meta{NextPageURL: nil},
					}, nil
				default:
					return nil, fmt.Errorf("unexpected call %d", call)
				}
			},
			wantCalls: 2,
			check: func(t *testing.T, res Result, dst *fakeDialingPermDest) {
				t.Helper()
				if len(dst.bulkCalls) != 0 {
					t.Errorf("bulk calls = %d, want 0 since both GB (page 1) and FR (page 2) already match", len(dst.bulkCalls))
				}
				if res.Count(StatusSkipped) != 3 { // GB, FR, inheritance
					t.Errorf("skipped = %d, items = %+v", res.Count(StatusSkipped), res.Items)
				}
			},
		},
		{
			name: "next page URL without Page leaves Page unset and uses token",
			listFn: func(call int, params voiceml.ListVoiceV1DialingPermissionsCountriesParams) (*voiceml.VoiceV1DialingPermissionsCountryList, error) {
				if call == 1 {
					return &voiceml.VoiceV1DialingPermissionsCountryList{
						Meta: voiceml.VoiceV1Meta{NextPageURL: strp("https://voice.twilio.com/v1/DialingPermissions/Countries?PageToken=onlytok")},
					}, nil
				}
				if params.PageToken != "onlytok" || params.Page != nil {
					return nil, fmt.Errorf("params = %+v", params.ListPageParams)
				}
				return &voiceml.VoiceV1DialingPermissionsCountryList{}, nil
			},
			wantCalls: 2,
		},
		{
			name: "repeating next page URL stops instead of looping forever",
			listFn: func(_ int, _ voiceml.ListVoiceV1DialingPermissionsCountriesParams) (*voiceml.VoiceV1DialingPermissionsCountryList, error) {
				return &voiceml.VoiceV1DialingPermissionsCountryList{
					Content: []voiceml.VoiceV1DialingPermissionsCountry{dialingPermVMCountry("GB", true, false, false)},
					Meta:    voiceml.VoiceV1Meta{NextPageURL: strp("https://voice.twilio.com/v1/DialingPermissions/Countries?PageToken=loop")},
				}, nil
			},
			wantCalls: 2,
		},
		{
			name: "nil page returned by list stops cleanly",
			listFn: func(_ int, _ voiceml.ListVoiceV1DialingPermissionsCountriesParams) (*voiceml.VoiceV1DialingPermissionsCountryList, error) {
				return nil, nil
			},
			wantCalls: 1,
			check: func(t *testing.T, res Result, _ *fakeDialingPermDest) {
				t.Helper()
				// Nothing listed on VoiceML -> both Twilio countries skipped as not listed.
				if res.Count(StatusSkipped) != 3 {
					t.Errorf("items = %+v", res.Items)
				}
			},
		},
		{
			name: "page one list error returns wrapped error",
			listFn: func(_ int, _ voiceml.ListVoiceV1DialingPermissionsCountriesParams) (*voiceml.VoiceV1DialingPermissionsCountryList, error) {
				return nil, &voiceml.APIError{StatusCode: 500, Code: 20500, Message: "internal voice store failure"}
			},
			wantErr:   "list VoiceML dialing permissions countries",
			wantCalls: 1,
		},
		{
			name: "page two list error returns wrapped error and writes nothing",
			listFn: func(call int, _ voiceml.ListVoiceV1DialingPermissionsCountriesParams) (*voiceml.VoiceV1DialingPermissionsCountryList, error) {
				if call == 1 {
					return &voiceml.VoiceV1DialingPermissionsCountryList{
						Meta: voiceml.VoiceV1Meta{NextPageURL: strp("https://voice.twilio.com/v1/DialingPermissions/Countries?PageToken=p2")},
					}, nil
				}
				return nil, errors.New("page two failed")
			},
			wantErr:   "list VoiceML dialing permissions countries",
			wantCalls: 2,
		},
		{
			name: "unparseable next page URL returns wrapped error",
			listFn: func(_ int, _ voiceml.ListVoiceV1DialingPermissionsCountriesParams) (*voiceml.VoiceV1DialingPermissionsCountryList, error) {
				return &voiceml.VoiceV1DialingPermissionsCountryList{
					Meta: voiceml.VoiceV1Meta{NextPageURL: strp("://bad-url")},
				}, nil
			},
			wantErr:   "parse VoiceML countries next page URL",
			wantCalls: 1,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			src := &fakeDialingPermSource{
				countries: tw,
				settings:  &twvoice.VoiceV1DialingPermissionsSettings{DialingPermissionsInheritance: boolp(true)},
			}
			dst := &fakeDialingPermDest{
				listFn:   tc.listFn,
				settings: &voiceml.VoiceV1DialingPermissionsSettings{DialingPermissionsInheritance: voiceml.Bool(true)},
			}

			res, err := migrateDialingPermissions(context.Background(), src, dst, Options{})
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v, want substring %q", err, tc.wantErr)
				}
			} else if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if len(dst.listParams) != tc.wantCalls {
				t.Errorf("list calls = %d, want %d", len(dst.listParams), tc.wantCalls)
			}
			if tc.wantErr != "" {
				if len(dst.bulkCalls) != 0 || len(dst.updates) != 0 {
					t.Errorf("writes attempted on enumeration failure: bulk=%d updates=%d", len(dst.bulkCalls), len(dst.updates))
				}
			}
			if tc.check != nil {
				tc.check(t, res, dst)
			}
		})
	}
}

func TestMigrateDialingPermissions_Inheritance(t *testing.T) {
	cases := []struct {
		name        string
		srcInh      *bool
		dstInh      *bool
		nilSrc      bool
		nilDst      bool
		dryRun      bool
		srcSetErr   error
		dstSetErr   error
		updateErr   error
		wantStatus  ItemStatus
		wantDetail  string
		wantWrites  int
		wantDstGets int
	}{
		{
			name: "equal true skipped", srcInh: boolp(true), dstInh: voiceml.Bool(true),
			wantStatus: StatusSkipped, wantDetail: "already equal on VoiceML", wantWrites: 0, wantDstGets: 1,
		},
		{
			name: "equal false skipped", srcInh: boolp(false), dstInh: voiceml.Bool(false),
			wantStatus: StatusSkipped, wantDetail: "already equal on VoiceML", wantWrites: 0, wantDstGets: 1,
		},
		{
			name: "nil pointers compare equal as false", srcInh: nil, dstInh: nil,
			wantStatus: StatusSkipped, wantDetail: "already equal on VoiceML", wantWrites: 0, wantDstGets: 1,
		},
		{
			name: "nil src settings struct with false dst skipped", nilSrc: true, dstInh: voiceml.Bool(false),
			wantStatus: StatusSkipped, wantDetail: "already equal on VoiceML", wantWrites: 0, wantDstGets: 1,
		},
		{
			name: "nil dst settings struct with false src skipped", srcInh: boolp(false), nilDst: true,
			wantStatus: StatusSkipped, wantDetail: "already equal on VoiceML", wantWrites: 0, wantDstGets: 1,
		},
		{
			name: "differs true to false updates settings", srcInh: boolp(false), dstInh: voiceml.Bool(true),
			wantStatus: StatusCreated, wantDetail: "set dialing_permissions_inheritance=false", wantWrites: 1, wantDstGets: 1,
		},
		{
			name: "differs false to true updates settings", srcInh: boolp(true), dstInh: voiceml.Bool(false),
			wantStatus: StatusCreated, wantDetail: "set dialing_permissions_inheritance=true", wantWrites: 1, wantDstGets: 1,
		},
		{
			name: "nil src settings struct to true dst updates false", nilSrc: true, dstInh: voiceml.Bool(true),
			wantStatus: StatusCreated, wantDetail: "set dialing_permissions_inheritance=false", wantWrites: 1, wantDstGets: 1,
		},
		{
			name: "nil dst settings struct from true src updates true", srcInh: boolp(true), nilDst: true,
			wantStatus: StatusCreated, wantDetail: "set dialing_permissions_inheritance=true", wantWrites: 1, wantDstGets: 1,
		},
		{
			name: "dry-run differing inheritance plans without writing", srcInh: boolp(false), dstInh: voiceml.Bool(true), dryRun: true,
			wantStatus: StatusPlanned, wantDetail: "would set dialing_permissions_inheritance=false", wantWrites: 0, wantDstGets: 1,
		},
		{
			name: "source settings fetch error records failed item and still migrates countries", srcSetErr: errors.New("twilio settings boom"),
			wantStatus: StatusFailed, wantDetail: "fetch Twilio dialing permissions settings: twilio settings boom", wantWrites: 0, wantDstGets: 0,
		},
		{
			name: "VoiceML settings fetch error records failed item and still migrates countries", dstSetErr: errors.New("voiceml settings boom"),
			wantStatus: StatusFailed, wantDetail: "fetch VoiceML dialing permissions settings: voiceml settings boom", wantWrites: 0, wantDstGets: 1,
		},
		{
			name:   "settings update error records failed item with server message and returns nil Migrate error",
			srcInh: boolp(false), dstInh: voiceml.Bool(true), updateErr: &voiceml.APIError{StatusCode: 500, Code: 20500, Message: "voice dialing permissions settings save failed"},
			wantStatus: StatusFailed, wantDetail: "voice dialing permissions settings save failed", wantWrites: 1, wantDstGets: 1,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			src := &fakeDialingPermSource{
				// One differing country ensures country migration proceeds alongside settings outcomes.
				countries:   []twvoice.VoiceV1DialingPermissionsCountry{dialingPermTwCountry("GB", true, false, false)},
				settings:    &twvoice.VoiceV1DialingPermissionsSettings{DialingPermissionsInheritance: tc.srcInh},
				settingsErr: tc.srcSetErr,
			}
			if tc.nilSrc {
				src.settings = nil
			}
			dst := &fakeDialingPermDest{
				listFn: func(_ int, _ voiceml.ListVoiceV1DialingPermissionsCountriesParams) (*voiceml.VoiceV1DialingPermissionsCountryList, error) {
					return &voiceml.VoiceV1DialingPermissionsCountryList{Content: []voiceml.VoiceV1DialingPermissionsCountry{
						dialingPermVMCountry("GB", false, false, false),
					}}, nil
				},
				settings:    &voiceml.VoiceV1DialingPermissionsSettings{DialingPermissionsInheritance: tc.dstInh},
				settingsErr: tc.dstSetErr,
				updateErr:   tc.updateErr,
			}
			if tc.nilDst {
				dst.settings = nil
			}

			res, err := migrateDialingPermissions(context.Background(), src, dst, Options{DryRun: tc.dryRun})
			if err != nil {
				t.Fatalf("migrateDialingPermissions returned error %v; per-item settings errors belong in Result", err)
			}
			it := dialingPermFindItem(t, res.Items, dialingPermInheritanceID)
			if it.Status != tc.wantStatus {
				t.Errorf("status = %s, want %s (item=%+v)", it.Status, tc.wantStatus, it)
			}
			if !strings.Contains(it.Detail, tc.wantDetail) {
				t.Errorf("detail = %q, want substring %q", it.Detail, tc.wantDetail)
			}
			if len(dst.updates) != tc.wantWrites {
				t.Errorf("UpdateSettings calls = %d, want %d", len(dst.updates), tc.wantWrites)
			}
			if dst.fetchCalls != tc.wantDstGets {
				t.Errorf("FetchSettings calls = %d, want %d", dst.fetchCalls, tc.wantDstGets)
			}
			if tc.wantWrites == 1 {
				p := dst.updates[0].DialingPermissionsInheritance
				if p == nil || *p != voiceml.BoolValue(tc.srcInh) {
					t.Errorf("UpdateSettings param = %v, want %v", p, voiceml.BoolValue(tc.srcInh))
				}
			}
			// Country migration runs regardless of settings outcome.
			gb := dialingPermFindItem(t, res.Items, "GB")
			wantGB := StatusCreated
			if tc.dryRun {
				wantGB = StatusPlanned
			}
			if gb.Status != wantGB {
				t.Errorf("GB status = %s, want %s (settings outcome must not block countries)", gb.Status, wantGB)
			}
		})
	}
}
