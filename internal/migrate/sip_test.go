package migrate

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	twapi "github.com/twilio/twilio-go/rest/api/v2010"
	voiceml "github.com/voicetel/voiceml-go-sdk"
)

// newRun builds a *sipRun with empty maps, ready for a test to call one
// method directly (surgical branch coverage, bypassing migrateSIP's gating).
func newRun(src sipSource, domains sipDomainsDest, credLists sipCredListsDest, acls sipACLsDest, opts Options) *sipRun {
	res := Result{Resource: "sip-trunking"}
	return &sipRun{
		ctx: context.Background(), src: src, domains: domains, credLists: credLists, acls: acls,
		pager: &fakeSIPPager{}, phoneSrc: fakePhoneSource{}, phoneDst: &fakePhoneDest{},
		opts: opts, res: &res,
		credListSIDByOldSID: map[string]string{}, aclSIDByOldSID: map[string]string{}, domainBySID: map[string]string{},
	}
}

// --- fakes ---

type fakeSIPSource struct {
	domains      []twapi.ApiV2010SipDomain
	credLists    []twapi.ApiV2010SipCredentialList
	creds        map[string][]twapi.ApiV2010SipCredential // keyed by cred-list sid
	acls         []twapi.ApiV2010SipIpAccessControlList
	ips          map[string][]twapi.ApiV2010SipIpAddress // keyed by acl sid
	credMaps     map[string][]twapi.ApiV2010SipCredentialListMapping
	aclMaps      map[string][]twapi.ApiV2010SipIpAccessControlListMapping
	authCredMaps map[string][]twapi.ApiV2010SipAuthCallsCredentialListMapping
	authACLMaps  map[string][]twapi.ApiV2010SipAuthCallsIpAccessControlListMapping
	regMaps      map[string][]twapi.ApiV2010SipAuthRegistrationsCredentialListMapping

	// Error injection, one per method, for exercising error-propagation
	// branches without a real network dependency.
	domainErr, credListErr, credErr, aclErr, ipErr, credMapErr, aclMapErr error
	authCredMapErr, authACLMapErr, regMapErr                              error
}

func (f fakeSIPSource) ListSipDomain(*twapi.ListSipDomainParams) ([]twapi.ApiV2010SipDomain, error) {
	if f.domainErr != nil {
		return nil, f.domainErr
	}
	return f.domains, nil
}
func (f fakeSIPSource) ListSipCredentialList(*twapi.ListSipCredentialListParams) ([]twapi.ApiV2010SipCredentialList, error) {
	if f.credListErr != nil {
		return nil, f.credListErr
	}
	return f.credLists, nil
}
func (f fakeSIPSource) ListSipCredential(listSid string, _ *twapi.ListSipCredentialParams) ([]twapi.ApiV2010SipCredential, error) {
	if f.credErr != nil {
		return nil, f.credErr
	}
	return f.creds[listSid], nil
}
func (f fakeSIPSource) ListSipIpAccessControlList(*twapi.ListSipIpAccessControlListParams) ([]twapi.ApiV2010SipIpAccessControlList, error) {
	if f.aclErr != nil {
		return nil, f.aclErr
	}
	return f.acls, nil
}
func (f fakeSIPSource) ListSipIpAddress(aclSid string, _ *twapi.ListSipIpAddressParams) ([]twapi.ApiV2010SipIpAddress, error) {
	if f.ipErr != nil {
		return nil, f.ipErr
	}
	return f.ips[aclSid], nil
}
func (f fakeSIPSource) ListSipCredentialListMapping(domainSid string, _ *twapi.ListSipCredentialListMappingParams) ([]twapi.ApiV2010SipCredentialListMapping, error) {
	if f.credMapErr != nil {
		return nil, f.credMapErr
	}
	return f.credMaps[domainSid], nil
}
func (f fakeSIPSource) ListSipIpAccessControlListMapping(domainSid string, _ *twapi.ListSipIpAccessControlListMappingParams) ([]twapi.ApiV2010SipIpAccessControlListMapping, error) {
	if f.aclMapErr != nil {
		return nil, f.aclMapErr
	}
	return f.aclMaps[domainSid], nil
}
func (f fakeSIPSource) ListSipAuthCallsCredentialListMapping(domainSid string, _ *twapi.ListSipAuthCallsCredentialListMappingParams) ([]twapi.ApiV2010SipAuthCallsCredentialListMapping, error) {
	if f.authCredMapErr != nil {
		return nil, f.authCredMapErr
	}
	return f.authCredMaps[domainSid], nil
}
func (f fakeSIPSource) ListSipAuthCallsIpAccessControlListMapping(domainSid string, _ *twapi.ListSipAuthCallsIpAccessControlListMappingParams) ([]twapi.ApiV2010SipAuthCallsIpAccessControlListMapping, error) {
	if f.authACLMapErr != nil {
		return nil, f.authACLMapErr
	}
	return f.authACLMaps[domainSid], nil
}
func (f fakeSIPSource) ListSipAuthRegistrationsCredentialListMapping(domainSid string, _ *twapi.ListSipAuthRegistrationsCredentialListMappingParams) ([]twapi.ApiV2010SipAuthRegistrationsCredentialListMapping, error) {
	if f.regMapErr != nil {
		return nil, f.regMapErr
	}
	return f.regMaps[domainSid], nil
}

type fakeSIPCredLists struct {
	existing         []voiceml.SIPCredentialList
	existingCred     []voiceml.SIPCredential
	created          []string // friendly names
	credentials      []voiceml.CreateSIPCredentialParams
	credentialListID []string // list SID each credential was created under
	nextSID          int

	listErr, createErr, listCredErr, createCredErr error
}

func (f *fakeSIPCredLists) List(context.Context, voiceml.ListSIPParams) (*voiceml.SIPCredentialListList, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	return &voiceml.SIPCredentialListList{CredentialLists: f.existing}, nil
}
func (f *fakeSIPCredLists) Create(_ context.Context, p voiceml.CreateSIPCredentialListParams) (*voiceml.SIPCredentialList, error) {
	if f.createErr != nil {
		return nil, f.createErr
	}
	f.created = append(f.created, p.FriendlyName)
	f.nextSID++
	return &voiceml.SIPCredentialList{Sid: strp(fmt.Sprintf("CLnew%d", f.nextSID)), FriendlyName: strp(p.FriendlyName)}, nil
}
func (f *fakeSIPCredLists) ListCredentials(context.Context, string, voiceml.ListPageParams) (*voiceml.SIPCredentialPage, error) {
	if f.listCredErr != nil {
		return nil, f.listCredErr
	}
	return &voiceml.SIPCredentialPage{Credentials: f.existingCred}, nil
}
func (f *fakeSIPCredLists) CreateCredential(_ context.Context, listSID string, p voiceml.CreateSIPCredentialParams) (*voiceml.SIPCredential, error) {
	if f.createCredErr != nil {
		return nil, f.createCredErr
	}
	f.credentials = append(f.credentials, p)
	f.credentialListID = append(f.credentialListID, listSID)
	return &voiceml.SIPCredential{Username: strp(p.Username)}, nil
}

type fakeSIPACLs struct {
	existing            []voiceml.SIPIpAccessControlList
	existingIP          []voiceml.SIPIpAddress
	created             []string
	ips                 []voiceml.CreateSIPIpAddressParams
	ipListID            []string // ACL SID each IP was created under
	nextSID             int
	requireFriendlyName bool // enforce VoiceML's non-empty FriendlyName rule and persist created IPs

	listErr, createErr, listIPErr, createIPErr error
}

func (f *fakeSIPACLs) List(context.Context, voiceml.ListSIPParams) (*voiceml.SIPIpAccessControlListList, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	return &voiceml.SIPIpAccessControlListList{IpAccessControlLists: f.existing}, nil
}
func (f *fakeSIPACLs) Create(_ context.Context, p voiceml.CreateSIPIpAccessControlListParams) (*voiceml.SIPIpAccessControlList, error) {
	if f.createErr != nil {
		return nil, f.createErr
	}
	f.created = append(f.created, p.FriendlyName)
	f.nextSID++
	return &voiceml.SIPIpAccessControlList{Sid: strp(fmt.Sprintf("ALnew%d", f.nextSID)), FriendlyName: strp(p.FriendlyName)}, nil
}
func (f *fakeSIPACLs) ListIpAddresses(context.Context, string, voiceml.ListSIPParams) (*voiceml.SIPIpAddressList, error) {
	if f.listIPErr != nil {
		return nil, f.listIPErr
	}
	return &voiceml.SIPIpAddressList{IpAddresses: f.existingIP}, nil
}
func (f *fakeSIPACLs) CreateIpAddress(_ context.Context, aclSID string, p voiceml.CreateSIPIpAddressParams) (*voiceml.SIPIpAddress, error) {
	if f.createIPErr != nil {
		return nil, f.createIPErr
	}
	if f.requireFriendlyName && p.FriendlyName == "" {
		return nil, &voiceml.APIError{StatusCode: http.StatusBadRequest, Code: 20001, Message: "FriendlyName and IpAddress are required"}
	}
	f.ips = append(f.ips, p)
	f.ipListID = append(f.ipListID, aclSID)
	created := voiceml.SIPIpAddress{
		Sid:          strp(fmt.Sprintf("IPnew%d", len(f.ips))),
		FriendlyName: strp(p.FriendlyName),
		IpAddress:    strp(p.IpAddress),
	}
	if p.CidrPrefixLength != nil {
		created.CidrPrefixLength = *p.CidrPrefixLength
	}
	if f.requireFriendlyName {
		f.existingIP = append(f.existingIP, created)
	}
	return &created, nil
}

type fakeSIPDomains struct {
	existing        []voiceml.SIPDomain
	existingCredMap []voiceml.SIPDomainMapping
	existingACLMap  []voiceml.SIPDomainMapping
	existingRegMap  []voiceml.SIPAuthDomainMapping
	created         []string
	createdDomains  []voiceml.CreateSIPDomainParams
	credMaps        []string // credential-list SIDs mapped
	aclMaps         []string // ACL SIDs mapped
	regMaps         []string // credential-list SIDs registered
	credMapCalls    int
	aclMapCalls     int
	regMapCalls     int
	credMapNext     *string
	aclMapNext      *string
	regMapNext      *string

	listErr, createErr, listCredMapErr, createCredMapErr, listACLMapErr, createACLMapErr error
	listRegMapErr, createRegMapErr                                                       error
}

func (f *fakeSIPDomains) List(context.Context, voiceml.ListSIPParams) (*voiceml.SIPDomainList, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	return &voiceml.SIPDomainList{Domains: f.existing}, nil
}
func (f *fakeSIPDomains) Create(_ context.Context, p voiceml.CreateSIPDomainParams) (*voiceml.SIPDomain, error) {
	if f.createErr != nil {
		return nil, f.createErr
	}
	f.created = append(f.created, p.DomainName)
	f.createdDomains = append(f.createdDomains, p)
	return &voiceml.SIPDomain{Sid: strp("SDnew"), DomainName: strp(p.DomainName)}, nil
}
func (f *fakeSIPDomains) ListCredentialListMappings(context.Context, string, voiceml.ListPageParams) (*voiceml.SIPCredentialListMappingList, error) {
	if f.listCredMapErr != nil {
		return nil, f.listCredMapErr
	}
	return &voiceml.SIPCredentialListMappingList{CredentialListMappings: f.existingCredMap, Page: voiceml.Page{NextPageURI: f.credMapNext}}, nil
}
func (f *fakeSIPDomains) CreateCredentialListMapping(_ context.Context, _ string, p voiceml.CreateSIPCredentialListMappingParams) (*voiceml.SIPDomainMapping, error) {
	f.credMapCalls++
	if f.createCredMapErr != nil {
		return nil, f.createCredMapErr
	}
	f.credMaps = append(f.credMaps, p.CredentialListSid)
	return &voiceml.SIPDomainMapping{}, nil
}
func (f *fakeSIPDomains) ListIpAccessControlListMappings(context.Context, string, voiceml.ListPageParams) (*voiceml.SIPIpAccessControlListMappingList, error) {
	if f.listACLMapErr != nil {
		return nil, f.listACLMapErr
	}
	return &voiceml.SIPIpAccessControlListMappingList{IpAccessControlListMappings: f.existingACLMap, Page: voiceml.Page{NextPageURI: f.aclMapNext}}, nil
}
func (f *fakeSIPDomains) CreateIpAccessControlListMapping(_ context.Context, _ string, p voiceml.CreateSIPIpAccessControlListMappingParams) (*voiceml.SIPDomainMapping, error) {
	f.aclMapCalls++
	if f.createACLMapErr != nil {
		return nil, f.createACLMapErr
	}
	f.aclMaps = append(f.aclMaps, p.IpAccessControlListSid)
	return &voiceml.SIPDomainMapping{}, nil
}
func (f *fakeSIPDomains) ListAuthRegistrationsCredentialListMappings(context.Context, string, voiceml.ListPageParams) (*voiceml.SIPAuthDomainMappingList, error) {
	if f.listRegMapErr != nil {
		return nil, f.listRegMapErr
	}
	return &voiceml.SIPAuthDomainMappingList{Contents: f.existingRegMap, Page: voiceml.Page{NextPageURI: f.regMapNext}}, nil
}
func (f *fakeSIPDomains) CreateAuthRegistrationsCredentialListMapping(_ context.Context, _ string, p voiceml.CreateSIPCredentialListMappingParams) (*voiceml.SIPAuthDomainMapping, error) {
	f.regMapCalls++
	if f.createRegMapErr != nil {
		return nil, f.createRegMapErr
	}
	f.regMaps = append(f.regMaps, p.CredentialListSid)
	return &voiceml.SIPAuthDomainMapping{}, nil
}

type fakeSIPPager struct {
	credNext map[string]*voiceml.SIPCredentialListMappingList
	aclNext  map[string]*voiceml.SIPIpAccessControlListMappingList
	regNext  map[string]*voiceml.SIPAuthDomainMappingList
	err      error
}

func (p *fakeSIPPager) NextPage(_ context.Context, current voiceml.PageLinks, next any) (bool, error) {
	page, ok := current.(voiceml.Page)
	if !ok || page.NextPageURI == nil || *page.NextPageURI == "" {
		return false, nil
	}
	if p.err != nil {
		return false, p.err
	}
	switch out := next.(type) {
	case *voiceml.SIPCredentialListMappingList:
		np := p.credNext[*page.NextPageURI]
		if np == nil {
			return false, nil
		}
		*out = *np
		return true, nil
	case *voiceml.SIPIpAccessControlListMappingList:
		np := p.aclNext[*page.NextPageURI]
		if np == nil {
			return false, nil
		}
		*out = *np
		return true, nil
	case *voiceml.SIPAuthDomainMappingList:
		np := p.regNext[*page.NextPageURI]
		if np == nil {
			return false, nil
		}
		*out = *np
		return true, nil
	}
	return false, nil
}

// --- tests ---

func sampleSIPSource() fakeSIPSource {
	return fakeSIPSource{
		credLists: []twapi.ApiV2010SipCredentialList{{Sid: strp("CLold"), FriendlyName: strp("Phones")}},
		creds:     map[string][]twapi.ApiV2010SipCredential{"CLold": {{Username: strp("7501")}}},
		acls:      []twapi.ApiV2010SipIpAccessControlList{{Sid: strp("ALold"), FriendlyName: strp("Office")}},
		ips:       map[string][]twapi.ApiV2010SipIpAddress{"ALold": {{FriendlyName: strp("hq"), IpAddress: strp("203.0.113.4"), CidrPrefixLength: 32}}},
		domains:   []twapi.ApiV2010SipDomain{{Sid: strp("SDold"), DomainName: strp("acme.vml.voice.tel")}},
		credMaps:  map[string][]twapi.ApiV2010SipCredentialListMapping{"SDold": {{Sid: strp("CLold"), FriendlyName: strp("Phones")}}},
		aclMaps:   map[string][]twapi.ApiV2010SipIpAccessControlListMapping{"SDold": {{Sid: strp("ALold"), FriendlyName: strp("Office")}}},
	}
}

func TestMigrateSIP_FullGraph(t *testing.T) {
	src := sampleSIPSource()
	domains, credLists, acls := &fakeSIPDomains{}, &fakeSIPCredLists{}, &fakeSIPACLs{}

	res, err := migrateSIP(context.Background(), src, domains, credLists, acls, &fakeSIPPager{}, fakePhoneSource{}, &fakePhoneDest{}, Options{})
	if err != nil {
		t.Fatalf("migrate: %v", err)
	}

	if len(credLists.created) != 1 || credLists.created[0] != "Phones" {
		t.Errorf("cred list not created: %+v", credLists.created)
	}
	if len(credLists.credentials) != 1 || credLists.credentials[0].Username != "7501" {
		t.Errorf("credential not created: %+v", credLists.credentials)
	}
	if len(credLists.credentials[0].Password) != generatedPasswordLen {
		t.Errorf("credential password not generated: %q", credLists.credentials[0].Password)
	}
	if len(acls.created) != 1 || len(acls.ips) != 1 || acls.ips[0].IpAddress != "203.0.113.4" {
		t.Errorf("ACL/IP not created: %+v / %+v", acls.created, acls.ips)
	}
	if len(domains.created) != 1 || domains.created[0] != "acme.vml.voice.tel" {
		t.Errorf("domain not created: %+v", domains.created)
	}
	// Mappings must be re-pointed at the NEW VoiceML SIDs, not the Twilio ones.
	if len(domains.credMaps) != 1 || domains.credMaps[0] != "CLnew1" {
		t.Errorf("cred-list mapping not remapped: %+v", domains.credMaps)
	}
	if len(domains.aclMaps) != 1 || domains.aclMaps[0] != "ALnew1" {
		t.Errorf("ACL mapping not remapped: %+v", domains.aclMaps)
	}

	// The generated password must be surfaced in a created-credential item.
	var found bool
	for _, it := range res.Items {
		if strings.HasPrefix(it.ID, "credential 7501") && it.Status == StatusCreated && strings.Contains(it.Detail, "NEW generated password") {
			found = true
		}
	}
	if !found {
		t.Errorf("generated password not reported: %+v", res.Items)
	}
}

func TestMigrateSIP_DryRun(t *testing.T) {
	src := sampleSIPSource()
	src.regMaps = map[string][]twapi.ApiV2010SipAuthRegistrationsCredentialListMapping{"SDold": {{Sid: strp("CLold"), FriendlyName: strp("Phones")}}}
	domains, credLists, acls := &fakeSIPDomains{}, &fakeSIPCredLists{}, &fakeSIPACLs{}

	res, err := migrateSIP(context.Background(), src, domains, credLists, acls, &fakeSIPPager{}, fakePhoneSource{}, &fakePhoneDest{}, Options{DryRun: true})
	if err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if len(credLists.created) != 0 || len(domains.created) != 0 || len(acls.created) != 0 {
		t.Errorf("dry run must not write")
	}
	if len(credLists.credentials) != 0 || len(acls.ips) != 0 || domains.credMapCalls != 0 || domains.aclMapCalls != 0 || domains.regMapCalls != 0 {
		t.Errorf("dry run read or wrote what is only planned: %+v %+v %+v", credLists, acls, domains)
	}
	// The plan names everything that a real run creates.
	for _, id := range []string{
		"credential-list Phones", "credential 7501 (Phones)", "ip-acl Office", "ip 203.0.113.4 (Office)",
		"domain acme.vml.voice.tel -> acme.vml.voice.tel", "cred-list-mapping Phones (CLold) -> acme.vml.voice.tel",
		"registration-mapping Phones (CLold) -> acme.vml.voice.tel", "ip-acl-mapping Office (ALold) -> acme.vml.voice.tel",
	} {
		wantItem(t, res, id, StatusPlanned, "")
	}
	if len(res.Items) != 8 {
		t.Errorf("want 8 items, got %+v", res.Items)
	}
}

// The domain is on VoiceML already, but its lists are not.
func TestMigrateSIP_DryRunMapsPlannedLists(t *testing.T) {
	src := sampleSIPSource()
	src.credMaps["SDold"] = append(src.credMaps["SDold"], twapi.ApiV2010SipCredentialListMapping{Sid: strp("CLgone"), FriendlyName: strp("Gone")})
	domains := &fakeSIPDomains{existing: []voiceml.SIPDomain{{Sid: strp("SDx"), DomainName: strp("acme.vml.voice.tel")}}}

	res, err := migrateSIP(context.Background(), src, domains, &fakeSIPCredLists{}, &fakeSIPACLs{}, &fakeSIPPager{}, fakePhoneSource{}, &fakePhoneDest{}, Options{DryRun: true})
	if err != nil {
		t.Fatalf("migrate: %v", err)
	}
	wantItem(t, res, "cred-list-mapping Phones (CLold) -> acme.vml.voice.tel", StatusPlanned, "")
	wantItem(t, res, "ip-acl-mapping Office (ALold) -> acme.vml.voice.tel", StatusPlanned, "")
	wantItem(t, res, "cred-list-mapping Gone (CLgone) -> acme.vml.voice.tel", StatusFailed, "no migrated credential list")
}

// cutOffCredLists is a VoiceML that stores the credential, but whose answer to
// the first one is err. cancel, if set, interrupts the run at that moment.
type cutOffCredLists struct {
	fakeSIPCredLists
	err    error
	cancel func()
}

func (f *cutOffCredLists) CreateCredential(ctx context.Context, listSID string, p voiceml.CreateSIPCredentialParams) (*voiceml.SIPCredential, error) {
	if _, err := f.fakeSIPCredLists.CreateCredential(ctx, listSID, p); err != nil {
		return nil, err
	}
	if f.cancel != nil {
		f.cancel()
	}
	return nil, f.err
}

func TestMigrateCredentials_ReportsPasswordWhenOutcomeIsUnknown(t *testing.T) {
	src := fakeSIPSource{creds: map[string][]twapi.ApiV2010SipCredential{"CL1": {{Username: strp("7501")}, {Username: strp("7502")}}}}

	t.Run("interrupted", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		dst := &cutOffCredLists{err: context.Canceled, cancel: cancel}
		r := newRun(src, &fakeSIPDomains{}, dst, &fakeSIPACLs{}, Options{})
		r.ctx = ctx
		if err := r.migrateCredentials("CL1", "Phones", "CLnew"); err != nil {
			t.Fatalf("migrate: %v", err)
		}
		if len(dst.credentials) != 1 {
			t.Fatalf("nothing should be sent after the interruption, got %+v", dst.credentials)
		}
		wantItem(t, *r.res, "credential 7501 (Phones)", StatusFailed, dst.credentials[0].Password)
		wantItem(t, *r.res, "credential 7501 (Phones)", StatusFailed, "may have been created")
		if it := itemOf(t, *r.res, "credential 7502 (Phones)"); it.Status != StatusFailed || it.Detail != context.Canceled.Error() {
			t.Errorf("credential that was never sent: %+v", it)
		}
	})

	t.Run("refused", func(t *testing.T) {
		dst := &cutOffCredLists{err: fmt.Errorf("create: %w", &voiceml.APIError{StatusCode: 400, Message: "no"})}
		r := newRun(src, &fakeSIPDomains{}, dst, &fakeSIPACLs{}, Options{})
		if err := r.migrateCredentials("CL1", "Phones", "CLnew"); err != nil {
			t.Fatalf("migrate: %v", err)
		}
		for i, it := range r.res.Items {
			if it.Status != StatusFailed || strings.Contains(it.Detail, dst.credentials[i].Password) || strings.Contains(it.Detail, "may have been") {
				t.Errorf("a refused credential does not exist: %+v", it)
			}
		}
	})
}

func TestMigrateSIP_SkipsExisting(t *testing.T) {
	src := sampleSIPSource()
	// Everything already exists on VoiceML → every item should be skipped and
	// nothing created.
	domains := &fakeSIPDomains{
		existing:        []voiceml.SIPDomain{{Sid: strp("SDx"), DomainName: strp("acme.vml.voice.tel")}},
		existingCredMap: []voiceml.SIPDomainMapping{{Sid: strp("CLx")}},
		existingACLMap:  []voiceml.SIPDomainMapping{{Sid: strp("ALx")}},
	}
	credLists := &fakeSIPCredLists{
		existing:     []voiceml.SIPCredentialList{{Sid: strp("CLx"), FriendlyName: strp("Phones")}},
		existingCred: []voiceml.SIPCredential{{Username: strp("7501")}},
	}
	acls := &fakeSIPACLs{
		existing:   []voiceml.SIPIpAccessControlList{{Sid: strp("ALx"), FriendlyName: strp("Office")}},
		existingIP: []voiceml.SIPIpAddress{{IpAddress: strp("203.0.113.4")}},
	}

	res, err := migrateSIP(context.Background(), src, domains, credLists, acls, &fakeSIPPager{}, fakePhoneSource{}, &fakePhoneDest{}, Options{})
	if err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if len(credLists.created)+len(credLists.credentials)+len(acls.created)+len(acls.ips)+len(domains.created)+len(domains.credMaps)+len(domains.aclMaps) != 0 {
		t.Errorf("nothing should be created when all resources exist")
	}
	if res.Count(StatusCreated) != 0 || res.Count(StatusSkipped) == 0 {
		t.Errorf("expected all-skipped, got %+v", res)
	}
}

func TestSIPName(t *testing.T) {
	if (SIP{}).Name() != "sip-trunking" {
		t.Errorf("name=%q", (SIP{}).Name())
	}
}

// --- migrateCredentialLists branch coverage ---

func TestMigrateCredentialLists_TwilioListError(t *testing.T) {
	r := newRun(fakeSIPSource{credListErr: errors.New("boom")}, &fakeSIPDomains{}, &fakeSIPCredLists{}, &fakeSIPACLs{}, Options{})
	if err := r.migrateCredentialLists(); err == nil || !strings.Contains(err.Error(), "list Twilio SIP credential lists") {
		t.Fatalf("got %v", err)
	}
}

func TestMigrateCredentialLists_VoiceMLListError(t *testing.T) {
	r := newRun(fakeSIPSource{}, &fakeSIPDomains{}, &fakeSIPCredLists{listErr: errors.New("boom")}, &fakeSIPACLs{}, Options{})
	if err := r.migrateCredentialLists(); err == nil || !strings.Contains(err.Error(), "list VoiceML SIP credential lists") {
		t.Fatalf("got %v", err)
	}
}

func TestMigrateCredentialLists_EmptyName(t *testing.T) {
	src := fakeSIPSource{credLists: []twapi.ApiV2010SipCredentialList{{Sid: strp("CL1")}}}
	r := newRun(src, &fakeSIPDomains{}, &fakeSIPCredLists{}, &fakeSIPACLs{}, Options{})
	if err := r.migrateCredentialLists(); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if r.res.Count(StatusFailed) != 1 {
		t.Errorf("expected 1 failed item, got %+v", r.res.Items)
	}
}

func TestMigrateCredentialLists_CreateError(t *testing.T) {
	src := fakeSIPSource{credLists: []twapi.ApiV2010SipCredentialList{{Sid: strp("CL1"), FriendlyName: strp("Phones")}}}
	r := newRun(src, &fakeSIPDomains{}, &fakeSIPCredLists{createErr: errors.New("boom")}, &fakeSIPACLs{}, Options{})
	if err := r.migrateCredentialLists(); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if r.res.Count(StatusFailed) != 1 {
		t.Errorf("expected 1 failed item, got %+v", r.res.Items)
	}
}

// --- migrateCredentials branch coverage ---

func TestMigrateCredentials_TwilioListError(t *testing.T) {
	r := newRun(fakeSIPSource{credErr: errors.New("boom")}, &fakeSIPDomains{}, &fakeSIPCredLists{}, &fakeSIPACLs{}, Options{})
	if err := r.migrateCredentials("CL1", "Phones", "CLnew"); err == nil || !strings.Contains(err.Error(), "list Twilio SIP credentials for Phones") {
		t.Fatalf("got %v", err)
	}
}

func TestMigrateCredentials_VoiceMLListError(t *testing.T) {
	r := newRun(fakeSIPSource{}, &fakeSIPDomains{}, &fakeSIPCredLists{listCredErr: errors.New("boom")}, &fakeSIPACLs{}, Options{})
	if err := r.migrateCredentials("CL1", "Phones", "CLnew"); err == nil || !strings.Contains(err.Error(), "list VoiceML SIP credentials") {
		t.Fatalf("got %v", err)
	}
}

func TestMigrateCredentials_EmptyUsername(t *testing.T) {
	src := fakeSIPSource{creds: map[string][]twapi.ApiV2010SipCredential{"CL1": {{}}}}
	r := newRun(src, &fakeSIPDomains{}, &fakeSIPCredLists{}, &fakeSIPACLs{}, Options{})
	if err := r.migrateCredentials("CL1", "Phones", "CLnew"); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if r.res.Count(StatusFailed) != 1 {
		t.Errorf("expected 1 failed item, got %+v", r.res.Items)
	}
}

func TestMigrateCredentials_GeneratePasswordError(t *testing.T) {
	orig := rand.Reader
	rand.Reader = failingReader{}
	defer func() { rand.Reader = orig }()

	src := fakeSIPSource{creds: map[string][]twapi.ApiV2010SipCredential{"CL1": {{Username: strp("7501")}}}}
	r := newRun(src, &fakeSIPDomains{}, &fakeSIPCredLists{}, &fakeSIPACLs{}, Options{})
	if err := r.migrateCredentials("CL1", "Phones", "CLnew"); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if r.res.Count(StatusFailed) != 1 {
		t.Errorf("expected 1 failed item, got %+v", r.res.Items)
	}
}

func TestMigrateCredentials_CreateError(t *testing.T) {
	src := fakeSIPSource{creds: map[string][]twapi.ApiV2010SipCredential{"CL1": {{Username: strp("7501")}}}}
	r := newRun(src, &fakeSIPDomains{}, &fakeSIPCredLists{createCredErr: errors.New("boom")}, &fakeSIPACLs{}, Options{})
	if err := r.migrateCredentials("CL1", "Phones", "CLnew"); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if r.res.Count(StatusFailed) != 1 {
		t.Errorf("expected 1 failed item, got %+v", r.res.Items)
	}
}

// --- migrateAccessControlLists branch coverage ---

func TestMigrateAccessControlLists_TwilioListError(t *testing.T) {
	r := newRun(fakeSIPSource{aclErr: errors.New("boom")}, &fakeSIPDomains{}, &fakeSIPCredLists{}, &fakeSIPACLs{}, Options{})
	if err := r.migrateAccessControlLists(); err == nil || !strings.Contains(err.Error(), "list Twilio SIP IP ACLs") {
		t.Fatalf("got %v", err)
	}
}

func TestMigrateAccessControlLists_VoiceMLListError(t *testing.T) {
	r := newRun(fakeSIPSource{}, &fakeSIPDomains{}, &fakeSIPCredLists{}, &fakeSIPACLs{listErr: errors.New("boom")}, Options{})
	if err := r.migrateAccessControlLists(); err == nil || !strings.Contains(err.Error(), "list VoiceML SIP IP ACLs") {
		t.Fatalf("got %v", err)
	}
}

func TestMigrateAccessControlLists_EmptyName(t *testing.T) {
	src := fakeSIPSource{acls: []twapi.ApiV2010SipIpAccessControlList{{Sid: strp("AL1")}}}
	r := newRun(src, &fakeSIPDomains{}, &fakeSIPCredLists{}, &fakeSIPACLs{}, Options{})
	if err := r.migrateAccessControlLists(); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if r.res.Count(StatusFailed) != 1 {
		t.Errorf("expected 1 failed item, got %+v", r.res.Items)
	}
}

func TestMigrateAccessControlLists_CreateError(t *testing.T) {
	src := fakeSIPSource{acls: []twapi.ApiV2010SipIpAccessControlList{{Sid: strp("AL1"), FriendlyName: strp("Office")}}}
	r := newRun(src, &fakeSIPDomains{}, &fakeSIPCredLists{}, &fakeSIPACLs{createErr: errors.New("boom")}, Options{})
	if err := r.migrateAccessControlLists(); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if r.res.Count(StatusFailed) != 1 {
		t.Errorf("expected 1 failed item, got %+v", r.res.Items)
	}
}

// --- migrateIPAddresses branch coverage ---

func TestMigrateIPAddresses_TwilioListError(t *testing.T) {
	r := newRun(fakeSIPSource{ipErr: errors.New("boom")}, &fakeSIPDomains{}, &fakeSIPCredLists{}, &fakeSIPACLs{}, Options{})
	if err := r.migrateIPAddresses("AL1", "Office", "ALnew"); err == nil || !strings.Contains(err.Error(), "list Twilio SIP IP addresses for Office") {
		t.Fatalf("got %v", err)
	}
}

func TestMigrateIPAddresses_VoiceMLListError(t *testing.T) {
	r := newRun(fakeSIPSource{}, &fakeSIPDomains{}, &fakeSIPCredLists{}, &fakeSIPACLs{listIPErr: errors.New("boom")}, Options{})
	if err := r.migrateIPAddresses("AL1", "Office", "ALnew"); err == nil || !strings.Contains(err.Error(), "list VoiceML SIP IP addresses") {
		t.Fatalf("got %v", err)
	}
}

func TestMigrateIPAddresses_EmptyAddr(t *testing.T) {
	src := fakeSIPSource{ips: map[string][]twapi.ApiV2010SipIpAddress{"AL1": {{}}}}
	r := newRun(src, &fakeSIPDomains{}, &fakeSIPCredLists{}, &fakeSIPACLs{}, Options{})
	if err := r.migrateIPAddresses("AL1", "Office", "ALnew"); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if r.res.Count(StatusFailed) != 1 {
		t.Errorf("expected 1 failed item, got %+v", r.res.Items)
	}
}

func TestMigrateIPAddresses_CreateError(t *testing.T) {
	src := fakeSIPSource{ips: map[string][]twapi.ApiV2010SipIpAddress{"AL1": {{IpAddress: strp("203.0.113.4")}}}}
	r := newRun(src, &fakeSIPDomains{}, &fakeSIPCredLists{}, &fakeSIPACLs{createIPErr: errors.New("boom")}, Options{})
	if err := r.migrateIPAddresses("AL1", "Office", "ALnew"); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if r.res.Count(StatusFailed) != 1 {
		t.Errorf("expected 1 failed item, got %+v", r.res.Items)
	}
}

func TestMigrateIPAddresses_NoCidr(t *testing.T) {
	// CidrPrefixLength <= 0 must not set params.CidrPrefixLength.
	src := fakeSIPSource{ips: map[string][]twapi.ApiV2010SipIpAddress{"AL1": {{IpAddress: strp("203.0.113.5"), CidrPrefixLength: 0}}}}
	acls := &fakeSIPACLs{}
	r := newRun(src, &fakeSIPDomains{}, &fakeSIPCredLists{}, acls, Options{})
	if err := r.migrateIPAddresses("AL1", "Office", "ALnew"); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if len(acls.ips) != 1 || acls.ips[0].CidrPrefixLength != nil {
		t.Errorf("expected no CIDR set, got %+v", acls.ips)
	}
}

// A /24 is not covered by the /32 of the same address: callers in the rest of
// the network would stay blocked.
func TestMigrateIPAddresses_PrefixLengthTellsEntriesApart(t *testing.T) {
	src := fakeSIPSource{ips: map[string][]twapi.ApiV2010SipIpAddress{"AL1": {
		{IpAddress: strp("203.0.113.0"), CidrPrefixLength: 24},
		{IpAddress: strp("203.0.113.0"), CidrPrefixLength: 32},
	}}}
	acls := &fakeSIPACLs{existingIP: []voiceml.SIPIpAddress{{IpAddress: strp("203.0.113.0"), CidrPrefixLength: 32}}}
	r := newRun(src, &fakeSIPDomains{}, &fakeSIPCredLists{}, acls, Options{})
	if err := r.migrateIPAddresses("AL1", "Office", "ALnew"); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	want := []ItemResult{
		{ID: "ip 203.0.113.0/24 (Office)", Status: StatusCreated},
		{ID: "ip 203.0.113.0 (Office)", Status: StatusSkipped, Detail: "already present on VoiceML"},
	}
	if !slices.Equal(r.res.Items, want) {
		t.Errorf("items=%+v want %+v", r.res.Items, want)
	}
	if len(acls.ips) != 1 || voiceml.IntValue(acls.ips[0].CidrPrefixLength) != 24 {
		t.Errorf("created=%+v, want the /24", acls.ips)
	}
}

func TestMigrateIPAddresses_EmptyFriendlyNameFallback(t *testing.T) {
	t.Run("fake enforces VoiceML friendly name rule", func(t *testing.T) {
		acls := &fakeSIPACLs{requireFriendlyName: true}
		_, err := acls.CreateIpAddress(context.Background(), "ALnew", voiceml.CreateSIPIpAddressParams{IpAddress: "199.101.184.146"})
		var apiErr *voiceml.APIError
		if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusBadRequest || apiErr.Code != 20001 {
			t.Fatalf("expected HTTP 400 code 20001 APIError, got %v", err)
		}
	})

	t.Run("empty friendly name falls back to IP and second run skips", func(t *testing.T) {
		src := fakeSIPSource{ips: map[string][]twapi.ApiV2010SipIpAddress{"AL1": {
			{IpAddress: strp("199.101.184.146"), FriendlyName: strp(""), CidrPrefixLength: 32},
		}}}
		acls := &fakeSIPACLs{requireFriendlyName: true}
		r := newRun(src, &fakeSIPDomains{}, &fakeSIPCredLists{}, acls, Options{})
		if err := r.migrateIPAddresses("AL1", "sbc.nc", "ALnew"); err != nil {
			t.Fatalf("migrate: %v", err)
		}
		want := []ItemResult{{ID: "ip 199.101.184.146 (sbc.nc)", Status: StatusCreated}}
		if !slices.Equal(r.res.Items, want) || r.res.Count(StatusFailed) != 0 {
			t.Fatalf("items=%+v, want %+v and zero failed", r.res.Items, want)
		}
		if len(acls.ips) != 1 || acls.ips[0].FriendlyName != "199.101.184.146" || acls.ips[0].IpAddress != "199.101.184.146" {
			t.Fatalf("CreateIpAddress params=%+v, want FriendlyName and IpAddress both 199.101.184.146", acls.ips)
		}

		r2 := newRun(src, &fakeSIPDomains{}, &fakeSIPCredLists{}, acls, Options{})
		if err := r2.migrateIPAddresses("AL1", "sbc.nc", "ALnew"); err != nil {
			t.Fatalf("second migrate: %v", err)
		}
		wantSecond := []ItemResult{{ID: "ip 199.101.184.146 (sbc.nc)", Status: StatusSkipped, Detail: "already present on VoiceML"}}
		if !slices.Equal(r2.res.Items, wantSecond) {
			t.Errorf("second run items=%+v, want %+v", r2.res.Items, wantSecond)
		}
		if len(acls.ips) != 1 {
			t.Errorf("CreateIpAddress called %d times across both runs, want 1", len(acls.ips))
		}
	})

	t.Run("nil friendly name falls back to IP", func(t *testing.T) {
		src := fakeSIPSource{ips: map[string][]twapi.ApiV2010SipIpAddress{"AL1": {
			{IpAddress: strp("204.77.3.60"), FriendlyName: nil, CidrPrefixLength: 32},
		}}}
		acls := &fakeSIPACLs{requireFriendlyName: true}
		r := newRun(src, &fakeSIPDomains{}, &fakeSIPCredLists{}, acls, Options{})
		if err := r.migrateIPAddresses("AL1", "sbc.nv", "ALnew"); err != nil {
			t.Fatalf("migrate: %v", err)
		}
		if r.res.Count(StatusCreated) != 1 || r.res.Count(StatusFailed) != 0 {
			t.Fatalf("items=%+v, want 1 created and 0 failed", r.res.Items)
		}
		if len(acls.ips) != 1 || acls.ips[0].FriendlyName != "204.77.3.60" || acls.ips[0].IpAddress != "204.77.3.60" {
			t.Errorf("CreateIpAddress params=%+v, want FriendlyName and IpAddress both 204.77.3.60", acls.ips)
		}
	})

	t.Run("non-empty friendly name is preserved", func(t *testing.T) {
		src := fakeSIPSource{ips: map[string][]twapi.ApiV2010SipIpAddress{"AL1": {
			{IpAddress: strp("94.75.246.200"), FriendlyName: strp("edge-host"), CidrPrefixLength: 32},
		}}}
		acls := &fakeSIPACLs{requireFriendlyName: true}
		r := newRun(src, &fakeSIPDomains{}, &fakeSIPCredLists{}, acls, Options{})
		if err := r.migrateIPAddresses("AL1", "sbc.eu", "ALnew"); err != nil {
			t.Fatalf("migrate: %v", err)
		}
		if r.res.Count(StatusCreated) != 1 || r.res.Count(StatusFailed) != 0 {
			t.Fatalf("items=%+v, want 1 created and 0 failed", r.res.Items)
		}
		if len(acls.ips) != 1 || acls.ips[0].FriendlyName != "edge-host" || acls.ips[0].IpAddress != "94.75.246.200" {
			t.Errorf("CreateIpAddress params=%+v, want FriendlyName edge-host", acls.ips)
		}
	})

	t.Run("zero prefix length omits CidrPrefixLength and still falls back", func(t *testing.T) {
		src := fakeSIPSource{ips: map[string][]twapi.ApiV2010SipIpAddress{"AL1": {
			{IpAddress: strp("203.0.113.9"), FriendlyName: strp(""), CidrPrefixLength: 0},
		}}}
		acls := &fakeSIPACLs{requireFriendlyName: true}
		r := newRun(src, &fakeSIPDomains{}, &fakeSIPCredLists{}, acls, Options{})
		if err := r.migrateIPAddresses("AL1", "Office", "ALnew"); err != nil {
			t.Fatalf("migrate: %v", err)
		}
		if r.res.Count(StatusCreated) != 1 || r.res.Count(StatusFailed) != 0 {
			t.Fatalf("items=%+v, want 1 created and 0 failed", r.res.Items)
		}
		if len(acls.ips) != 1 || acls.ips[0].CidrPrefixLength != nil {
			t.Fatalf("expected nil CidrPrefixLength, got %+v", acls.ips)
		}
		if acls.ips[0].FriendlyName != "203.0.113.9" || acls.ips[0].IpAddress != "203.0.113.9" {
			t.Errorf("CreateIpAddress params=%+v, want FriendlyName and IpAddress both 203.0.113.9", acls.ips[0])
		}
	})
}

// --- migrateDomains branch coverage ---

func TestMigrateDomains_TwilioListError(t *testing.T) {
	r := newRun(fakeSIPSource{domainErr: errors.New("boom")}, &fakeSIPDomains{}, &fakeSIPCredLists{}, &fakeSIPACLs{}, Options{})
	if err := r.migrateDomains(); err == nil || !strings.Contains(err.Error(), "list Twilio SIP domains") {
		t.Fatalf("got %v", err)
	}
}

func TestMigrateDomains_VoiceMLListError(t *testing.T) {
	r := newRun(fakeSIPSource{}, &fakeSIPDomains{listErr: errors.New("boom")}, &fakeSIPCredLists{}, &fakeSIPACLs{}, Options{})
	if err := r.migrateDomains(); err == nil || !strings.Contains(err.Error(), "list VoiceML SIP domains") {
		t.Fatalf("got %v", err)
	}
}

func TestMigrateDomains_EmptyName(t *testing.T) {
	src := fakeSIPSource{domains: []twapi.ApiV2010SipDomain{{Sid: strp("SD1")}}}
	r := newRun(src, &fakeSIPDomains{}, &fakeSIPCredLists{}, &fakeSIPACLs{}, Options{})
	if err := r.migrateDomains(); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if r.res.Count(StatusFailed) != 1 {
		t.Errorf("expected 1 failed item, got %+v", r.res.Items)
	}
}

func TestMigrateDomains_CreateError(t *testing.T) {
	src := fakeSIPSource{domains: []twapi.ApiV2010SipDomain{{Sid: strp("SD1"), DomainName: strp("acme.vml.voice.tel")}}}
	r := newRun(src, &fakeSIPDomains{createErr: errors.New("boom")}, &fakeSIPCredLists{}, &fakeSIPACLs{}, Options{})
	if err := r.migrateDomains(); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if r.res.Count(StatusFailed) != 1 {
		t.Errorf("expected 1 failed item, got %+v", r.res.Items)
	}
}

// --- migrateMappings (outer) branch coverage ---

func TestMigrateMappings_TwilioListError(t *testing.T) {
	r := newRun(fakeSIPSource{domainErr: errors.New("boom")}, &fakeSIPDomains{}, &fakeSIPCredLists{}, &fakeSIPACLs{}, Options{})
	if err := r.migrateMappings(); err == nil || !strings.Contains(err.Error(), "list Twilio SIP domains (mappings)") {
		t.Fatalf("got %v", err)
	}
}

func TestMigrateMappings_SkipsDomainWithoutNewSID(t *testing.T) {
	// A domain with no entry in domainBySID (never created/matched) must be
	// skipped without attempting any mapping calls.
	src := fakeSIPSource{domains: []twapi.ApiV2010SipDomain{{Sid: strp("SD1"), DomainName: strp("acme.vml.voice.tel")}}}
	domains := &fakeSIPDomains{listCredMapErr: errors.New("must not be called")}
	r := newRun(src, domains, &fakeSIPCredLists{}, &fakeSIPACLs{}, Options{})
	if err := r.migrateMappings(); err != nil {
		t.Fatalf("migrate: %v", err)
	}
}

// --- migrateCredListMappings branch coverage ---

func TestMigrateCredListMappings_TwilioListError(t *testing.T) {
	r := newRun(fakeSIPSource{credMapErr: errors.New("boom")}, &fakeSIPDomains{}, &fakeSIPCredLists{}, &fakeSIPACLs{}, Options{})
	if err := r.migrateCredListMappings("SD1", "acme.vml.voice.tel", "SDnew"); err == nil || !strings.Contains(err.Error(), "list Twilio credential-list mappings") {
		t.Fatalf("got %v", err)
	}
}

func TestMigrateCredListMappings_VoiceMLListError(t *testing.T) {
	r := newRun(fakeSIPSource{}, &fakeSIPDomains{listCredMapErr: errors.New("boom")}, &fakeSIPCredLists{}, &fakeSIPACLs{}, Options{})
	if err := r.migrateCredListMappings("SD1", "acme.vml.voice.tel", "SDnew"); err == nil || !strings.Contains(err.Error(), "list VoiceML credential-list mappings") {
		t.Fatalf("got %v", err)
	}
}

func TestMigrateCredListMappings_NotMigrated(t *testing.T) {
	src := fakeSIPSource{credMaps: map[string][]twapi.ApiV2010SipCredentialListMapping{"SD1": {{Sid: strp("CLold"), FriendlyName: strp("Phones")}}}}
	r := newRun(src, &fakeSIPDomains{}, &fakeSIPCredLists{}, &fakeSIPACLs{}, Options{})
	if err := r.migrateCredListMappings("SD1", "acme.vml.voice.tel", "SDnew"); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if r.res.Count(StatusFailed) != 1 {
		t.Errorf("expected 1 failed item, got %+v", r.res.Items)
	}
}

func TestMigrateCredListMappings_AlreadyMapped(t *testing.T) {
	src := fakeSIPSource{credMaps: map[string][]twapi.ApiV2010SipCredentialListMapping{"SD1": {{Sid: strp("CLold"), FriendlyName: strp("Phones")}}}}
	domains := &fakeSIPDomains{existingCredMap: []voiceml.SIPDomainMapping{{Sid: strp("CLnew")}}}
	r := newRun(src, domains, &fakeSIPCredLists{}, &fakeSIPACLs{}, Options{})
	r.credListSIDByOldSID["CLold"] = "CLnew"
	if err := r.migrateCredListMappings("SD1", "acme.vml.voice.tel", "SDnew"); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if r.res.Count(StatusSkipped) != 1 {
		t.Errorf("expected 1 skipped item, got %+v", r.res.Items)
	}
}

func TestMigrateCredListMappings_DryRunPlanned(t *testing.T) {
	src := fakeSIPSource{credMaps: map[string][]twapi.ApiV2010SipCredentialListMapping{"SD1": {{Sid: strp("CLold"), FriendlyName: strp("Phones")}}}}
	r := newRun(src, &fakeSIPDomains{}, &fakeSIPCredLists{}, &fakeSIPACLs{}, Options{DryRun: true})
	r.credListSIDByOldSID["CLold"] = "CLnew"
	if err := r.migrateCredListMappings("SD1", "acme.vml.voice.tel", "SDnew"); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if r.res.Count(StatusPlanned) != 1 {
		t.Errorf("expected 1 planned item, got %+v", r.res.Items)
	}
}

func TestMigrateCredListMappings_CreateError(t *testing.T) {
	src := fakeSIPSource{credMaps: map[string][]twapi.ApiV2010SipCredentialListMapping{"SD1": {{Sid: strp("CLold"), FriendlyName: strp("Phones")}}}}
	domains := &fakeSIPDomains{createCredMapErr: errors.New("boom")}
	r := newRun(src, domains, &fakeSIPCredLists{}, &fakeSIPACLs{}, Options{})
	r.credListSIDByOldSID["CLold"] = "CLnew"
	if err := r.migrateCredListMappings("SD1", "acme.vml.voice.tel", "SDnew"); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if r.res.Count(StatusFailed) != 1 {
		t.Errorf("expected 1 failed item, got %+v", r.res.Items)
	}
}

// --- migrateACLMappings branch coverage ---

func TestMigrateACLMappings_TwilioListError(t *testing.T) {
	r := newRun(fakeSIPSource{aclMapErr: errors.New("boom")}, &fakeSIPDomains{}, &fakeSIPCredLists{}, &fakeSIPACLs{}, Options{})
	if err := r.migrateACLMappings("SD1", "acme.vml.voice.tel", "SDnew"); err == nil || !strings.Contains(err.Error(), "list Twilio IP-ACL mappings") {
		t.Fatalf("got %v", err)
	}
}

func TestMigrateACLMappings_VoiceMLListError(t *testing.T) {
	r := newRun(fakeSIPSource{}, &fakeSIPDomains{listACLMapErr: errors.New("boom")}, &fakeSIPCredLists{}, &fakeSIPACLs{}, Options{})
	if err := r.migrateACLMappings("SD1", "acme.vml.voice.tel", "SDnew"); err == nil || !strings.Contains(err.Error(), "list VoiceML IP-ACL mappings") {
		t.Fatalf("got %v", err)
	}
}

func TestMigrateACLMappings_NotMigrated(t *testing.T) {
	src := fakeSIPSource{aclMaps: map[string][]twapi.ApiV2010SipIpAccessControlListMapping{"SD1": {{Sid: strp("ALold"), FriendlyName: strp("Office")}}}}
	r := newRun(src, &fakeSIPDomains{}, &fakeSIPCredLists{}, &fakeSIPACLs{}, Options{})
	if err := r.migrateACLMappings("SD1", "acme.vml.voice.tel", "SDnew"); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if r.res.Count(StatusFailed) != 1 {
		t.Errorf("expected 1 failed item, got %+v", r.res.Items)
	}
}

func TestMigrateACLMappings_AlreadyMapped(t *testing.T) {
	src := fakeSIPSource{aclMaps: map[string][]twapi.ApiV2010SipIpAccessControlListMapping{"SD1": {{Sid: strp("ALold"), FriendlyName: strp("Office")}}}}
	domains := &fakeSIPDomains{existingACLMap: []voiceml.SIPDomainMapping{{Sid: strp("ALnew")}}}
	r := newRun(src, domains, &fakeSIPCredLists{}, &fakeSIPACLs{}, Options{})
	r.aclSIDByOldSID["ALold"] = "ALnew"
	if err := r.migrateACLMappings("SD1", "acme.vml.voice.tel", "SDnew"); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if r.res.Count(StatusSkipped) != 1 {
		t.Errorf("expected 1 skipped item, got %+v", r.res.Items)
	}
}

func TestMigrateACLMappings_DryRunPlanned(t *testing.T) {
	src := fakeSIPSource{aclMaps: map[string][]twapi.ApiV2010SipIpAccessControlListMapping{"SD1": {{Sid: strp("ALold"), FriendlyName: strp("Office")}}}}
	r := newRun(src, &fakeSIPDomains{}, &fakeSIPCredLists{}, &fakeSIPACLs{}, Options{DryRun: true})
	r.aclSIDByOldSID["ALold"] = "ALnew"
	if err := r.migrateACLMappings("SD1", "acme.vml.voice.tel", "SDnew"); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if r.res.Count(StatusPlanned) != 1 {
		t.Errorf("expected 1 planned item, got %+v", r.res.Items)
	}
}

func TestMigrateACLMappings_CreateError(t *testing.T) {
	src := fakeSIPSource{aclMaps: map[string][]twapi.ApiV2010SipIpAccessControlListMapping{"SD1": {{Sid: strp("ALold"), FriendlyName: strp("Office")}}}}
	domains := &fakeSIPDomains{createACLMapErr: errors.New("boom")}
	r := newRun(src, domains, &fakeSIPCredLists{}, &fakeSIPACLs{}, Options{})
	r.aclSIDByOldSID["ALold"] = "ALnew"
	if err := r.migrateACLMappings("SD1", "acme.vml.voice.tel", "SDnew"); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if r.res.Count(StatusFailed) != 1 {
		t.Errorf("expected 1 failed item, got %+v", r.res.Items)
	}
}

// TestMigrateCredentialLists_PropagatesCredentialsError covers the branch in
// migrateCredentialLists where the newly created list's migrateCredentials
// call itself errors and that error propagates up.
func TestMigrateCredentialLists_PropagatesCredentialsError(t *testing.T) {
	src := fakeSIPSource{
		credLists: []twapi.ApiV2010SipCredentialList{{Sid: strp("CL1"), FriendlyName: strp("Phones")}},
		credErr:   errors.New("boom"),
	}
	r := newRun(src, &fakeSIPDomains{}, &fakeSIPCredLists{}, &fakeSIPACLs{}, Options{})
	if err := r.migrateCredentialLists(); err == nil || !strings.Contains(err.Error(), "list Twilio SIP credentials for Phones") {
		t.Fatalf("expected migrateCredentials error to propagate, got %v", err)
	}
}

// TestMigrateCredentials_DryRunPlanned covers migrateCredentials' own
// DryRun-planned branch directly, for a list that is on VoiceML.
func TestMigrateCredentials_DryRunPlanned(t *testing.T) {
	src := fakeSIPSource{creds: map[string][]twapi.ApiV2010SipCredential{"CL1": {{Username: strp("7501")}}}}
	r := newRun(src, &fakeSIPDomains{}, &fakeSIPCredLists{}, &fakeSIPACLs{}, Options{DryRun: true})
	if err := r.migrateCredentials("CL1", "Phones", "CLnew"); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if r.res.Count(StatusPlanned) != 1 {
		t.Errorf("expected 1 planned item, got %+v", r.res.Items)
	}
}

// TestMigrateAccessControlLists_PropagatesIPAddressesError mirrors
// TestMigrateCredentialLists_PropagatesCredentialsError for the IP-address
// migration branch.
func TestMigrateAccessControlLists_PropagatesIPAddressesError(t *testing.T) {
	src := fakeSIPSource{
		acls:  []twapi.ApiV2010SipIpAccessControlList{{Sid: strp("AL1"), FriendlyName: strp("Office")}},
		ipErr: errors.New("boom"),
	}
	r := newRun(src, &fakeSIPDomains{}, &fakeSIPCredLists{}, &fakeSIPACLs{}, Options{})
	if err := r.migrateAccessControlLists(); err == nil || !strings.Contains(err.Error(), "list Twilio SIP IP addresses for Office") {
		t.Fatalf("expected migrateIPAddresses error to propagate, got %v", err)
	}
}

// TestMigrateIPAddresses_DryRunPlanned covers migrateIPAddresses' own
// DryRun-planned branch directly, for the same reason as
// TestMigrateCredentials_DryRunPlanned.
func TestMigrateIPAddresses_DryRunPlanned(t *testing.T) {
	src := fakeSIPSource{ips: map[string][]twapi.ApiV2010SipIpAddress{"AL1": {{IpAddress: strp("203.0.113.4")}}}}
	r := newRun(src, &fakeSIPDomains{}, &fakeSIPCredLists{}, &fakeSIPACLs{}, Options{DryRun: true})
	if err := r.migrateIPAddresses("AL1", "Office", "ALnew"); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if r.res.Count(StatusPlanned) != 1 {
		t.Errorf("expected 1 planned item, got %+v", r.res.Items)
	}
}

// TestMigrateMappings_PropagatesACLMappingsError covers migrateMappings'
// return-err branch after a successful migrateCredListMappings call, which
// TestMigrateMappings_TwilioListError / the credMapErr-based propagation
// test do not reach (those fail before migrateACLMappings ever runs).
func TestMigrateMappings_PropagatesACLMappingsError(t *testing.T) {
	src := fakeSIPSource{
		domains:   []twapi.ApiV2010SipDomain{{Sid: strp("SD1"), DomainName: strp("acme.vml.voice.tel")}},
		aclMaps:   map[string][]twapi.ApiV2010SipIpAccessControlListMapping{"SD1": {{FriendlyName: strp("Office")}}},
		aclMapErr: errors.New("boom"),
	}
	r := newRun(src, &fakeSIPDomains{}, &fakeSIPCredLists{}, &fakeSIPACLs{}, Options{})
	r.domainBySID["acme.vml.voice.tel"] = "SDnew"
	if err := r.migrateMappings(); err == nil || !strings.Contains(err.Error(), "list Twilio IP-ACL mappings") {
		t.Fatalf("expected migrateACLMappings error to propagate, got %v", err)
	}
}

// --- migrateSIP top-level error propagation ---

func TestMigrateSIP_PropagatesCredentialListsError(t *testing.T) {
	src := fakeSIPSource{credListErr: errors.New("boom")}
	_, err := migrateSIP(context.Background(), src, &fakeSIPDomains{}, &fakeSIPCredLists{}, &fakeSIPACLs{}, &fakeSIPPager{}, fakePhoneSource{}, &fakePhoneDest{}, Options{})
	if err == nil {
		t.Fatal("expected error to propagate from migrateCredentialLists")
	}
}

func TestMigrateSIP_PropagatesAccessControlListsError(t *testing.T) {
	src := fakeSIPSource{aclErr: errors.New("boom")}
	_, err := migrateSIP(context.Background(), src, &fakeSIPDomains{}, &fakeSIPCredLists{}, &fakeSIPACLs{}, &fakeSIPPager{}, fakePhoneSource{}, &fakePhoneDest{}, Options{})
	if err == nil {
		t.Fatal("expected error to propagate from migrateAccessControlLists")
	}
}

func TestMigrateSIP_PropagatesDomainsError(t *testing.T) {
	src := fakeSIPSource{domainErr: errors.New("boom")}
	_, err := migrateSIP(context.Background(), src, &fakeSIPDomains{}, &fakeSIPCredLists{}, &fakeSIPACLs{}, &fakeSIPPager{}, fakePhoneSource{}, &fakePhoneDest{}, Options{})
	if err == nil {
		t.Fatal("expected error to propagate from migrateDomains")
	}
}

func TestMigrateSIP_PropagatesMappingsError(t *testing.T) {
	// migrateDomains succeeds (empty), migrateMappings' own ListSipDomain call
	// fails; since fakeSIPSource is stateless per-call this needs domains
	// non-empty so the first three phases succeed, then mappings' second
	// ListSipDomain call is the one instrumented to fail — but domainErr
	// applies to every call. Use credMapErr/aclMapErr instead to hit the
	// mapping sub-calls via a domain that does get created.
	src := fakeSIPSource{
		domains:    []twapi.ApiV2010SipDomain{{Sid: strp("SD1"), DomainName: strp("acme.vml.voice.tel")}},
		credMapErr: errors.New("boom"),
	}
	_, err := migrateSIP(context.Background(), src, &fakeSIPDomains{}, &fakeSIPCredLists{}, &fakeSIPACLs{}, &fakeSIPPager{}, fakePhoneSource{}, &fakePhoneDest{}, Options{})
	if err == nil {
		t.Fatal("expected error to propagate from migrateMappings")
	}
}

// TestMigrateSIP_DryRunWithExistingDomainPlansMappings covers the branch
// where a domain already exists on VoiceML (so it has a newDomainSID even in
// dry-run) and its credential-list/ACL mappings do not exist yet — the only
// path that reaches the DryRun-planned branch inside
// migrateCredListMappings/migrateACLMappings via the full migrateSIP flow.
func TestMigrateSIP_DryRunWithExistingDomainPlansMappings(t *testing.T) {
	src := fakeSIPSource{
		domains:   []twapi.ApiV2010SipDomain{{Sid: strp("SD1"), DomainName: strp("acme.vml.voice.tel")}},
		credLists: []twapi.ApiV2010SipCredentialList{{Sid: strp("CL1"), FriendlyName: strp("Phones")}},
		acls:      []twapi.ApiV2010SipIpAccessControlList{{Sid: strp("AL1"), FriendlyName: strp("Office")}},
		credMaps:  map[string][]twapi.ApiV2010SipCredentialListMapping{"SD1": {{Sid: strp("CL1"), FriendlyName: strp("Phones")}}},
		aclMaps:   map[string][]twapi.ApiV2010SipIpAccessControlListMapping{"SD1": {{Sid: strp("AL1"), FriendlyName: strp("Office")}}},
	}
	domains := &fakeSIPDomains{existing: []voiceml.SIPDomain{{Sid: strp("SDx"), DomainName: strp("acme.vml.voice.tel")}}}
	credLists := &fakeSIPCredLists{existing: []voiceml.SIPCredentialList{{Sid: strp("CLx"), FriendlyName: strp("Phones")}}}
	acls := &fakeSIPACLs{existing: []voiceml.SIPIpAccessControlList{{Sid: strp("ALx"), FriendlyName: strp("Office")}}}

	res, err := migrateSIP(context.Background(), src, domains, credLists, acls, &fakeSIPPager{}, fakePhoneSource{}, &fakePhoneDest{}, Options{DryRun: true})
	if err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if res.Count(StatusPlanned) == 0 {
		t.Errorf("expected planned mapping items, got %+v", res.Items)
	}
}

func TestMigrateDomains_TranslatesNameAndCopiesSettings(t *testing.T) {
	src := fakeSIPSource{domains: []twapi.ApiV2010SipDomain{{
		Sid:                       strp("SDold"),
		DomainName:                strp("acme.sip.ashburn.twilio.com"),
		FriendlyName:              strp("Acme"),
		VoiceUrl:                  strp("https://a.example/voice"),
		VoiceMethod:               strp("POST"),
		VoiceFallbackUrl:          strp("https://a.example/fb"),
		VoiceFallbackMethod:       strp("GET"),
		VoiceStatusCallbackUrl:    strp("https://a.example/status"),
		VoiceStatusCallbackMethod: strp("POST"),
		SipRegistration:           boolp(true),
		Secure:                    boolp(true),
		EmergencyCallingEnabled:   boolp(true),
		EmergencyCallerSid:        strp("PNold"),
	}}}
	domains := &fakeSIPDomains{}
	r := newRun(src, domains, &fakeSIPCredLists{}, &fakeSIPACLs{}, Options{})
	r.phoneSrc = fakePhoneSource{nums: []twapi.ApiV2010IncomingPhoneNumber{{Sid: strp("PNold"), PhoneNumber: strp("+12025550100")}}}
	r.phoneDst = &fakePhoneDest{existing: []voiceml.IncomingPhoneNumber{{Sid: strp("PNnew"), PhoneNumber: strp("+12025550100")}}}

	if err := r.migrateDomains(); err != nil {
		t.Fatalf("migrateDomains: %v", err)
	}
	if len(domains.createdDomains) != 1 {
		t.Fatalf("created=%+v", domains.createdDomains)
	}
	got := domains.createdDomains[0]
	if got.DomainName != "acme.vml.voice.tel" || deref(got.FriendlyName) != "Acme" ||
		deref(got.VoiceURL) != "https://a.example/voice" || deref(got.VoiceMethod) != "POST" ||
		deref(got.VoiceFallbackURL) != "https://a.example/fb" || deref(got.VoiceFallbackMethod) != "GET" ||
		deref(got.VoiceStatusCallbackURL) != "https://a.example/status" || deref(got.VoiceStatusCallbackMethod) != "POST" {
		t.Errorf("domain settings not copied: %+v", got)
	}
	if got.SipRegistration == nil || !*got.SipRegistration || got.Secure == nil || !*got.Secure ||
		got.EmergencyCallingEnabled == nil || !*got.EmergencyCallingEnabled {
		t.Errorf("boolean settings not copied: %+v", got)
	}
	if deref(got.EmergencyCallerSid) != "PNnew" {
		t.Errorf("EmergencyCallerSid=%q want PNnew", deref(got.EmergencyCallerSid))
	}
	if got.ByocTrunkSid != nil {
		t.Errorf("ByocTrunkSid should be left to #15, got %v", *got.ByocTrunkSid)
	}
	item := r.res.Items[0]
	if item.Status != StatusCreated || !strings.Contains(item.ID, "acme.sip.ashburn.twilio.com") || !strings.Contains(item.ID, "acme.vml.voice.tel") {
		t.Errorf("item=%+v", item)
	}
}

func TestMigrateDomains_ExistsCheckUsesTranslatedName(t *testing.T) {
	src := fakeSIPSource{domains: []twapi.ApiV2010SipDomain{{Sid: strp("SDold"), DomainName: strp("acme.sip.twilio.com")}}}
	domains := &fakeSIPDomains{existing: []voiceml.SIPDomain{{Sid: strp("SDnew"), DomainName: strp("acme.vml.voice.tel")}}}
	r := newRun(src, domains, &fakeSIPCredLists{}, &fakeSIPACLs{}, Options{})
	if err := r.migrateDomains(); err != nil {
		t.Fatalf("migrateDomains: %v", err)
	}
	if len(domains.created) != 0 || r.res.Count(StatusSkipped) != 1 {
		t.Errorf("created=%+v result=%+v", domains.created, *r.res)
	}
	if r.domainBySID["acme.vml.voice.tel"] != "SDnew" {
		t.Errorf("domain map=%+v", r.domainBySID)
	}
}

func TestMigrateDomains_EmergencyCallerFallbacks(t *testing.T) {
	domain := twapi.ApiV2010SipDomain{Sid: strp("SDold"), DomainName: strp("acme.sip.twilio.com"), EmergencyCallerSid: strp("PNmissing")}
	t.Run("unresolved left unset", func(t *testing.T) {
		domains := &fakeSIPDomains{}
		r := newRun(fakeSIPSource{domains: []twapi.ApiV2010SipDomain{domain}}, domains, &fakeSIPCredLists{}, &fakeSIPACLs{}, Options{})
		if err := r.migrateDomains(); err != nil {
			t.Fatalf("migrateDomains: %v", err)
		}
		if domains.createdDomains[0].EmergencyCallerSid != nil {
			t.Errorf("unresolved emergency caller was sent: %v", *domains.createdDomains[0].EmergencyCallerSid)
		}
		if !strings.Contains(r.res.Items[0].Detail, "left unset") {
			t.Errorf("detail=%q", r.res.Items[0].Detail)
		}
	})
	t.Run("twilio phone list error", func(t *testing.T) {
		r := newRun(fakeSIPSource{domains: []twapi.ApiV2010SipDomain{domain}}, &fakeSIPDomains{}, &fakeSIPCredLists{}, &fakeSIPACLs{}, Options{})
		r.phoneSrc = fakePhoneSource{err: errors.New("boom")}
		if err := r.migrateDomains(); err == nil {
			t.Error("expected Twilio phone list error")
		}
	})
	t.Run("voiceML phone list error", func(t *testing.T) {
		r := newRun(fakeSIPSource{domains: []twapi.ApiV2010SipDomain{domain}}, &fakeSIPDomains{}, &fakeSIPCredLists{}, &fakeSIPACLs{}, Options{})
		r.phoneDst = &fakePhoneDest{listErr: errors.New("boom")}
		if err := r.migrateDomains(); err == nil {
			t.Error("expected VoiceML phone list error")
		}
	})
}

func TestMigrateCredListMappings_ReadsAuthCallsAndDeDuplicates(t *testing.T) {
	src := fakeSIPSource{
		credMaps: map[string][]twapi.ApiV2010SipCredentialListMapping{"SD1": {{Sid: strp("CLold1"), FriendlyName: strp("Phones")}}},
		authCredMaps: map[string][]twapi.ApiV2010SipAuthCallsCredentialListMapping{"SD1": {
			{Sid: strp("CLold1"), FriendlyName: strp("Phones")},
			{Sid: strp("CLold2"), FriendlyName: strp("Teammates")},
		}},
	}
	domains := &fakeSIPDomains{}
	r := newRun(src, domains, &fakeSIPCredLists{}, &fakeSIPACLs{}, Options{})
	r.credListSIDByOldSID["CLold1"] = "CL1"
	r.credListSIDByOldSID["CLold2"] = "CL2"

	if err := r.migrateCredListMappings("SD1", "acme.vml.voice.tel", "SDnew"); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if len(domains.credMaps) != 2 || domains.credMaps[0] != "CL1" || domains.credMaps[1] != "CL2" {
		t.Errorf("cred maps=%+v want [CL1 CL2]", domains.credMaps)
	}
}

func TestMigrateACLMappings_ReadsAuthCallsAndDeDuplicates(t *testing.T) {
	src := fakeSIPSource{
		aclMaps: map[string][]twapi.ApiV2010SipIpAccessControlListMapping{"SD1": {{Sid: strp("ALold1"), FriendlyName: strp("Office")}}},
		authACLMaps: map[string][]twapi.ApiV2010SipAuthCallsIpAccessControlListMapping{"SD1": {
			{Sid: strp("ALold1"), FriendlyName: strp("Office")},
			{Sid: strp("ALold2"), FriendlyName: strp("Support")},
		}},
	}
	domains := &fakeSIPDomains{}
	r := newRun(src, domains, &fakeSIPCredLists{}, &fakeSIPACLs{}, Options{})
	r.aclSIDByOldSID["ALold1"] = "AL1"
	r.aclSIDByOldSID["ALold2"] = "AL2"

	if err := r.migrateACLMappings("SD1", "acme.vml.voice.tel", "SDnew"); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if len(domains.aclMaps) != 2 || domains.aclMaps[0] != "AL1" || domains.aclMaps[1] != "AL2" {
		t.Errorf("acl maps=%+v want [AL1 AL2]", domains.aclMaps)
	}
}

func TestMigrateMappings_AuthListErrors(t *testing.T) {
	boom := errors.New("boom")
	t.Run("auth calls credential list", func(t *testing.T) {
		src := fakeSIPSource{authCredMapErr: boom}
		r := newRun(src, &fakeSIPDomains{}, &fakeSIPCredLists{}, &fakeSIPACLs{}, Options{})
		if err := r.migrateCredListMappings("SD1", "acme", "SDnew"); !errors.Is(err, boom) {
			t.Errorf("err=%v", err)
		}
	})
	t.Run("auth calls ip acl", func(t *testing.T) {
		src := fakeSIPSource{authACLMapErr: boom}
		r := newRun(src, &fakeSIPDomains{}, &fakeSIPCredLists{}, &fakeSIPACLs{}, Options{})
		if err := r.migrateACLMappings("SD1", "acme", "SDnew"); !errors.Is(err, boom) {
			t.Errorf("err=%v", err)
		}
	})
	t.Run("auth registrations", func(t *testing.T) {
		src := fakeSIPSource{regMapErr: boom}
		r := newRun(src, &fakeSIPDomains{}, &fakeSIPCredLists{}, &fakeSIPACLs{}, Options{})
		if err := r.migrateRegistrationsMappings("SD1", "acme", "SDnew"); !errors.Is(err, boom) {
			t.Errorf("err=%v", err)
		}
	})
}

func TestMigrateRegistrationsMappings(t *testing.T) {
	regSource := func(sid, name string) fakeSIPSource {
		return fakeSIPSource{regMaps: map[string][]twapi.ApiV2010SipAuthRegistrationsCredentialListMapping{"SD1": {{Sid: strp(sid), FriendlyName: strp(name)}}}}
	}
	t.Run("created", func(t *testing.T) {
		domains := &fakeSIPDomains{}
		r := newRun(regSource("CLold", "Phones"), domains, &fakeSIPCredLists{}, &fakeSIPACLs{}, Options{})
		r.credListSIDByOldSID["CLold"] = "CL1"
		if err := r.migrateRegistrationsMappings("SD1", "acme.vml.voice.tel", "SDnew"); err != nil {
			t.Fatalf("migrate: %v", err)
		}
		if len(domains.regMaps) != 1 || domains.regMaps[0] != "CL1" || r.res.Count(StatusCreated) != 1 {
			t.Errorf("reg maps=%+v result=%+v", domains.regMaps, *r.res)
		}
	})
	t.Run("already registered", func(t *testing.T) {
		domains := &fakeSIPDomains{existingRegMap: []voiceml.SIPAuthDomainMapping{{Sid: strp("CL1")}}}
		r := newRun(regSource("CLold", "Phones"), domains, &fakeSIPCredLists{}, &fakeSIPACLs{}, Options{})
		r.credListSIDByOldSID["CLold"] = "CL1"
		if err := r.migrateRegistrationsMappings("SD1", "acme.vml.voice.tel", "SDnew"); err != nil {
			t.Fatalf("migrate: %v", err)
		}
		if len(domains.regMaps) != 0 || r.res.Count(StatusSkipped) != 1 {
			t.Errorf("reg maps=%+v result=%+v", domains.regMaps, *r.res)
		}
	})
	t.Run("missing credential list", func(t *testing.T) {
		r := newRun(regSource("CLmissing", "Phones"), &fakeSIPDomains{}, &fakeSIPCredLists{}, &fakeSIPACLs{}, Options{})
		if err := r.migrateRegistrationsMappings("SD1", "acme.vml.voice.tel", "SDnew"); err != nil {
			t.Fatalf("migrate: %v", err)
		}
		if r.res.Count(StatusFailed) != 1 || !strings.Contains(r.res.Items[0].Detail, "CLmissing") || !strings.Contains(r.res.Items[0].Detail, "Phones") {
			t.Errorf("result=%+v", *r.res)
		}
	})
	t.Run("dry run", func(t *testing.T) {
		domains := &fakeSIPDomains{}
		r := newRun(regSource("CLold", "Phones"), domains, &fakeSIPCredLists{}, &fakeSIPACLs{}, Options{DryRun: true})
		r.credListSIDByOldSID["CLold"] = "CL1"
		if err := r.migrateRegistrationsMappings("SD1", "acme.vml.voice.tel", "SDnew"); err != nil {
			t.Fatalf("migrate: %v", err)
		}
		if len(domains.regMaps) != 0 || r.res.Count(StatusPlanned) != 1 {
			t.Errorf("reg maps=%+v result=%+v", domains.regMaps, *r.res)
		}
	})
	t.Run("create error", func(t *testing.T) {
		domains := &fakeSIPDomains{createRegMapErr: errors.New("boom")}
		r := newRun(regSource("CLold", "Phones"), domains, &fakeSIPCredLists{}, &fakeSIPACLs{}, Options{})
		r.credListSIDByOldSID["CLold"] = "CL1"
		if err := r.migrateRegistrationsMappings("SD1", "acme.vml.voice.tel", "SDnew"); err != nil {
			t.Fatalf("migrate: %v", err)
		}
		if r.res.Count(StatusFailed) != 1 || r.res.Items[0].Detail != "boom" {
			t.Errorf("result=%+v", *r.res)
		}
	})
	t.Run("already associated 21231", func(t *testing.T) {
		domains := &fakeSIPDomains{createRegMapErr: &voiceml.APIError{StatusCode: http.StatusBadRequest, Code: 21231, Message: "already associated"}}
		r := newRun(regSource("CLold", "Phones"), domains, &fakeSIPCredLists{}, &fakeSIPACLs{}, Options{})
		r.credListSIDByOldSID["CLold"] = "CL1"
		if err := r.migrateRegistrationsMappings("SD1", "acme.vml.voice.tel", "SDnew"); err != nil {
			t.Fatalf("migrate: %v", err)
		}
		if r.res.Count(StatusSkipped) != 1 || !strings.Contains(r.res.Items[0].Detail, "21231") {
			t.Errorf("result=%+v", *r.res)
		}
	})
	t.Run("destination list error", func(t *testing.T) {
		r := newRun(regSource("CLold", "Phones"), &fakeSIPDomains{listRegMapErr: errors.New("boom")}, &fakeSIPCredLists{}, &fakeSIPACLs{}, Options{})
		if err := r.migrateRegistrationsMappings("SD1", "acme.vml.voice.tel", "SDnew"); err == nil {
			t.Error("expected destination list error")
		}
	})
}

func TestMigrateMappings_AlreadyAssociatedIsSkip(t *testing.T) {
	conflict := &voiceml.APIError{StatusCode: http.StatusBadRequest, Code: 21231, Message: "already associated"}
	t.Run("credential list", func(t *testing.T) {
		domains := &fakeSIPDomains{createCredMapErr: conflict}
		src := fakeSIPSource{credMaps: map[string][]twapi.ApiV2010SipCredentialListMapping{"SD1": {{Sid: strp("CLold"), FriendlyName: strp("Phones")}}}}
		r := newRun(src, domains, &fakeSIPCredLists{}, &fakeSIPACLs{}, Options{})
		r.credListSIDByOldSID["CLold"] = "CL1"
		if err := r.migrateCredListMappings("SD1", "acme", "SDnew"); err != nil {
			t.Fatalf("migrate: %v", err)
		}
		if r.res.Count(StatusSkipped) != 1 || !strings.Contains(r.res.Items[0].Detail, "21231") {
			t.Errorf("result=%+v", *r.res)
		}
	})
	t.Run("ip acl", func(t *testing.T) {
		domains := &fakeSIPDomains{createACLMapErr: conflict}
		src := fakeSIPSource{aclMaps: map[string][]twapi.ApiV2010SipIpAccessControlListMapping{"SD1": {{Sid: strp("ALold"), FriendlyName: strp("Office")}}}}
		r := newRun(src, domains, &fakeSIPCredLists{}, &fakeSIPACLs{}, Options{})
		r.aclSIDByOldSID["ALold"] = "AL1"
		if err := r.migrateACLMappings("SD1", "acme", "SDnew"); err != nil {
			t.Fatalf("migrate: %v", err)
		}
		if r.res.Count(StatusSkipped) != 1 || !strings.Contains(r.res.Items[0].Detail, "21231") {
			t.Errorf("result=%+v", *r.res)
		}
	})
}

func TestCollectSIPPagedMappings(t *testing.T) {
	t.Run("credential list mappings", func(t *testing.T) {
		domains := &fakeSIPDomains{existingCredMap: []voiceml.SIPDomainMapping{{Sid: strp("CL1")}}, credMapNext: strp("next")}
		pager := &fakeSIPPager{credNext: map[string]*voiceml.SIPCredentialListMappingList{
			"next": {CredentialListMappings: []voiceml.SIPDomainMapping{{Sid: strp("CL2")}}},
		}}
		got, err := collectSIPCredMappings(context.Background(), domains, pager, "SD1")
		if err != nil || len(got) != 2 || deref(got[1].Sid) != "CL2" {
			t.Errorf("got=%+v err=%v", got, err)
		}
	})
	t.Run("acl mappings", func(t *testing.T) {
		domains := &fakeSIPDomains{existingACLMap: []voiceml.SIPDomainMapping{{Sid: strp("AL1")}}, aclMapNext: strp("next")}
		pager := &fakeSIPPager{aclNext: map[string]*voiceml.SIPIpAccessControlListMappingList{
			"next": {IpAccessControlListMappings: []voiceml.SIPDomainMapping{{Sid: strp("AL2")}}},
		}}
		got, err := collectSIPACLMappings(context.Background(), domains, pager, "SD1")
		if err != nil || len(got) != 2 || deref(got[1].Sid) != "AL2" {
			t.Errorf("got=%+v err=%v", got, err)
		}
	})
	t.Run("registration mappings", func(t *testing.T) {
		domains := &fakeSIPDomains{existingRegMap: []voiceml.SIPAuthDomainMapping{{Sid: strp("CL1")}}, regMapNext: strp("next")}
		pager := &fakeSIPPager{regNext: map[string]*voiceml.SIPAuthDomainMappingList{
			"next": {Contents: []voiceml.SIPAuthDomainMapping{{Sid: strp("CL2")}}},
		}}
		got, err := collectSIPRegistrationMappings(context.Background(), domains, pager, "SD1")
		if err != nil || len(got) != 2 || deref(got[1].Sid) != "CL2" {
			t.Errorf("got=%+v err=%v", got, err)
		}
	})
	t.Run("pager errors", func(t *testing.T) {
		domains := &fakeSIPDomains{credMapNext: strp("next"), aclMapNext: strp("next"), regMapNext: strp("next")}
		pager := &fakeSIPPager{err: errors.New("page down")}
		if _, err := collectSIPCredMappings(context.Background(), domains, pager, "SD1"); err == nil {
			t.Error("expected credential mapping pager error")
		}
		if _, err := collectSIPACLMappings(context.Background(), domains, pager, "SD1"); err == nil {
			t.Error("expected ACL mapping pager error")
		}
		if _, err := collectSIPRegistrationMappings(context.Background(), domains, pager, "SD1"); err == nil {
			t.Error("expected registration mapping pager error")
		}
	})
}

func newSIPTestClient(t *testing.T, rt http.RoundTripper) *voiceml.Client {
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
	return client
}

func TestSIPIterateHelpers_ReadEveryPage(t *testing.T) {
	const base = "/2010-04-01/Accounts/AC00000000000000000000000000abcd"
	rt := appRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		page2 := req.URL.Query().Get("PageToken") == "p2"
		next := ""
		if !page2 {
			next = `"next_page_uri":"https://voiceml.test` + req.URL.Path + `?PageToken=p2",`
		}
		switch req.URL.Path {
		case base + "/SIP/Domains.json":
			if page2 {
				return appJSONResponse(req, http.StatusOK, `{"domains":[{"sid":"SD2","domain_name":"two.vml.voice.tel"}]}`), nil
			}
			return appJSONResponse(req, http.StatusOK, `{`+next+`"domains":[{"sid":"SD1","domain_name":"one.vml.voice.tel"}]}`), nil
		case base + "/SIP/CredentialLists.json":
			if page2 {
				return appJSONResponse(req, http.StatusOK, `{"credential_lists":[{"sid":"CL2"}]}`), nil
			}
			return appJSONResponse(req, http.StatusOK, `{`+next+`"credential_lists":[{"sid":"CL1"}]}`), nil
		case base + "/SIP/CredentialLists/CL1/Credentials.json":
			if page2 {
				return appJSONResponse(req, http.StatusOK, `{"credentials":[{"sid":"CR2"}]}`), nil
			}
			return appJSONResponse(req, http.StatusOK, `{`+next+`"credentials":[{"sid":"CR1"}]}`), nil
		case base + "/SIP/IpAccessControlLists.json":
			if page2 {
				return appJSONResponse(req, http.StatusOK, `{"ip_access_control_lists":[{"sid":"AL2"}]}`), nil
			}
			return appJSONResponse(req, http.StatusOK, `{`+next+`"ip_access_control_lists":[{"sid":"AL1"}]}`), nil
		case base + "/SIP/IpAccessControlLists/AL1/IpAddresses.json":
			if page2 {
				return appJSONResponse(req, http.StatusOK, `{"ip_addresses":[{"sid":"IP2"}]}`), nil
			}
			return appJSONResponse(req, http.StatusOK, `{`+next+`"ip_addresses":[{"sid":"IP1"}]}`), nil
		default:
			return nil, errors.New("unexpected path " + req.URL.Path)
		}
	})
	client := newSIPTestClient(t, rt)

	domains, err := allSIPDomains(context.Background(), client.SIP.Domains, voiceml.ListSIPParams{})
	if err != nil || len(domains) != 2 {
		t.Errorf("domains=%+v err=%v", domains, err)
	}
	credLists, err := allSIPCredentialLists(context.Background(), client.SIP.CredentialLists, voiceml.ListSIPParams{})
	if err != nil || len(credLists) != 2 {
		t.Errorf("credLists=%+v err=%v", credLists, err)
	}
	creds, err := allSIPCredentials(context.Background(), client.SIP.CredentialLists, "CL1", voiceml.ListPageParams{})
	if err != nil || len(creds) != 2 {
		t.Errorf("creds=%+v err=%v", creds, err)
	}
	acls, err := allSIPACLs(context.Background(), client.SIP.IpAccessControlLists, voiceml.ListSIPParams{})
	if err != nil || len(acls) != 2 {
		t.Errorf("acls=%+v err=%v", acls, err)
	}
	ips, err := allSIPIPAddresses(context.Background(), client.SIP.IpAccessControlLists, "AL1", voiceml.ListSIPParams{})
	if err != nil || len(ips) != 2 {
		t.Errorf("ips=%+v err=%v", ips, err)
	}
}

func TestSIPIterateHelpers_Error(t *testing.T) {
	rt := appRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		return appJSONResponse(req, http.StatusInternalServerError, `{"code":20004,"message":"boom","status":500}`), nil
	})
	client := newSIPTestClient(t, rt)
	if _, err := allSIPDomains(context.Background(), client.SIP.Domains, voiceml.ListSIPParams{}); err == nil {
		t.Error("expected Iterate error")
	}
}

func TestMigrateMappings_PropagatesRegistrationsError(t *testing.T) {
	src := fakeSIPSource{
		domains:   []twapi.ApiV2010SipDomain{{Sid: strp("SD1"), DomainName: strp("acme.sip.twilio.com")}},
		regMapErr: errors.New("registrations down"),
	}
	r := newRun(src, &fakeSIPDomains{}, &fakeSIPCredLists{}, &fakeSIPACLs{}, Options{})
	r.domainBySID["acme.vml.voice.tel"] = "SDnew"
	if err := r.migrateMappings(); err == nil {
		t.Error("expected registrations mapping error")
	}
}

func TestMigrateSIP_DuplicateCredListNamesBridgeBySourceSID(t *testing.T) {
	baseSource := func() fakeSIPSource {
		return fakeSIPSource{
			credLists: []twapi.ApiV2010SipCredentialList{
				{Sid: strp("CLold1"), FriendlyName: strp("Phones")},
				{Sid: strp("CLold2"), FriendlyName: strp("Phones")},
			},
			creds: map[string][]twapi.ApiV2010SipCredential{
				"CLold1": {{Username: strp("u1")}},
				"CLold2": {{Username: strp("u2")}},
			},
			domains:  []twapi.ApiV2010SipDomain{{Sid: strp("SDold"), DomainName: strp("acme.vml.voice.tel")}},
			credMaps: map[string][]twapi.ApiV2010SipCredentialListMapping{"SDold": {{Sid: strp("CLold1"), FriendlyName: strp("Phones")}, {Sid: strp("CLold2"), FriendlyName: strp("Phones")}}},
		}
	}

	t.Run("both created on VoiceML", func(t *testing.T) {
		domains, credLists, acls := &fakeSIPDomains{}, &fakeSIPCredLists{}, &fakeSIPACLs{}
		res, err := migrateSIP(context.Background(), baseSource(), domains, credLists, acls, &fakeSIPPager{}, fakePhoneSource{}, &fakePhoneDest{}, Options{})
		if err != nil {
			t.Fatalf("migrateSIP: %v", err)
		}
		if len(credLists.created) != 2 {
			t.Fatalf("expected 2 credential lists created, got %+v", credLists.created)
		}
		if len(domains.credMaps) != 2 || domains.credMaps[0] != "CLnew1" || domains.credMaps[1] != "CLnew2" {
			t.Errorf("mappings collapsed or mis-pointed: %+v", domains.credMaps)
		}
		if len(credLists.credentialListID) != 2 || credLists.credentialListID[0] != "CLnew1" || credLists.credentialListID[1] != "CLnew2" {
			t.Errorf("credentials not placed into matching lists: %+v", credLists.credentialListID)
		}
		if res.Count(StatusFailed) != 0 {
			t.Errorf("unexpected failures: %+v", res.Items)
		}
	})

	t.Run("both pre-existing on VoiceML pair one-to-one", func(t *testing.T) {
		domains := &fakeSIPDomains{}
		credLists := &fakeSIPCredLists{existing: []voiceml.SIPCredentialList{
			{Sid: strp("CLvmA"), FriendlyName: strp("Phones")},
			{Sid: strp("CLvmB"), FriendlyName: strp("Phones")},
		}}
		_, err := migrateSIP(context.Background(), baseSource(), domains, credLists, &fakeSIPACLs{}, &fakeSIPPager{}, fakePhoneSource{}, &fakePhoneDest{}, Options{})
		if err != nil {
			t.Fatalf("migrateSIP: %v", err)
		}
		if len(credLists.created) != 0 {
			t.Errorf("should not create duplicate-named lists when two already exist: %+v", credLists.created)
		}
		if len(domains.credMaps) != 2 || domains.credMaps[0] != "CLvmA" || domains.credMaps[1] != "CLvmB" {
			t.Errorf("pre-existing duplicate-named lists not paired 1-to-1: %+v", domains.credMaps)
		}
		if len(credLists.credentialListID) != 2 || credLists.credentialListID[0] != "CLvmA" || credLists.credentialListID[1] != "CLvmB" {
			t.Errorf("credentials not routed to paired pre-existing lists: %+v", credLists.credentialListID)
		}
	})

	t.Run("one pre-existing one new and mapping order independent of name", func(t *testing.T) {
		src := baseSource()
		src.domains = append(src.domains, twapi.ApiV2010SipDomain{Sid: strp("SDold2"), DomainName: strp("two.vml.voice.tel")})
		// Refer to CLold2 before CLold1 on domain one, and only CLold2 on domain two.
		src.credMaps["SDold"] = []twapi.ApiV2010SipCredentialListMapping{
			{Sid: strp("CLold2"), FriendlyName: strp("Phones")},
			{Sid: strp("CLold1"), FriendlyName: strp("Phones")},
		}
		src.credMaps["SDold2"] = []twapi.ApiV2010SipCredentialListMapping{
			{Sid: strp("CLold2"), FriendlyName: strp("Phones")},
		}
		domains := &fakeSIPDomains{}
		credLists := &fakeSIPCredLists{existing: []voiceml.SIPCredentialList{{Sid: strp("CLvmA"), FriendlyName: strp("Phones")}}}
		_, err := migrateSIP(context.Background(), src, domains, credLists, &fakeSIPACLs{}, &fakeSIPPager{}, fakePhoneSource{}, &fakePhoneDest{}, Options{})
		if err != nil {
			t.Fatalf("migrateSIP: %v", err)
		}
		if len(credLists.created) != 1 {
			t.Fatalf("expected only one new list created, got %+v", credLists.created)
		}
		want := []string{"CLnew1", "CLvmA", "CLnew1"}
		if fmt.Sprint(domains.credMaps) != fmt.Sprint(want) {
			t.Errorf("cred maps=%v want %v", domains.credMaps, want)
		}
	})

	t.Run("pre-existing VoiceML queue exhausted falls back to create", func(t *testing.T) {
		// Three same-named Twilio lists against one pre-existing VoiceML list:
		// first consumes the pre-existing list, next two create new lists.
		src := baseSource()
		src.credLists = append(src.credLists, twapi.ApiV2010SipCredentialList{Sid: strp("CLold3"), FriendlyName: strp("Phones")})
		src.creds["CLold3"] = []twapi.ApiV2010SipCredential{{Username: strp("u3")}}
		src.credMaps["SDold"] = append(src.credMaps["SDold"], twapi.ApiV2010SipCredentialListMapping{Sid: strp("CLold3"), FriendlyName: strp("Phones")})
		domains := &fakeSIPDomains{}
		credLists := &fakeSIPCredLists{existing: []voiceml.SIPCredentialList{{Sid: strp("CLvmA"), FriendlyName: strp("Phones")}}}
		_, err := migrateSIP(context.Background(), src, domains, credLists, &fakeSIPACLs{}, &fakeSIPPager{}, fakePhoneSource{}, &fakePhoneDest{}, Options{})
		if err != nil {
			t.Fatalf("migrateSIP: %v", err)
		}
		if len(credLists.created) != 2 || credLists.created[0] != "Phones" || credLists.created[1] != "Phones" {
			t.Fatalf("expected 2 new lists created, got %+v", credLists.created)
		}
		wantIDs := []string{"CLvmA", "CLnew1", "CLnew2"}
		if fmt.Sprint(credLists.credentialListID) != fmt.Sprint(wantIDs) {
			t.Errorf("credential target lists=%v want %v", credLists.credentialListID, wantIDs)
		}
		if fmt.Sprint(domains.credMaps) != fmt.Sprint(wantIDs) {
			t.Errorf("mapped lists=%v want %v", domains.credMaps, wantIDs)
		}
	})
}

func TestMigrateSIP_DuplicateACLNamesBridgeBySourceSID(t *testing.T) {
	baseSource := func() fakeSIPSource {
		return fakeSIPSource{
			acls: []twapi.ApiV2010SipIpAccessControlList{
				{Sid: strp("ALold1"), FriendlyName: strp("Office")},
				{Sid: strp("ALold2"), FriendlyName: strp("Office")},
			},
			ips: map[string][]twapi.ApiV2010SipIpAddress{
				"ALold1": {{IpAddress: strp("203.0.113.1")}},
				"ALold2": {{IpAddress: strp("203.0.113.2")}},
			},
			domains: []twapi.ApiV2010SipDomain{{Sid: strp("SDold"), DomainName: strp("acme.vml.voice.tel")}},
			aclMaps: map[string][]twapi.ApiV2010SipIpAccessControlListMapping{"SDold": {
				{Sid: strp("ALold1"), FriendlyName: strp("Office")},
				{Sid: strp("ALold2"), FriendlyName: strp("Office")},
			}},
		}
	}

	t.Run("both created on VoiceML", func(t *testing.T) {
		domains, credLists, acls := &fakeSIPDomains{}, &fakeSIPCredLists{}, &fakeSIPACLs{}
		res, err := migrateSIP(context.Background(), baseSource(), domains, credLists, acls, &fakeSIPPager{}, fakePhoneSource{}, &fakePhoneDest{}, Options{})
		if err != nil {
			t.Fatalf("migrateSIP: %v", err)
		}
		if len(acls.created) != 2 {
			t.Fatalf("expected 2 ACLs created, got %+v", acls.created)
		}
		if len(domains.aclMaps) != 2 || domains.aclMaps[0] != "ALnew1" || domains.aclMaps[1] != "ALnew2" {
			t.Errorf("ACL mappings collapsed or mis-pointed: %+v", domains.aclMaps)
		}
		if len(acls.ipListID) != 2 || acls.ipListID[0] != "ALnew1" || acls.ipListID[1] != "ALnew2" {
			t.Errorf("IPs not placed into matching ACLs: %+v", acls.ipListID)
		}
		if res.Count(StatusFailed) != 0 {
			t.Errorf("unexpected failures: %+v", res.Items)
		}
	})

	t.Run("both pre-existing on VoiceML pair one-to-one", func(t *testing.T) {
		domains := &fakeSIPDomains{}
		acls := &fakeSIPACLs{existing: []voiceml.SIPIpAccessControlList{
			{Sid: strp("ALvmA"), FriendlyName: strp("Office")},
			{Sid: strp("ALvmB"), FriendlyName: strp("Office")},
		}}
		_, err := migrateSIP(context.Background(), baseSource(), domains, &fakeSIPCredLists{}, acls, &fakeSIPPager{}, fakePhoneSource{}, &fakePhoneDest{}, Options{})
		if err != nil {
			t.Fatalf("migrateSIP: %v", err)
		}
		if len(acls.created) != 0 {
			t.Errorf("should not create duplicate-named ACLs when two already exist: %+v", acls.created)
		}
		if len(domains.aclMaps) != 2 || domains.aclMaps[0] != "ALvmA" || domains.aclMaps[1] != "ALvmB" {
			t.Errorf("pre-existing duplicate-named ACLs not paired 1-to-1: %+v", domains.aclMaps)
		}
		if len(acls.ipListID) != 2 || acls.ipListID[0] != "ALvmA" || acls.ipListID[1] != "ALvmB" {
			t.Errorf("IPs not routed to paired pre-existing ACLs: %+v", acls.ipListID)
		}
	})

	t.Run("one pre-existing one new and mapping order independent of name", func(t *testing.T) {
		src := baseSource()
		// Reference ALold2 before ALold1 on the domain.
		src.aclMaps["SDold"] = []twapi.ApiV2010SipIpAccessControlListMapping{
			{Sid: strp("ALold2"), FriendlyName: strp("Office")},
			{Sid: strp("ALold1"), FriendlyName: strp("Office")},
		}
		domains := &fakeSIPDomains{}
		acls := &fakeSIPACLs{existing: []voiceml.SIPIpAccessControlList{{Sid: strp("ALvmA"), FriendlyName: strp("Office")}}}
		_, err := migrateSIP(context.Background(), src, domains, &fakeSIPCredLists{}, acls, &fakeSIPPager{}, fakePhoneSource{}, &fakePhoneDest{}, Options{})
		if err != nil {
			t.Fatalf("migrateSIP: %v", err)
		}
		if len(acls.created) != 1 {
			t.Fatalf("expected only one new ACL created, got %+v", acls.created)
		}
		want := []string{"ALnew1", "ALvmA"}
		if fmt.Sprint(domains.aclMaps) != fmt.Sprint(want) {
			t.Errorf("acl maps=%v want %v", domains.aclMaps, want)
		}
	})
}

func TestMigrateRegistrationsMappings_DuplicateFriendlyNamesResolvedBySID(t *testing.T) {
	src := fakeSIPSource{regMaps: map[string][]twapi.ApiV2010SipAuthRegistrationsCredentialListMapping{"SD1": {
		{Sid: strp("CLold2"), FriendlyName: strp("Phones")},
		{Sid: strp("CLold1"), FriendlyName: strp("Phones")},
		{Sid: strp("CLold2"), FriendlyName: strp("Phones")}, // duplicate source SID collapses
	}}}
	domains := &fakeSIPDomains{}
	r := newRun(src, domains, &fakeSIPCredLists{}, &fakeSIPACLs{}, Options{})
	// Seed in the opposite order of source mappings so a name-keyed lookup or
	// positional pairing would produce the wrong result.
	r.credListSIDByOldSID["CLold1"] = "CLvm1"
	r.credListSIDByOldSID["CLold2"] = "CLvm2"

	if err := r.migrateRegistrationsMappings("SD1", "acme.vml.voice.tel", "SDnew"); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	want := []string{"CLvm2", "CLvm1"}
	if fmt.Sprint(domains.regMaps) != fmt.Sprint(want) {
		t.Errorf("reg maps=%v want %v", domains.regMaps, want)
	}
	if domains.regMapCalls != 2 || r.res.Count(StatusCreated) != 2 {
		t.Errorf("expected exactly 2 create calls and 2 created items, got calls=%d result=%+v", domains.regMapCalls, r.res.Items)
	}
	id := r.res.Items[0].ID
	if !strings.Contains(id, "Phones") || !strings.Contains(id, "CLold2") || !strings.Contains(id, "acme.vml.voice.tel") {
		t.Errorf("ID should carry friendly name, source SID and domain: %q", id)
	}
}

func TestMigrateCredListMappings_BaseAndAuthCallsSameSID(t *testing.T) {
	makeSource := func() fakeSIPSource {
		return fakeSIPSource{
			credMaps: map[string][]twapi.ApiV2010SipCredentialListMapping{"SD1": {
				{Sid: strp("CLold1"), FriendlyName: strp("Phones")},
			}},
			authCredMaps: map[string][]twapi.ApiV2010SipAuthCallsCredentialListMapping{"SD1": {
				{Sid: strp("CLold1"), FriendlyName: strp("Phones")}, // same association on Auth/Calls
				{Sid: strp("CLold2"), FriendlyName: strp("Phones")}, // distinct list sharing friendly name
			}},
		}
	}

	t.Run("dedups shared SID but keeps distinct SIDs with same name", func(t *testing.T) {
		domains := &fakeSIPDomains{}
		r := newRun(makeSource(), domains, &fakeSIPCredLists{}, &fakeSIPACLs{}, Options{})
		r.credListSIDByOldSID["CLold1"] = "CLvm1"
		r.credListSIDByOldSID["CLold2"] = "CLvm2"
		if err := r.migrateCredListMappings("SD1", "acme.vml.voice.tel", "SDnew"); err != nil {
			t.Fatalf("migrate: %v", err)
		}
		if fmt.Sprint(domains.credMaps) != fmt.Sprint([]string{"CLvm1", "CLvm2"}) || domains.credMapCalls != 2 {
			t.Errorf("cred maps=%v calls=%d", domains.credMaps, domains.credMapCalls)
		}
	})

	t.Run("single shared SID creates one mapping", func(t *testing.T) {
		src := makeSource()
		src.authCredMaps["SD1"] = src.authCredMaps["SD1"][:1]
		domains := &fakeSIPDomains{}
		r := newRun(src, domains, &fakeSIPCredLists{}, &fakeSIPACLs{}, Options{})
		r.credListSIDByOldSID["CLold1"] = "CLvm1"
		if err := r.migrateCredListMappings("SD1", "acme.vml.voice.tel", "SDnew"); err != nil {
			t.Fatalf("migrate: %v", err)
		}
		if len(domains.credMaps) != 1 || domains.credMapCalls != 1 {
			t.Errorf("cred maps=%v calls=%d", domains.credMaps, domains.credMapCalls)
		}
	})

	t.Run("skips cleanly when already mapped on VoiceML", func(t *testing.T) {
		src := makeSource()
		src.authCredMaps["SD1"] = src.authCredMaps["SD1"][:1]
		domains := &fakeSIPDomains{existingCredMap: []voiceml.SIPDomainMapping{{Sid: strp("CLvm1")}}}
		r := newRun(src, domains, &fakeSIPCredLists{}, &fakeSIPACLs{}, Options{})
		r.credListSIDByOldSID["CLold1"] = "CLvm1"
		if err := r.migrateCredListMappings("SD1", "acme.vml.voice.tel", "SDnew"); err != nil {
			t.Fatalf("migrate: %v", err)
		}
		if len(r.res.Items) != 1 || r.res.Count(StatusSkipped) != 1 || domains.credMapCalls != 0 {
			t.Errorf("expected one skipped item and no create, got calls=%d items=%+v", domains.credMapCalls, r.res.Items)
		}
	})

	t.Run("handles 21231 already associated once for shared SID", func(t *testing.T) {
		src := makeSource()
		src.authCredMaps["SD1"] = src.authCredMaps["SD1"][:1]
		domains := &fakeSIPDomains{createCredMapErr: &voiceml.APIError{StatusCode: http.StatusBadRequest, Code: 21231, Message: "already associated"}}
		r := newRun(src, domains, &fakeSIPCredLists{}, &fakeSIPACLs{}, Options{})
		r.credListSIDByOldSID["CLold1"] = "CLvm1"
		if err := r.migrateCredListMappings("SD1", "acme.vml.voice.tel", "SDnew"); err != nil {
			t.Fatalf("migrate: %v", err)
		}
		if len(r.res.Items) != 1 || r.res.Count(StatusSkipped) != 1 || domains.credMapCalls != 1 {
			t.Errorf("expected one 21231 skipped item from one create call, got calls=%d items=%+v", domains.credMapCalls, r.res.Items)
		}
	})
}

func TestMigrateACLMappings_BaseAndAuthCallsSameSID(t *testing.T) {
	makeSource := func() fakeSIPSource {
		return fakeSIPSource{
			aclMaps: map[string][]twapi.ApiV2010SipIpAccessControlListMapping{"SD1": {
				{Sid: strp("ALold1"), FriendlyName: strp("Office")},
			}},
			authACLMaps: map[string][]twapi.ApiV2010SipAuthCallsIpAccessControlListMapping{"SD1": {
				{Sid: strp("ALold1"), FriendlyName: strp("Office")}, // same association on Auth/Calls
				{Sid: strp("ALold2"), FriendlyName: strp("Office")}, // distinct ACL sharing friendly name
			}},
		}
	}

	t.Run("dedups shared SID but keeps distinct SIDs with same name", func(t *testing.T) {
		domains := &fakeSIPDomains{}
		r := newRun(makeSource(), domains, &fakeSIPCredLists{}, &fakeSIPACLs{}, Options{})
		r.aclSIDByOldSID["ALold1"] = "ALvm1"
		r.aclSIDByOldSID["ALold2"] = "ALvm2"
		if err := r.migrateACLMappings("SD1", "acme.vml.voice.tel", "SDnew"); err != nil {
			t.Fatalf("migrate: %v", err)
		}
		if fmt.Sprint(domains.aclMaps) != fmt.Sprint([]string{"ALvm1", "ALvm2"}) || domains.aclMapCalls != 2 {
			t.Errorf("acl maps=%v calls=%d", domains.aclMaps, domains.aclMapCalls)
		}
	})

	t.Run("skips cleanly when already mapped on VoiceML", func(t *testing.T) {
		src := makeSource()
		src.authACLMaps["SD1"] = src.authACLMaps["SD1"][:1]
		domains := &fakeSIPDomains{existingACLMap: []voiceml.SIPDomainMapping{{Sid: strp("ALvm1")}}}
		r := newRun(src, domains, &fakeSIPCredLists{}, &fakeSIPACLs{}, Options{})
		r.aclSIDByOldSID["ALold1"] = "ALvm1"
		if err := r.migrateACLMappings("SD1", "acme.vml.voice.tel", "SDnew"); err != nil {
			t.Fatalf("migrate: %v", err)
		}
		if len(r.res.Items) != 1 || r.res.Count(StatusSkipped) != 1 || domains.aclMapCalls != 0 {
			t.Errorf("expected one skipped item and no create, got calls=%d items=%+v", domains.aclMapCalls, r.res.Items)
		}
	})

	t.Run("handles 21231 already associated once for shared SID", func(t *testing.T) {
		src := makeSource()
		src.authACLMaps["SD1"] = src.authACLMaps["SD1"][:1]
		domains := &fakeSIPDomains{createACLMapErr: &voiceml.APIError{StatusCode: http.StatusBadRequest, Code: 21231, Message: "already associated"}}
		r := newRun(src, domains, &fakeSIPCredLists{}, &fakeSIPACLs{}, Options{})
		r.aclSIDByOldSID["ALold1"] = "ALvm1"
		if err := r.migrateACLMappings("SD1", "acme.vml.voice.tel", "SDnew"); err != nil {
			t.Fatalf("migrate: %v", err)
		}
		if len(r.res.Items) != 1 || r.res.Count(StatusSkipped) != 1 || domains.aclMapCalls != 1 {
			t.Errorf("expected one 21231 skipped item from one create call, got calls=%d items=%+v", domains.aclMapCalls, r.res.Items)
		}
	})
}

func TestSIPMappings_UnresolvableSourceListSID(t *testing.T) {
	t.Run("credential list mappings report failed and never create wrong list", func(t *testing.T) {
		src := fakeSIPSource{credMaps: map[string][]twapi.ApiV2010SipCredentialListMapping{"SD1": {
			{Sid: strp("CLmissing"), FriendlyName: strp("Phones")}, // name matches a migrated list, SID does not
			{Sid: strp("CLempty"), FriendlyName: strp("Ghost")},    // recorded with empty target SID
			{Sid: strp("CLnoName")},                                // missing friendly name still reports SID
			{Sid: strp("CLknown"), FriendlyName: strp("Phones")},
		}}}
		domains := &fakeSIPDomains{}
		r := newRun(src, domains, &fakeSIPCredLists{}, &fakeSIPACLs{}, Options{})
		r.credListSIDByOldSID["CLempty"] = ""
		r.credListSIDByOldSID["CLknown"] = "CLvm1"

		if err := r.migrateCredListMappings("SD1", "acme.vml.voice.tel", "SDnew"); err != nil {
			t.Fatalf("migrate: %v", err)
		}
		if r.res.Count(StatusFailed) != 3 || r.res.Count(StatusCreated) != 1 {
			t.Fatalf("expected 3 failed and 1 created, got %+v", r.res.Items)
		}
		if fmt.Sprint(domains.credMaps) != fmt.Sprint([]string{"CLvm1"}) || domains.credMapCalls != 1 {
			t.Errorf("wrong-list create attempted: maps=%v calls=%d", domains.credMaps, domains.credMapCalls)
		}
		if it := r.res.Items[0]; !strings.Contains(it.Detail, "CLmissing") || !strings.Contains(it.Detail, "Phones") || !strings.Contains(it.ID, "CLmissing") {
			t.Errorf("item 0 missing clear detail: %+v", it)
		}
		if it := r.res.Items[1]; !strings.Contains(it.Detail, "CLempty") || it.Status != StatusFailed {
			t.Errorf("item 1 missing clear detail: %+v", it)
		}
		if it := r.res.Items[2]; it.ID != "cred-list-mapping CLnoName -> acme.vml.voice.tel" || !strings.Contains(it.Detail, "CLnoName") {
			t.Errorf("item 2 ID/detail=%+v", it)
		}
	})

	t.Run("acl mappings report failed and never create wrong list", func(t *testing.T) {
		src := fakeSIPSource{aclMaps: map[string][]twapi.ApiV2010SipIpAccessControlListMapping{"SD1": {
			{Sid: strp("ALmissing"), FriendlyName: strp("Office")},
			{Sid: strp("ALempty"), FriendlyName: strp("Ghost")},
			{Sid: strp("ALnoName")},
			{Sid: strp("ALknown"), FriendlyName: strp("Office")},
		}}}
		domains := &fakeSIPDomains{}
		r := newRun(src, domains, &fakeSIPCredLists{}, &fakeSIPACLs{}, Options{})
		r.aclSIDByOldSID["ALempty"] = ""
		r.aclSIDByOldSID["ALknown"] = "ALvm1"

		if err := r.migrateACLMappings("SD1", "acme.vml.voice.tel", "SDnew"); err != nil {
			t.Fatalf("migrate: %v", err)
		}
		if r.res.Count(StatusFailed) != 3 || r.res.Count(StatusCreated) != 1 {
			t.Fatalf("expected 3 failed and 1 created, got %+v", r.res.Items)
		}
		if fmt.Sprint(domains.aclMaps) != fmt.Sprint([]string{"ALvm1"}) || domains.aclMapCalls != 1 {
			t.Errorf("wrong-list create attempted: maps=%v calls=%d", domains.aclMaps, domains.aclMapCalls)
		}
		if it := r.res.Items[0]; !strings.Contains(it.Detail, "ALmissing") || !strings.Contains(it.Detail, "Office") {
			t.Errorf("item 0 missing clear detail: %+v", it)
		}
		if it := r.res.Items[2]; it.ID != "ip-acl-mapping ALnoName -> acme.vml.voice.tel" {
			t.Errorf("item 2 ID=%q", it.ID)
		}
	})

	t.Run("registration mappings report failed and never create wrong list", func(t *testing.T) {
		src := fakeSIPSource{regMaps: map[string][]twapi.ApiV2010SipAuthRegistrationsCredentialListMapping{"SD1": {
			{Sid: strp("CLmissing"), FriendlyName: strp("Phones")},
			{Sid: strp("CLempty"), FriendlyName: strp("Ghost")},
			{Sid: strp("CLknown"), FriendlyName: strp("Phones")},
		}}}
		domains := &fakeSIPDomains{}
		r := newRun(src, domains, &fakeSIPCredLists{}, &fakeSIPACLs{}, Options{})
		r.credListSIDByOldSID["CLempty"] = ""
		r.credListSIDByOldSID["CLknown"] = "CLvm1"

		if err := r.migrateRegistrationsMappings("SD1", "acme.vml.voice.tel", "SDnew"); err != nil {
			t.Fatalf("migrate: %v", err)
		}
		if r.res.Count(StatusFailed) != 2 || r.res.Count(StatusCreated) != 1 {
			t.Fatalf("expected 2 failed and 1 created, got %+v", r.res.Items)
		}
		if fmt.Sprint(domains.regMaps) != fmt.Sprint([]string{"CLvm1"}) || domains.regMapCalls != 1 {
			t.Errorf("wrong-list registration attempted: maps=%v calls=%d", domains.regMaps, domains.regMapCalls)
		}
		if it := r.res.Items[0]; !strings.Contains(it.Detail, "CLmissing") || !strings.Contains(it.Detail, "Phones") {
			t.Errorf("item 0 missing clear detail: %+v", it)
		}
	})
}

func TestMigrateSIP_SourceListsWithoutSIDDoNotPopulateEmptySIDBridge(t *testing.T) {
	src := fakeSIPSource{
		credLists: []twapi.ApiV2010SipCredentialList{{FriendlyName: strp("Phones")}},
		acls:      []twapi.ApiV2010SipIpAccessControlList{{FriendlyName: strp("Office")}},
		domains:   []twapi.ApiV2010SipDomain{{Sid: strp("SDold"), DomainName: strp("acme.vml.voice.tel")}},
		credMaps:  map[string][]twapi.ApiV2010SipCredentialListMapping{"SDold": {{FriendlyName: strp("Phones")}}},
		aclMaps:   map[string][]twapi.ApiV2010SipIpAccessControlListMapping{"SDold": {{FriendlyName: strp("Office")}}},
	}
	domains, credLists, acls := &fakeSIPDomains{}, &fakeSIPCredLists{}, &fakeSIPACLs{}
	_, err := migrateSIP(context.Background(), src, domains, credLists, acls, &fakeSIPPager{}, fakePhoneSource{}, &fakePhoneDest{}, Options{})
	if err != nil {
		t.Fatalf("migrateSIP: %v", err)
	}
	// Lists themselves are created, but a mapping lacking a source list SID must
	// not silently bind to whichever list happened to be created last.
	if len(credLists.created) != 1 || len(acls.created) != 1 {
		t.Fatalf("lists should still be created: %+v / %+v", credLists.created, acls.created)
	}
	if len(domains.credMaps) != 0 || len(domains.aclMaps) != 0 {
		t.Errorf("mapping with empty source SID must not be bridged: cred=%v acl=%v", domains.credMaps, domains.aclMaps)
	}
}
