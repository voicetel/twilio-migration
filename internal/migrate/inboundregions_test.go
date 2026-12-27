package migrate

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	twilio "github.com/twilio/twilio-go"
	"github.com/twilio/twilio-go/client"
	twapi "github.com/twilio/twilio-go/rest/api/v2010"
	twroutes "github.com/twilio/twilio-go/rest/routes/v2"
	voiceml "github.com/voicetel/voiceml-go-sdk"
)

type fakeInboundListSource struct {
	numbers   []twapi.ApiV2010IncomingPhoneNumber
	domains   []twapi.ApiV2010SipDomain
	numberErr error
	domainErr error
}

func (f fakeInboundListSource) ListIncomingPhoneNumber(*twapi.ListIncomingPhoneNumberParams) ([]twapi.ApiV2010IncomingPhoneNumber, error) {
	if f.numberErr != nil {
		return nil, f.numberErr
	}
	return f.numbers, nil
}

func (f fakeInboundListSource) ListSipDomain(*twapi.ListSipDomainParams) ([]twapi.ApiV2010SipDomain, error) {
	if f.domainErr != nil {
		return nil, f.domainErr
	}
	return f.domains, nil
}

type fakeInboundRouteSource struct {
	phoneRegions  map[string]*twroutes.RoutesV2PhoneNumber
	phoneErrs     map[string]error
	domainRegions map[string]*twroutes.RoutesV2SipDomain
	domainErrs    map[string]error
}

func (f fakeInboundRouteSource) FetchPhoneNumber(number string) (*twroutes.RoutesV2PhoneNumber, error) {
	if err := f.phoneErrs[number]; err != nil {
		return nil, err
	}
	if r := f.phoneRegions[number]; r != nil {
		return r, nil
	}
	return nil, &client.TwilioRestError{Status: http.StatusNotFound}
}

func (f fakeInboundRouteSource) FetchSipDomain(domain string) (*twroutes.RoutesV2SipDomain, error) {
	if err := f.domainErrs[domain]; err != nil {
		return nil, err
	}
	if r := f.domainRegions[domain]; r != nil {
		return r, nil
	}
	return nil, &client.TwilioRestError{Status: http.StatusNotFound}
}

func vmNotFound() error {
	return errors.Join(voiceml.ErrNotFound, &voiceml.APIError{StatusCode: http.StatusNotFound, Message: "not found"})
}

type fakeInboundRegionDest struct {
	phones         []voiceml.IncomingPhoneNumber
	phoneListErr   error
	phoneRegions   map[string]*voiceml.RoutesV2PhoneNumber
	phoneErrs      map[string]error
	phoneUpdateErr error
	updatedPhones  []string
	phoneUpdates   []voiceml.UpdateRoutesV2PhoneNumberParams

	domains         []voiceml.SIPDomain
	domainListErr   error
	domainRegions   map[string]*voiceml.RoutesV2SipDomain
	domainErrs      map[string]error
	domainUpdateErr error
	updatedDomains  []string
	domainUpdates   []voiceml.UpdateRoutesV2SipDomainParams
}

func (f *fakeInboundRegionDest) ListPhoneNumbers(context.Context) ([]voiceml.IncomingPhoneNumber, error) {
	if f.phoneListErr != nil {
		return nil, f.phoneListErr
	}
	return f.phones, nil
}

func (f *fakeInboundRegionDest) FetchPhoneNumber(_ context.Context, number string) (*voiceml.RoutesV2PhoneNumber, error) {
	if err := f.phoneErrs[number]; err != nil {
		return nil, err
	}
	if r := f.phoneRegions[number]; r != nil {
		return r, nil
	}
	return nil, vmNotFound()
}

func (f *fakeInboundRegionDest) UpdatePhoneNumber(_ context.Context, number string, p voiceml.UpdateRoutesV2PhoneNumberParams) (*voiceml.RoutesV2PhoneNumber, error) {
	if f.phoneUpdateErr != nil {
		return nil, f.phoneUpdateErr
	}
	f.updatedPhones = append(f.updatedPhones, number)
	f.phoneUpdates = append(f.phoneUpdates, p)
	return &voiceml.RoutesV2PhoneNumber{PhoneNumber: strp(number), VoiceRegion: p.VoiceRegion}, nil
}

func (f *fakeInboundRegionDest) ListSipDomains(context.Context) ([]voiceml.SIPDomain, error) {
	if f.domainListErr != nil {
		return nil, f.domainListErr
	}
	return f.domains, nil
}

func (f *fakeInboundRegionDest) FetchSipDomain(_ context.Context, domain string) (*voiceml.RoutesV2SipDomain, error) {
	if err := f.domainErrs[domain]; err != nil {
		return nil, err
	}
	if r := f.domainRegions[domain]; r != nil {
		return r, nil
	}
	return nil, vmNotFound()
}

func (f *fakeInboundRegionDest) UpdateSipDomain(_ context.Context, domain string, p voiceml.UpdateRoutesV2SipDomainParams) (*voiceml.RoutesV2SipDomain, error) {
	if f.domainUpdateErr != nil {
		return nil, f.domainUpdateErr
	}
	f.updatedDomains = append(f.updatedDomains, domain)
	f.domainUpdates = append(f.domainUpdates, p)
	return &voiceml.RoutesV2SipDomain{SipDomain: strp(domain), VoiceRegion: p.VoiceRegion}, nil
}

func TestMigrateInboundRegions_PhoneBranches(t *testing.T) {
	const number = "+12025550100"
	onVoiceML := []voiceml.IncomingPhoneNumber{{PhoneNumber: strp(number)}}
	twUs1 := &twroutes.RoutesV2PhoneNumber{VoiceRegion: strp("us1")}
	cases := []struct {
		name          string
		src           fakeInboundListSource
		routes        fakeInboundRouteSource
		dst           *fakeInboundRegionDest
		opts          Options
		wantStatus    ItemStatus
		wantDetail    string
		wantUpdates   int
		wantUpdatedTo string
	}{
		{
			name: "missing number", src: fakeInboundListSource{numbers: []twapi.ApiV2010IncomingPhoneNumber{{}}},
			dst: &fakeInboundRegionDest{}, wantStatus: StatusFailed, wantDetail: "no phone_number",
		},
		{
			name: "absent on VoiceML", src: fakeInboundListSource{numbers: []twapi.ApiV2010IncomingPhoneNumber{{PhoneNumber: strp(number)}}},
			dst: &fakeInboundRegionDest{}, wantStatus: StatusSkipped, wantDetail: "not present on VoiceML",
		},
		{
			name: "no route Twilio legacy 404", src: fakeInboundListSource{numbers: []twapi.ApiV2010IncomingPhoneNumber{{PhoneNumber: strp(number)}}},
			routes: fakeInboundRouteSource{phoneErrs: map[string]error{number: &client.TwilioRestError{Status: http.StatusNotFound}}},
			dst:    &fakeInboundRegionDest{phones: onVoiceML}, wantStatus: StatusSkipped, wantDetail: "no route on Twilio",
		},
		{
			name: "no route Twilio v1 404", src: fakeInboundListSource{numbers: []twapi.ApiV2010IncomingPhoneNumber{{PhoneNumber: strp(number)}}},
			routes: fakeInboundRouteSource{phoneErrs: map[string]error{number: &client.RestErrorV1{HttpStatusCode: http.StatusNotFound}}},
			dst:    &fakeInboundRegionDest{phones: onVoiceML}, wantStatus: StatusSkipped, wantDetail: "no route on Twilio",
		},
		{
			name: "Twilio fetch error", src: fakeInboundListSource{numbers: []twapi.ApiV2010IncomingPhoneNumber{{PhoneNumber: strp(number)}}},
			routes: fakeInboundRouteSource{phoneErrs: map[string]error{number: errors.New("twilio boom")}},
			dst:    &fakeInboundRegionDest{phones: onVoiceML}, wantStatus: StatusFailed, wantDetail: "twilio boom",
		},
		{
			name: "VoiceML fetch error", src: fakeInboundListSource{numbers: []twapi.ApiV2010IncomingPhoneNumber{{PhoneNumber: strp(number)}}},
			routes:     fakeInboundRouteSource{phoneRegions: map[string]*twroutes.RoutesV2PhoneNumber{number: twUs1}},
			dst:        &fakeInboundRegionDest{phones: onVoiceML, phoneErrs: map[string]error{number: errors.New("voiceml boom")}},
			wantStatus: StatusFailed, wantDetail: "voiceml boom",
		},
		{
			name: "VoiceML 404 updates region", src: fakeInboundListSource{numbers: []twapi.ApiV2010IncomingPhoneNumber{{PhoneNumber: strp(number)}}},
			routes: fakeInboundRouteSource{phoneRegions: map[string]*twroutes.RoutesV2PhoneNumber{number: twUs1}},
			dst:    &fakeInboundRegionDest{phones: onVoiceML}, wantStatus: StatusCreated, wantDetail: "us1",
			wantUpdates: 1, wantUpdatedTo: "us1",
		},
		{
			name: "already matches", src: fakeInboundListSource{numbers: []twapi.ApiV2010IncomingPhoneNumber{{PhoneNumber: strp(number)}}},
			routes:     fakeInboundRouteSource{phoneRegions: map[string]*twroutes.RoutesV2PhoneNumber{number: twUs1}},
			dst:        &fakeInboundRegionDest{phones: onVoiceML, phoneRegions: map[string]*voiceml.RoutesV2PhoneNumber{number: {VoiceRegion: strp("us1")}}},
			wantStatus: StatusSkipped, wantDetail: "already matches",
		},
		{
			name: "both empty", src: fakeInboundListSource{numbers: []twapi.ApiV2010IncomingPhoneNumber{{PhoneNumber: strp(number)}}},
			routes:     fakeInboundRouteSource{phoneRegions: map[string]*twroutes.RoutesV2PhoneNumber{number: {}}},
			dst:        &fakeInboundRegionDest{phones: onVoiceML, phoneRegions: map[string]*voiceml.RoutesV2PhoneNumber{number: {}}},
			wantStatus: StatusSkipped, wantDetail: "no voice region set on Twilio",
		},
		{
			name: "reset to default", src: fakeInboundListSource{numbers: []twapi.ApiV2010IncomingPhoneNumber{{PhoneNumber: strp(number)}}},
			routes:     fakeInboundRouteSource{phoneRegions: map[string]*twroutes.RoutesV2PhoneNumber{number: {}}},
			dst:        &fakeInboundRegionDest{phones: onVoiceML, phoneRegions: map[string]*voiceml.RoutesV2PhoneNumber{number: {VoiceRegion: strp("us1")}}},
			wantStatus: StatusCreated, wantDetail: "default", wantUpdates: 1, wantUpdatedTo: "",
		},
		{
			name: "dry run", src: fakeInboundListSource{numbers: []twapi.ApiV2010IncomingPhoneNumber{{PhoneNumber: strp(number)}}},
			routes: fakeInboundRouteSource{phoneRegions: map[string]*twroutes.RoutesV2PhoneNumber{number: twUs1}},
			dst:    &fakeInboundRegionDest{phones: onVoiceML}, opts: Options{DryRun: true},
			wantStatus: StatusPlanned, wantDetail: "us1",
		},
		{
			name: "update rejected by server", src: fakeInboundListSource{numbers: []twapi.ApiV2010IncomingPhoneNumber{{PhoneNumber: strp(number)}}},
			routes:     fakeInboundRouteSource{phoneRegions: map[string]*twroutes.RoutesV2PhoneNumber{number: twUs1}},
			dst:        &fakeInboundRegionDest{phones: onVoiceML, phoneUpdateErr: &voiceml.APIError{StatusCode: http.StatusBadRequest, Code: 20400, Message: "invalid voice region"}},
			wantStatus: StatusFailed, wantDetail: "invalid voice region",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res, err := migrateInboundRegions(context.Background(), tc.src, tc.routes, tc.dst, tc.opts)
			if err != nil {
				t.Fatalf("migrate: %v", err)
			}
			if len(res.Items) != 1 {
				t.Fatalf("items=%+v", res.Items)
			}
			item := res.Items[0]
			if item.Status != tc.wantStatus || !strings.Contains(item.Detail, tc.wantDetail) {
				t.Errorf("item=%+v want status %q detail containing %q", item, tc.wantStatus, tc.wantDetail)
			}
			if len(tc.dst.updatedPhones) != tc.wantUpdates {
				t.Errorf("updates=%d want %d", len(tc.dst.updatedPhones), tc.wantUpdates)
			}
			if tc.wantUpdates > 0 && deref(tc.dst.phoneUpdates[0].VoiceRegion) != tc.wantUpdatedTo {
				t.Errorf("updated region=%q want %q", deref(tc.dst.phoneUpdates[0].VoiceRegion), tc.wantUpdatedTo)
			}
		})
	}
}

func TestMigrateInboundRegions_DomainBranches(t *testing.T) {
	const rawName = "acme.sip.ashburn.twilio.com"
	const vmName = "acme.vml.voice.tel"
	onVoiceML := []voiceml.SIPDomain{{DomainName: strp(vmName)}}
	twUs1 := &twroutes.RoutesV2SipDomain{VoiceRegion: strp("us1")}
	cases := []struct {
		name           string
		src            fakeInboundListSource
		routes         fakeInboundRouteSource
		dst            *fakeInboundRegionDest
		opts           Options
		wantStatus     ItemStatus
		wantDetail     string
		wantUpdates    int
		wantUpdatedTo  string
		wantIDContains []string
	}{
		{
			name: "missing domain", src: fakeInboundListSource{domains: []twapi.ApiV2010SipDomain{{}}},
			dst: &fakeInboundRegionDest{}, wantStatus: StatusFailed, wantDetail: "no domain_name",
		},
		{
			name: "absent on VoiceML", src: fakeInboundListSource{domains: []twapi.ApiV2010SipDomain{{DomainName: strp(rawName)}}},
			dst: &fakeInboundRegionDest{}, wantStatus: StatusSkipped, wantDetail: "not present on VoiceML",
		},
		{
			name: "no route Twilio", src: fakeInboundListSource{domains: []twapi.ApiV2010SipDomain{{DomainName: strp(rawName)}}},
			dst: &fakeInboundRegionDest{domains: onVoiceML}, wantStatus: StatusSkipped, wantDetail: "no route on Twilio",
		},
		{
			name: "Twilio fetch error", src: fakeInboundListSource{domains: []twapi.ApiV2010SipDomain{{DomainName: strp(rawName)}}},
			routes: fakeInboundRouteSource{domainErrs: map[string]error{rawName: errors.New("twilio boom")}},
			dst:    &fakeInboundRegionDest{domains: onVoiceML}, wantStatus: StatusFailed, wantDetail: "twilio boom",
		},
		{
			name: "VoiceML fetch error", src: fakeInboundListSource{domains: []twapi.ApiV2010SipDomain{{DomainName: strp(rawName)}}},
			routes:     fakeInboundRouteSource{domainRegions: map[string]*twroutes.RoutesV2SipDomain{rawName: twUs1}},
			dst:        &fakeInboundRegionDest{domains: onVoiceML, domainErrs: map[string]error{vmName: errors.New("voiceml boom")}},
			wantStatus: StatusFailed, wantDetail: "voiceml boom",
		},
		{
			name: "translates and updates region", src: fakeInboundListSource{domains: []twapi.ApiV2010SipDomain{{DomainName: strp(rawName)}}},
			routes: fakeInboundRouteSource{domainRegions: map[string]*twroutes.RoutesV2SipDomain{rawName: twUs1}},
			dst:    &fakeInboundRegionDest{domains: onVoiceML}, wantStatus: StatusCreated, wantDetail: "us1",
			wantUpdates: 1, wantUpdatedTo: "us1", wantIDContains: []string{rawName, vmName},
		},
		{
			name: "already matches", src: fakeInboundListSource{domains: []twapi.ApiV2010SipDomain{{DomainName: strp(rawName)}}},
			routes:     fakeInboundRouteSource{domainRegions: map[string]*twroutes.RoutesV2SipDomain{rawName: twUs1}},
			dst:        &fakeInboundRegionDest{domains: onVoiceML, domainRegions: map[string]*voiceml.RoutesV2SipDomain{vmName: {VoiceRegion: strp("us1")}}},
			wantStatus: StatusSkipped, wantDetail: "already matches",
		},
		{
			name: "both empty", src: fakeInboundListSource{domains: []twapi.ApiV2010SipDomain{{DomainName: strp(rawName)}}},
			routes:     fakeInboundRouteSource{domainRegions: map[string]*twroutes.RoutesV2SipDomain{rawName: {}}},
			dst:        &fakeInboundRegionDest{domains: onVoiceML, domainRegions: map[string]*voiceml.RoutesV2SipDomain{vmName: {}}},
			wantStatus: StatusSkipped, wantDetail: "no voice region set on Twilio",
		},
		{
			name: "dry run", src: fakeInboundListSource{domains: []twapi.ApiV2010SipDomain{{DomainName: strp(rawName)}}},
			routes: fakeInboundRouteSource{domainRegions: map[string]*twroutes.RoutesV2SipDomain{rawName: twUs1}},
			dst:    &fakeInboundRegionDest{domains: onVoiceML}, opts: Options{DryRun: true},
			wantStatus: StatusPlanned, wantDetail: "us1",
		},
		{
			name: "update rejected by server", src: fakeInboundListSource{domains: []twapi.ApiV2010SipDomain{{DomainName: strp(rawName)}}},
			routes:     fakeInboundRouteSource{domainRegions: map[string]*twroutes.RoutesV2SipDomain{rawName: twUs1}},
			dst:        &fakeInboundRegionDest{domains: onVoiceML, domainUpdateErr: &voiceml.APIError{StatusCode: http.StatusBadRequest, Code: 20400, Message: "invalid voice region"}},
			wantStatus: StatusFailed, wantDetail: "invalid voice region",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res, err := migrateInboundRegions(context.Background(), tc.src, tc.routes, tc.dst, tc.opts)
			if err != nil {
				t.Fatalf("migrate: %v", err)
			}
			if len(res.Items) != 1 {
				t.Fatalf("items=%+v", res.Items)
			}
			item := res.Items[0]
			if item.Status != tc.wantStatus || !strings.Contains(item.Detail, tc.wantDetail) {
				t.Errorf("item=%+v want status %q detail containing %q", item, tc.wantStatus, tc.wantDetail)
			}
			for _, want := range tc.wantIDContains {
				if !strings.Contains(item.ID, want) {
					t.Errorf("ID=%q missing %q", item.ID, want)
				}
			}
			if len(tc.dst.updatedDomains) != tc.wantUpdates {
				t.Errorf("updates=%d want %d", len(tc.dst.updatedDomains), tc.wantUpdates)
			}
			if tc.wantUpdates > 0 {
				if tc.dst.updatedDomains[0] != vmName || deref(tc.dst.domainUpdates[0].VoiceRegion) != tc.wantUpdatedTo {
					t.Errorf("updated domain=%q params=%+v", tc.dst.updatedDomains[0], tc.dst.domainUpdates[0])
				}
			}
		})
	}
}

func TestMigrateInboundRegions_ListErrors(t *testing.T) {
	cases := []struct {
		name string
		src  fakeInboundListSource
		dst  *fakeInboundRegionDest
	}{
		{"twilio numbers", fakeInboundListSource{numberErr: errors.New("x")}, &fakeInboundRegionDest{}},
		{"voiceml numbers", fakeInboundListSource{}, &fakeInboundRegionDest{phoneListErr: errors.New("x")}},
		{"twilio domains", fakeInboundListSource{domainErr: errors.New("x")}, &fakeInboundRegionDest{}},
		{"voiceml domains", fakeInboundListSource{}, &fakeInboundRegionDest{domainListErr: errors.New("x")}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := migrateInboundRegions(context.Background(), tc.src, fakeInboundRouteSource{}, tc.dst, Options{}); err == nil {
				t.Errorf("%s: expected error", tc.name)
			}
		})
	}
}

func TestInboundRegionsName(t *testing.T) {
	if (InboundRegions{}).Name() != "inbound-regions" {
		t.Errorf("name=%q", (InboundRegions{}).Name())
	}
}

func TestInboundRegionsMigrateAdapter(t *testing.T) {
	const accountPath = "/2010-04-01/Accounts/AC00000000000000000000000000abcd"
	postCount := 0
	twTransport := appRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		switch {
		case req.URL.Path == accountPath+"/IncomingPhoneNumbers.json":
			return appJSONResponse(req, http.StatusOK, `{"incoming_phone_numbers":[{"sid":"PNold","phone_number":"+12025550100"}]}`), nil
		case req.URL.Path == accountPath+"/SIP/Domains.json":
			return appJSONResponse(req, http.StatusOK, `{"domains":[{"sid":"SDold","domain_name":"acme.sip.twilio.com"}]}`), nil
		case strings.HasPrefix(req.URL.Path, "/v2/PhoneNumbers/"):
			return appJSONResponse(req, http.StatusOK, `{"phone_number":"+12025550100","voice_region":"us1"}`), nil
		case strings.HasPrefix(req.URL.Path, "/v2/SipDomains/"):
			return appJSONResponse(req, http.StatusOK, `{"sip_domain":"acme.sip.twilio.com","voice_region":"us1"}`), nil
		default:
			return nil, errors.New("unexpected Twilio request " + req.Method + " " + req.URL.Path)
		}
	})
	twClient := &client.Client{
		Credentials: client.NewCredentials("AC00000000000000000000000000abcd", "twiliotoken0000000000000000000"),
		HTTPClient:  &http.Client{Transport: twTransport},
	}
	twClient.SetAccountSid("AC00000000000000000000000000abcd")
	rc := twilio.NewRestClientWithParams(twilio.ClientParams{Client: twClient})

	vmTransport := appRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		switch {
		case req.Method == http.MethodPost && strings.HasPrefix(req.URL.Path, "/v2/PhoneNumbers/"):
			postCount++
			return appJSONResponse(req, http.StatusOK, `{"phone_number":"+12025550100","voice_region":"us1"}`), nil
		case req.Method == http.MethodPost && strings.HasPrefix(req.URL.Path, "/v2/SipDomains/"):
			postCount++
			return appJSONResponse(req, http.StatusOK, `{"sip_domain":"acme.vml.voice.tel","voice_region":"us1"}`), nil
		case req.URL.Path == accountPath+"/IncomingPhoneNumbers.json":
			return appJSONResponse(req, http.StatusOK, `{"incoming_phone_numbers":[{"sid":"PN1","phone_number":"+12025550100"}]}`), nil
		case req.URL.Path == accountPath+"/SIP/Domains.json":
			return appJSONResponse(req, http.StatusOK, `{"domains":[{"sid":"SD1","domain_name":"acme.vml.voice.tel"}]}`), nil
		case req.Method == http.MethodGet && strings.HasPrefix(req.URL.Path, "/v2/PhoneNumbers/"):
			return appJSONResponse(req, http.StatusOK, `{"phone_number":"+12025550100","voice_region":"us2"}`), nil
		case req.Method == http.MethodGet && strings.HasPrefix(req.URL.Path, "/v2/SipDomains/"):
			return appJSONResponse(req, http.StatusOK, `{"sip_domain":"acme.vml.voice.tel","voice_region":"de1"}`), nil
		default:
			return nil, errors.New("unexpected VoiceML request " + req.Method + " " + req.URL.Path)
		}
	})
	vc := newSIPTestClient(t, vmTransport)
	clients := &Clients{Twilio: rc.Api, TwilioRoutesV2: rc.RoutesV2, VoiceML: vc}

	res, err := (InboundRegions{}).Migrate(context.Background(), clients, Options{})
	if err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	if res.Count(StatusCreated) != 2 || res.HasFailures() {
		t.Errorf("result=%+v", res)
	}
	if postCount != 2 {
		t.Errorf("update POST count=%d want 2", postCount)
	}
}

// Before anything is migrated, a dry run says which regions a full run would
// set, without asking VoiceML about resources it does not have.
func TestMigrateInboundRegions_DryRunBeforeAnythingIsMigrated(t *testing.T) {
	src := fakeInboundListSource{
		numbers: []twapi.ApiV2010IncomingPhoneNumber{
			{PhoneNumber: strp("+12025550100")}, {PhoneNumber: strp("+12025550101")}, {PhoneNumber: strp("+12025550102")},
		},
		domains: []twapi.ApiV2010SipDomain{{DomainName: strp("a.sip.twilio.com")}, {DomainName: strp("b.sip.twilio.com")}},
	}
	routes := fakeInboundRouteSource{
		phoneRegions: map[string]*twroutes.RoutesV2PhoneNumber{
			"+12025550100": {VoiceRegion: strp("ie1")},
			"+12025550101": {},
		},
		domainRegions: map[string]*twroutes.RoutesV2SipDomain{
			"a.sip.twilio.com": {VoiceRegion: strp("au1")},
			"b.sip.twilio.com": {},
		},
	}
	asked := errors.New("asked VoiceML for the route of something it does not have")
	dst := &fakeInboundRegionDest{
		phoneErrs:  map[string]error{"+12025550100": asked, "+12025550101": asked, "+12025550102": asked},
		domainErrs: map[string]error{"a.vml.voice.tel": asked, "b.vml.voice.tel": asked},
	}

	res, err := migrateInboundRegions(context.Background(), src, routes, dst, Options{DryRun: true})
	if err != nil {
		t.Fatalf("migrate: %v", err)
	}
	want := []ItemResult{
		{"phone-number +12025550100", StatusPlanned, "would set voice region to ie1; the phone number has to be migrated to VoiceML first"},
		{"phone-number +12025550101", StatusSkipped, "no voice region set on Twilio"},
		{"phone-number +12025550102", StatusSkipped, "no route on Twilio"},
		{"sip-domain a.sip.twilio.com -> a.vml.voice.tel", StatusPlanned, "would set voice region to au1; the SIP domain has to be migrated to VoiceML first"},
		{"sip-domain b.sip.twilio.com -> b.vml.voice.tel", StatusSkipped, "no voice region set on Twilio"},
	}
	if !slices.Equal(res.Items, want) {
		t.Errorf("items:\n got %+v\nwant %+v", res.Items, want)
	}
	if len(dst.updatedPhones)+len(dst.updatedDomains) != 0 {
		t.Errorf("a dry run wrote: %v %v", dst.updatedPhones, dst.updatedDomains)
	}
}
