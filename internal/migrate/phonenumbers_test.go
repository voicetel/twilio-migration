package migrate

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	twapi "github.com/twilio/twilio-go/rest/api/v2010"
	voiceml "github.com/voicetel/voiceml-go-sdk"
)

func strp(s string) *string { return &s }
func boolp(b bool) *bool    { return &b }

type fakePhoneSource struct {
	nums []twapi.ApiV2010IncomingPhoneNumber
	err  error
}

func (f fakePhoneSource) ListIncomingPhoneNumber(*twapi.ListIncomingPhoneNumberParams) ([]twapi.ApiV2010IncomingPhoneNumber, error) {
	return f.nums, f.err
}

type fakePhoneDest struct {
	existing  []voiceml.IncomingPhoneNumber
	listErr   error
	createErr error
	created   []voiceml.CreateIncomingPhoneNumberParams
}

func (f *fakePhoneDest) List(context.Context, *voiceml.ListIncomingPhoneNumbersParams) (*voiceml.IncomingPhoneNumbersList, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	return &voiceml.IncomingPhoneNumbersList{IncomingPhoneNumbers: f.existing}, nil
}

func (f *fakePhoneDest) Create(_ context.Context, p voiceml.CreateIncomingPhoneNumberParams) (*voiceml.IncomingPhoneNumber, error) {
	if f.createErr != nil {
		return nil, f.createErr
	}
	f.created = append(f.created, p)
	return &voiceml.IncomingPhoneNumber{PhoneNumber: strp(p.PhoneNumber)}, nil
}

func TestMigratePhoneNumbers_CreatesAndSkips(t *testing.T) {
	src := fakePhoneSource{nums: []twapi.ApiV2010IncomingPhoneNumber{
		{PhoneNumber: strp("+12025550100"), VoiceUrl: strp("https://a.example/voice"), VoiceMethod: strp("POST")},
		{PhoneNumber: strp("+12025550101")}, // already on VoiceML → skipped
		{PhoneNumber: nil},                  // no number → failed
	}}
	dst := &fakePhoneDest{existing: []voiceml.IncomingPhoneNumber{{PhoneNumber: strp("+12025550101")}}}

	res, err := migratePhoneNumbers(context.Background(), src, dst, fakeAppSource{}, &fakeAppDest{}, Options{})
	if err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if got := res.Count(StatusCreated); got != 1 {
		t.Errorf("created=%d want 1", got)
	}
	if got := res.Count(StatusSkipped); got != 1 {
		t.Errorf("skipped=%d want 1", got)
	}
	if got := res.Count(StatusFailed); got != 1 {
		t.Errorf("failed=%d want 1", got)
	}
	if len(dst.created) != 1 || dst.created[0].PhoneNumber != "+12025550100" {
		t.Errorf("unexpected create calls: %+v", dst.created)
	}
	if dst.created[0].VoiceURL == nil || *dst.created[0].VoiceURL != "https://a.example/voice" {
		t.Errorf("voice url not mapped: %+v", dst.created[0])
	}
}

func TestMigratePhoneNumbers_DryRun(t *testing.T) {
	src := fakePhoneSource{nums: []twapi.ApiV2010IncomingPhoneNumber{{PhoneNumber: strp("+12025550100")}}}
	dst := &fakePhoneDest{}

	res, err := migratePhoneNumbers(context.Background(), src, dst, fakeAppSource{}, &fakeAppDest{}, Options{DryRun: true})
	if err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if want := (ItemResult{"+12025550100", StatusPlanned, portingNote}); len(res.Items) != 1 || res.Items[0] != want {
		t.Errorf("items=%+v want %+v", res.Items, want)
	}
	if len(dst.created) != 0 {
		t.Errorf("dry run must not create: %+v", dst.created)
	}
}

func TestMigratePhoneNumbers_CreateError(t *testing.T) {
	src := fakePhoneSource{nums: []twapi.ApiV2010IncomingPhoneNumber{{PhoneNumber: strp("+12025550100")}}}
	dst := &fakePhoneDest{createErr: errors.New("boom")}

	res, err := migratePhoneNumbers(context.Background(), src, dst, fakeAppSource{}, &fakeAppDest{}, Options{})
	if err != nil {
		t.Fatalf("migrate should not hard-fail on per-item create error: %v", err)
	}
	if got := res.Count(StatusFailed); got != 1 {
		t.Errorf("failed=%d want 1", got)
	}
	if res.Items[0].Detail != "boom" {
		t.Errorf("detail=%q want raw create error", res.Items[0].Detail)
	}
}

func TestMigratePhoneNumbers_CreateNotFoundIsPortingHint(t *testing.T) {
	src := fakePhoneSource{nums: []twapi.ApiV2010IncomingPhoneNumber{{PhoneNumber: strp("+12025550100")}}}
	dst := &fakePhoneDest{createErr: errors.Join(voiceml.ErrNotFound, &voiceml.APIError{StatusCode: 404, Message: "not on carrier account"})}

	res, err := migratePhoneNumbers(context.Background(), src, dst, fakeAppSource{}, &fakeAppDest{}, Options{})
	if err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if res.Count(StatusFailed) != 1 {
		t.Fatalf("result=%+v", res)
	}
	if !strings.Contains(res.Items[0].Detail, "ported to VoiceTel first") {
		t.Errorf("detail=%q want porting hint", res.Items[0].Detail)
	}
}

func TestMigratePhoneNumbers_ListErrors(t *testing.T) {
	if _, err := migratePhoneNumbers(context.Background(), fakePhoneSource{err: errors.New("twilio down")}, &fakePhoneDest{}, fakeAppSource{}, &fakeAppDest{}, Options{}); err == nil {
		t.Error("expected source list error")
	}
	if _, err := migratePhoneNumbers(context.Background(), fakePhoneSource{}, &fakePhoneDest{listErr: errors.New("voiceml down")}, fakeAppSource{}, &fakeAppDest{}, Options{}); err == nil {
		t.Error("expected dest list error")
	}
}

func TestPhoneNumbersName(t *testing.T) {
	if (PhoneNumbers{}).Name() != "phone-numbers" {
		t.Errorf("name=%q", (PhoneNumbers{}).Name())
	}
}

func TestDeref(t *testing.T) {
	if deref(nil) != "" {
		t.Error("nil deref should be empty")
	}
	if deref(strp("x")) != "x" {
		t.Error("deref failed")
	}
}

// recordingAppDest is a fakeAppDest that records the page size it was asked for.
type recordingAppDest struct {
	fakeAppDest
	pageSize *int
	calls    int
}

func (f *recordingAppDest) List(ctx context.Context, p voiceml.ListApplicationsParams) (*voiceml.ApplicationList, error) {
	f.pageSize = p.PageSize
	f.calls++

	return f.fakeAppDest.List(ctx, p)
}

func TestMigratePhoneNumbers_CarriesSMSAndStatusCallback(t *testing.T) {
	src := fakePhoneSource{nums: []twapi.ApiV2010IncomingPhoneNumber{{
		PhoneNumber:          strp("+12025550100"),
		SmsUrl:               strp("https://a.example/sms"),
		SmsMethod:            strp("GET"),
		SmsFallbackUrl:       strp("https://a.example/sms-fb"),
		SmsFallbackMethod:    strp("POST"),
		StatusCallback:       strp("https://a.example/status"),
		StatusCallbackMethod: strp("POST"),
		VoiceCallerIdLookup:  boolp(true),
	}}}
	dst := &fakePhoneDest{}
	apps := &recordingAppDest{}

	if _, err := migratePhoneNumbers(context.Background(), src, dst, fakeAppSource{}, apps, Options{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	if apps.calls != 0 {
		t.Errorf("application lookups=%d want 0 for an unbound number", apps.calls)
	}

	if len(dst.created) != 1 {
		t.Fatalf("created=%+v", dst.created)
	}

	got := dst.created[0]
	for name, pair := range map[string][2]*string{
		"SmsURL":               {got.SmsURL, strp("https://a.example/sms")},
		"SmsMethod":            {got.SmsMethod, strp("GET")},
		"SmsFallbackURL":       {got.SmsFallbackURL, strp("https://a.example/sms-fb")},
		"SmsFallbackMethod":    {got.SmsFallbackMethod, strp("POST")},
		"StatusCallback":       {got.StatusCallback, strp("https://a.example/status")},
		"StatusCallbackMethod": {got.StatusCallbackMethod, strp("POST")},
	} {
		if deref(pair[0]) != deref(pair[1]) {
			t.Errorf("%s=%q want %q", name, deref(pair[0]), deref(pair[1]))
		}
	}

	if got.VoiceCallerIDLookup == nil || !*got.VoiceCallerIDLookup {
		t.Errorf("VoiceCallerIDLookup not mapped: %v", got.VoiceCallerIDLookup)
	}
	if got.VoiceApplicationSid != nil || got.SmsApplicationSid != nil {
		t.Errorf("unbound number got bindings: %+v", got)
	}
}

func TestMigratePhoneNumbers_LeavesEmptyValuesOut(t *testing.T) {
	src := fakePhoneSource{nums: []twapi.ApiV2010IncomingPhoneNumber{{
		PhoneNumber:         strp("+12025550100"),
		VoiceUrl:            strp(""),
		VoiceMethod:         strp(""),
		VoiceFallbackUrl:    strp(""),
		VoiceFallbackMethod: strp(""),
		SmsUrl:              strp(""),
		StatusCallback:      strp(""),
		VoiceApplicationSid: strp(""),
		SmsApplicationSid:   strp(""),
	}}}
	dst := &fakePhoneDest{}

	if _, err := migratePhoneNumbers(context.Background(), src, dst, fakeAppSource{}, &fakeAppDest{}, Options{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	got := dst.created[0]
	if got.VoiceURL != nil || got.VoiceMethod != nil || got.VoiceFallbackURL != nil || got.VoiceFallbackMethod != nil {
		t.Errorf("empty voice values were sent: %+v", got)
	}
	if got.SmsURL != nil || got.StatusCallback != nil || got.VoiceApplicationSid != nil || got.SmsApplicationSid != nil {
		t.Errorf("empty values were sent: %+v", got)
	}
}

func TestMigratePhoneNumbers_RemapsApplicationBindings(t *testing.T) {
	src := fakePhoneSource{nums: []twapi.ApiV2010IncomingPhoneNumber{{
		PhoneNumber:         strp("+12025550100"),
		VoiceApplicationSid: strp("APtwiliovoice"),
		SmsApplicationSid:   strp("APtwiliosms"),
	}}}
	appSrc := fakeAppSource{apps: []twapi.ApiV2010Application{
		{Sid: strp("APtwiliovoice"), FriendlyName: strp("Voice App")},
		{Sid: strp("APtwiliosms"), FriendlyName: strp("SMS App")},
		{Sid: strp("APnotmigrated"), FriendlyName: strp("Elsewhere")},
	}}
	appDst := &recordingAppDest{fakeAppDest: fakeAppDest{existing: []voiceml.Application{
		{Sid: strp("APvoicemlvoice"), FriendlyName: strp("Voice App")},
		{Sid: strp("APvoicemlsms"), FriendlyName: strp("SMS App")},
	}}}
	dst := &fakePhoneDest{}

	res, err := migratePhoneNumbers(context.Background(), src, dst, appSrc, appDst, Options{})
	if err != nil {
		t.Fatalf("migrate: %v", err)
	}

	if res.Count(StatusCreated) != 1 {
		t.Fatalf("result=%+v", res)
	}

	got := dst.created[0]
	if deref(got.VoiceApplicationSid) != "APvoicemlvoice" || deref(got.SmsApplicationSid) != "APvoicemlsms" {
		t.Errorf("bindings voice=%q sms=%q", deref(got.VoiceApplicationSid), deref(got.SmsApplicationSid))
	}

	if appDst.pageSize == nil || *appDst.pageSize != appLookupPageSize {
		t.Errorf("page size=%v want %d", appDst.pageSize, appLookupPageSize)
	}
}

func TestMigratePhoneNumbers_UnresolvedBindingIsNotCreated(t *testing.T) {
	appSrc := fakeAppSource{apps: []twapi.ApiV2010Application{
		{Sid: strp("AP1"), FriendlyName: strp("Shared")},
		{Sid: strp("AP2"), FriendlyName: strp("Shared")},
		{Sid: strp("AP3"), FriendlyName: strp("Twice on VoiceML")},
		{Sid: strp("AP4"), FriendlyName: strp("New")},
		{Sid: strp("AP5")},
		{Sid: strp("AP6"), FriendlyName: strp("Fine")},
	}}
	appDst := &fakeAppDest{existing: []voiceml.Application{
		{Sid: strp("APx"), FriendlyName: strp("Shared")},
		{Sid: strp("APy"), FriendlyName: strp("Twice on VoiceML")},
		{Sid: strp("APz"), FriendlyName: strp("Twice on VoiceML")},
		{Sid: strp("APfine"), FriendlyName: strp("Fine")},
	}}
	for name, tc := range map[string]struct {
		voice, sms string
		dryRun     ItemStatus
		want       []string
	}{
		"not on Twilio":           {voice: "APgone", dryRun: StatusFailed, want: []string{"voice application APgone is not in the Twilio account"}},
		"shared on Twilio":        {voice: "AP2", dryRun: StatusFailed, want: []string{"voice application AP2", `shares its name "Shared"`}},
		"shared on VoiceML":       {sms: "AP3", dryRun: StatusFailed, want: []string{"SMS application AP3", `shares its name "Twice on VoiceML"`}},
		"unnamed":                 {sms: "AP5", dryRun: StatusFailed, want: []string{"has no friendly name"}},
		"not migrated yet":        {voice: "AP4", dryRun: StatusPlanned, want: []string{"voice application AP4 (New) is not on VoiceML; migrate applications first"}},
		"one resolved, one not":   {voice: "AP6", sms: "APgone", dryRun: StatusFailed, want: []string{"SMS application APgone"}},
		"one to migrate, one bad": {voice: "AP4", sms: "AP1", dryRun: StatusFailed, want: []string{"AP4 (New)", "SMS application AP1"}},
	} {
		t.Run(name, func(t *testing.T) {
			src := fakePhoneSource{nums: []twapi.ApiV2010IncomingPhoneNumber{{
				PhoneNumber: strp("+12025550100"), VoiceApplicationSid: &tc.voice, SmsApplicationSid: &tc.sms,
			}}}
			for _, dryRun := range []bool{false, true} {
				wantStatus := StatusFailed
				if dryRun {
					wantStatus = tc.dryRun
				}
				dst := &fakePhoneDest{}
				res, err := migratePhoneNumbers(context.Background(), src, dst, appSrc, appDst, Options{DryRun: dryRun})
				if err != nil {
					t.Fatalf("migrate: %v", err)
				}
				if len(dst.created) != 0 {
					t.Errorf("dry run %v: created %+v", dryRun, dst.created)
				}
				if res.Items[0].Status != wantStatus {
					t.Errorf("dry run %v: status=%s want %s", dryRun, res.Items[0].Status, wantStatus)
				}
				if planned := wantStatus == StatusPlanned; strings.Contains(res.Items[0].Detail, portingNote) != planned {
					t.Errorf("dry run %v: detail=%q, porting note wanted: %v", dryRun, res.Items[0].Detail, planned)
				}
				for _, want := range tc.want {
					if !strings.Contains(res.Items[0].Detail, want) {
						t.Errorf("dry run %v: detail=%q want %q in it", dryRun, res.Items[0].Detail, want)
					}
				}
			}
		})
	}
}

func TestMigratePhoneNumbers_ApplicationLookupErrors(t *testing.T) {
	src := fakePhoneSource{nums: []twapi.ApiV2010IncomingPhoneNumber{{PhoneNumber: strp("+12025550100"), VoiceApplicationSid: strp("AP1")}}}
	boom := errors.New("boom")

	if _, err := migratePhoneNumbers(context.Background(), src, &fakePhoneDest{}, fakeAppSource{err: boom}, &fakeAppDest{}, Options{}); !errors.Is(err, boom) {
		t.Errorf("source error=%v", err)
	}

	if _, err := migratePhoneNumbers(context.Background(), src, &fakePhoneDest{}, fakeAppSource{}, &fakeAppDest{listErr: boom}, Options{}); !errors.Is(err, boom) {
		t.Errorf("dest error=%v", err)
	}
}

func TestMigratePhoneNumbers_NoApplicationLookupWhenNotNeeded(t *testing.T) {
	bound := twapi.ApiV2010IncomingPhoneNumber{PhoneNumber: strp("+12025550100"), VoiceApplicationSid: strp("AP1")}

	t.Run("already on VoiceML", func(t *testing.T) {
		apps := &recordingAppDest{}
		src := fakePhoneSource{nums: []twapi.ApiV2010IncomingPhoneNumber{bound}}
		dst := &fakePhoneDest{existing: []voiceml.IncomingPhoneNumber{{PhoneNumber: strp("+12025550100")}}}

		res, err := migratePhoneNumbers(context.Background(), src, dst, fakeAppSource{}, apps, Options{})
		if err != nil || res.Count(StatusSkipped) != 1 || apps.calls != 0 {
			t.Errorf("err=%v result=%+v lookups=%d", err, res, apps.calls)
		}
	})
}

func TestDefaultRunsApplicationsBeforePhoneNumbers(t *testing.T) {
	apps, nums := -1, -1

	for i, m := range Default() {
		switch m.Name() {
		case "applications":
			apps = i
		case "phone-numbers":
			nums = i
		}
	}

	if apps < 0 || nums < 0 || apps > nums {
		t.Errorf("applications at %d, phone-numbers at %d", apps, nums)
	}
}

func newPhoneTestService(t *testing.T, rt http.RoundTripper) *voiceml.IncomingPhoneNumbersService {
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
	return client.IncomingPhoneNumbers
}

func TestMigratePhoneNumbers_SkipsNumberOnPageTwo(t *testing.T) {
	const path = "/2010-04-01/Accounts/AC00000000000000000000000000abcd/IncomingPhoneNumbers.json"
	postCount := 0
	rt := appRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		switch {
		case req.Method == http.MethodGet && req.URL.Path == path && req.URL.Query().Get("PageToken") == "":
			return appJSONResponse(req, http.StatusOK, `{
				"incoming_phone_numbers": [{"sid":"PN1","phone_number":"+12025550100"}],
				"next_page_uri": "https://voiceml.test`+path+`?PageToken=p2",
				"page": 0, "page_size": 1
			}`), nil
		case req.Method == http.MethodGet && req.URL.Path == path && req.URL.Query().Get("PageToken") == "p2":
			return appJSONResponse(req, http.StatusOK, `{
				"incoming_phone_numbers": [{"sid":"PN2","phone_number":"+12025550101"}],
				"page": 1, "page_size": 1
			}`), nil
		case req.Method == http.MethodPost && req.URL.Path == path:
			postCount++
			return appJSONResponse(req, http.StatusCreated, `{"sid":"PN3","phone_number":"+12025550102"}`), nil
		default:
			return nil, fmt.Errorf("unexpected request %s %s?%s", req.Method, req.URL.Path, req.URL.RawQuery)
		}
	})
	svc := newPhoneTestService(t, rt)
	src := fakePhoneSource{nums: []twapi.ApiV2010IncomingPhoneNumber{
		{PhoneNumber: strp("+12025550100")},
		{PhoneNumber: strp("+12025550101")},
		{PhoneNumber: strp("+12025550102")},
	}}
	res, err := migratePhoneNumbers(context.Background(), src, svc, fakeAppSource{}, &fakeAppDest{}, Options{})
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

func TestAllPhoneNumbers_IterateError(t *testing.T) {
	rt := appRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		return appJSONResponse(req, http.StatusInternalServerError, `{"code":20004,"message":"boom","status":500}`), nil
	})
	svc := newPhoneTestService(t, rt)
	if _, err := allPhoneNumbers(context.Background(), svc, nil); err == nil {
		t.Error("expected Iterate error")
	}
}
