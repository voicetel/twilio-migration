package migrate

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	twapi "github.com/twilio/twilio-go/rest/api/v2010"
	voiceml "github.com/voicetel/voiceml-go-sdk"
)

type fakeAppSource struct {
	apps []twapi.ApiV2010Application
	err  error
}

func (f fakeAppSource) ListApplication(*twapi.ListApplicationParams) ([]twapi.ApiV2010Application, error) {
	return f.apps, f.err
}

type fakeAppDest struct {
	existing  []voiceml.Application
	listErr   error
	createErr error
	created   []voiceml.ApplicationParams
}

func (f *fakeAppDest) List(context.Context, voiceml.ListApplicationsParams) (*voiceml.ApplicationList, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	return &voiceml.ApplicationList{Applications: f.existing}, nil
}

func (f *fakeAppDest) Create(_ context.Context, p voiceml.ApplicationParams) (*voiceml.Application, error) {
	if f.createErr != nil {
		return nil, f.createErr
	}
	f.created = append(f.created, p)
	return &voiceml.Application{FriendlyName: strp(deref(p.FriendlyName))}, nil
}

func TestMigrateApplications_CreatesSkipsFails(t *testing.T) {
	src := fakeAppSource{apps: []twapi.ApiV2010Application{
		{FriendlyName: strp("Voice App"), VoiceUrl: strp("https://a.example/voice"), VoiceMethod: strp("POST")},
		{FriendlyName: strp("Existing")}, // already present → skip
		{FriendlyName: nil},              // no name → failed
	}}
	dst := &fakeAppDest{existing: []voiceml.Application{{FriendlyName: strp("Existing")}}}

	res, err := migrateApplications(context.Background(), src, dst, Options{})
	if err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if res.Count(StatusCreated) != 1 || res.Count(StatusSkipped) != 1 || res.Count(StatusFailed) != 1 {
		t.Errorf("unexpected counts: %+v", res)
	}
	if len(dst.created) != 1 || dst.created[0].FriendlyName == nil || *dst.created[0].FriendlyName != "Voice App" {
		t.Errorf("unexpected create: %+v", dst.created)
	}
}

func TestMigrateApplications_DryRunAndErrors(t *testing.T) {
	src := fakeAppSource{apps: []twapi.ApiV2010Application{{FriendlyName: strp("A")}}}
	res, err := migrateApplications(context.Background(), src, &fakeAppDest{}, Options{DryRun: true})
	if err != nil || res.Count(StatusPlanned) != 1 {
		t.Fatalf("dry run: err=%v res=%+v", err, res)
	}

	res, _ = migrateApplications(context.Background(), src, &fakeAppDest{createErr: errors.New("x")}, Options{})
	if res.Count(StatusFailed) != 1 {
		t.Errorf("create error not recorded: %+v", res)
	}

	if _, err := migrateApplications(context.Background(), fakeAppSource{err: errors.New("down")}, &fakeAppDest{}, Options{}); err == nil {
		t.Error("expected source error")
	}
	if _, err := migrateApplications(context.Background(), src, &fakeAppDest{listErr: errors.New("down")}, Options{}); err == nil {
		t.Error("expected dest list error")
	}
}

func TestMigrateApplications_SharedNameFails(t *testing.T) {
	src := fakeAppSource{apps: []twapi.ApiV2010Application{{FriendlyName: strp("A")}, {FriendlyName: strp("B")}, {FriendlyName: strp("A")}}}
	dst := &fakeAppDest{}

	res, err := migrateApplications(context.Background(), src, dst, Options{})
	if err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if res.Count(StatusFailed) != 2 || res.Items[0].Detail != sharedNameDetail || res.Items[2].Detail != sharedNameDetail {
		t.Errorf("both applications named A should fail: %+v", res.Items)
	}
	if len(dst.created) != 1 || deref(dst.created[0].FriendlyName) != "B" {
		t.Errorf("created=%+v want only B", dst.created)
	}
}

func TestApplicationsName(t *testing.T) {
	if (Applications{}).Name() != "applications" {
		t.Errorf("name=%q", Applications{}.Name())
	}
}

func TestMigrateApplications_CarriesEveryMappedField(t *testing.T) {
	src := fakeAppSource{apps: []twapi.ApiV2010Application{{
		FriendlyName:                    strp("Full"),
		VoiceUrl:                        strp("https://a.example/voice"),
		VoiceMethod:                     strp("POST"),
		StatusCallback:                  strp("https://a.example/status"),
		StatusCallbackMethod:            strp("POST"),
		VoiceFallbackUrl:                strp("https://a.example/voice-fb"),
		VoiceFallbackMethod:             strp("GET"),
		VoiceCallerIdLookup:             boolp(true),
		MessageStatusCallback:           strp("https://a.example/dlr"),
		SmsStatusCallback:               strp("https://a.example/sms-status"),
		SmsUrl:                          strp("https://a.example/sms"),
		SmsMethod:                       strp("GET"),
		SmsFallbackUrl:                  strp("https://a.example/sms-fb"),
		SmsFallbackMethod:               strp("POST"),
		PublicApplicationConnectEnabled: boolp(true),
	}, {
		FriendlyName: strp("Empty"),
		SmsUrl:       strp(""),
	}}}
	dst := &fakeAppDest{}

	if _, err := migrateApplications(context.Background(), src, dst, Options{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	if len(dst.created) != 2 {
		t.Fatalf("created=%+v", dst.created)
	}

	got := dst.created[0]
	if deref(got.FriendlyName) != "Full" || deref(got.VoiceURL) != "https://a.example/voice" || deref(got.VoiceMethod) != "POST" ||
		deref(got.StatusCallback) != "https://a.example/status" || deref(got.StatusCallbackMethod) != "POST" {
		t.Errorf("base fields not mapped: %+v", got)
	}
	for name, pair := range map[string][2]string{
		"VoiceFallbackURL":      {deref(got.VoiceFallbackURL), "https://a.example/voice-fb"},
		"VoiceFallbackMethod":   {deref(got.VoiceFallbackMethod), "GET"},
		"MessageStatusCallback": {deref(got.MessageStatusCallback), "https://a.example/dlr"},
		"SmsStatusCallback":     {deref(got.SmsStatusCallback), "https://a.example/sms-status"},
		"SmsURL":                {deref(got.SmsURL), "https://a.example/sms"},
		"SmsMethod":             {deref(got.SmsMethod), "GET"},
		"SmsFallbackURL":        {deref(got.SmsFallbackURL), "https://a.example/sms-fb"},
		"SmsFallbackMethod":     {deref(got.SmsFallbackMethod), "POST"},
	} {
		if pair[0] != pair[1] {
			t.Errorf("%s=%q want %q", name, pair[0], pair[1])
		}
	}

	if got.VoiceCallerIDLookup == nil || !*got.VoiceCallerIDLookup {
		t.Errorf("VoiceCallerIDLookup=%v", got.VoiceCallerIDLookup)
	}

	if got.PublicApplicationConnectEnabled == nil || !*got.PublicApplicationConnectEnabled {
		t.Errorf("PublicApplicationConnectEnabled=%v", got.PublicApplicationConnectEnabled)
	}

	if dst.created[1].SmsURL != nil {
		t.Errorf("an empty SmsUrl was sent: %q", deref(dst.created[1].SmsURL))
	}
}

type appRoundTripFunc func(*http.Request) (*http.Response, error)

func (f appRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func appJSONResponse(req *http.Request, status int, body string) *http.Response {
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

func newApplicationsTestService(t *testing.T, rt http.RoundTripper) *voiceml.ApplicationsService {
	t.Helper()
	zero := 0
	client, err := voiceml.NewClient(voiceml.ClientOptions{
		AccountSid: "AC00000000000000000000000000abcd",
		AuthToken:  "voicemltoken000000000000000000",
		BaseURL:    "https://voiceml.test",
		MaxRetries: &zero,
		HTTPClient: &http.Client{Transport: rt},
	})
	if err != nil {
		t.Fatalf("voiceml.NewClient: %v", err)
	}
	return client.Applications
}

func TestMigrateApplications_SkipsApplicationOnPageTwo(t *testing.T) {
	const path = "/2010-04-01/Accounts/AC00000000000000000000000000abcd/Applications.json"
	postCount := 0
	rt := appRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		switch {
		case req.Method == http.MethodGet && req.URL.Path == path && req.URL.Query().Get("PageToken") == "":
			return appJSONResponse(req, http.StatusOK, `{
				"applications": [{"sid":"AP1","friendly_name":"One"}],
				"next_page_uri": "https://voiceml.test`+path+`?PageToken=p2",
				"page": 0, "page_size": 1
			}`), nil
		case req.Method == http.MethodGet && req.URL.Path == path && req.URL.Query().Get("PageToken") == "p2":
			return appJSONResponse(req, http.StatusOK, `{
				"applications": [{"sid":"AP2","friendly_name":"Two"}],
				"page": 1, "page_size": 1
			}`), nil
		case req.Method == http.MethodPost && req.URL.Path == path:
			postCount++
			return appJSONResponse(req, http.StatusCreated, `{"sid":"AP3","friendly_name":"Three"}`), nil
		default:
			return nil, fmt.Errorf("unexpected request %s %s?%s", req.Method, req.URL.Path, req.URL.RawQuery)
		}
	})
	svc := newApplicationsTestService(t, rt)
	src := fakeAppSource{apps: []twapi.ApiV2010Application{
		{FriendlyName: strp("One")},
		{FriendlyName: strp("Two")},
		{FriendlyName: strp("Three")},
	}}
	res, err := migrateApplications(context.Background(), src, svc, Options{})
	if err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if res.Count(StatusSkipped) != 2 || res.Count(StatusCreated) != 1 || res.HasFailures() {
		t.Errorf("unexpected result: %+v", res)
	}
	if postCount != 1 {
		t.Errorf("POST count=%d want 1", postCount)
	}
}

func TestAllApplications_IterateError(t *testing.T) {
	rt := appRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		return appJSONResponse(req, http.StatusInternalServerError, `{"code":20004,"message":"boom","status":500}`), nil
	})
	svc := newApplicationsTestService(t, rt)
	if _, err := allApplications(context.Background(), svc, voiceml.ListApplicationsParams{}); err == nil {
		t.Error("expected Iterate error")
	}
}
