package migrate

import (
	"context"
	"crypto/rand"
	"errors"
	"net/http"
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
		credListByName: map[string]string{}, aclByName: map[string]string{}, domainBySID: map[string]string{},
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
	existing     []voiceml.SIPCredentialList
	existingCred []voiceml.SIPCredential
	created      []string // friendly names
	credentials  []voiceml.CreateSIPCredentialParams
	nextSID      int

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
	return &voiceml.SIPCredentialList{Sid: strp("CLnew"), FriendlyName: strp(p.FriendlyName)}, nil
}
func (f *fakeSIPCredLists) ListCredentials(context.Context, string, voiceml.ListPageParams) (*voiceml.SIPCredentialPage, error) {
	if f.listCredErr != nil {
		return nil, f.listCredErr
	}
	return &voiceml.SIPCredentialPage{Credentials: f.existingCred}, nil
}
func (f *fakeSIPCredLists) CreateCredential(_ context.Context, _ string, p voiceml.CreateSIPCredentialParams) (*voiceml.SIPCredential, error) {
	if f.createCredErr != nil {
		return nil, f.createCredErr
	}
	f.credentials = append(f.credentials, p)
	return &voiceml.SIPCredential{Username: strp(p.Username)}, nil
}

type fakeSIPACLs struct {
	existing   []voiceml.SIPIpAccessControlList
	existingIP []voiceml.SIPIpAddress
	created    []string
	ips        []voiceml.CreateSIPIpAddressParams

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
	return &voiceml.SIPIpAccessControlList{Sid: strp("ALnew"), FriendlyName: strp(p.FriendlyName)}, nil
}
func (f *fakeSIPACLs) ListIpAddresses(context.Context, string, voiceml.ListSIPParams) (*voiceml.SIPIpAddressList, error) {
	if f.listIPErr != nil {
		return nil, f.listIPErr
	}
	return &voiceml.SIPIpAddressList{IpAddresses: f.existingIP}, nil
}
func (f *fakeSIPACLs) CreateIpAddress(_ context.Context, _ string, p voiceml.CreateSIPIpAddressParams) (*voiceml.SIPIpAddress, error) {
	if f.createIPErr != nil {
		return nil, f.createIPErr
	}
	f.ips = append(f.ips, p)
	return &voiceml.SIPIpAddress{IpAddress: strp(p.IpAddress)}, nil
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
		credMaps:  map[string][]twapi.ApiV2010SipCredentialListMapping{"SDold": {{FriendlyName: strp("Phones")}}},
		aclMaps:   map[string][]twapi.ApiV2010SipIpAccessControlListMapping{"SDold": {{FriendlyName: strp("Office")}}},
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
	if len(domains.credMaps) != 1 || domains.credMaps[0] != "CLnew" {
		t.Errorf("cred-list mapping not remapped: %+v", domains.credMaps)
	}
	if len(domains.aclMaps) != 1 || domains.aclMaps[0] != "ALnew" {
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
	domains, credLists, acls := &fakeSIPDomains{}, &fakeSIPCredLists{}, &fakeSIPACLs{}

	res, err := migrateSIP(context.Background(), src, domains, credLists, acls, &fakeSIPPager{}, fakePhoneSource{}, &fakePhoneDest{}, Options{DryRun: true})
	if err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if len(credLists.created) != 0 || len(domains.created) != 0 || len(acls.created) != 0 {
		t.Errorf("dry run must not write")
	}
	if res.Count(StatusPlanned) == 0 {
		t.Errorf("expected planned items in dry run: %+v", res)
	}
	// Mappings are skipped in dry-run because the domain has no new SID yet.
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
	src := fakeSIPSource{credMaps: map[string][]twapi.ApiV2010SipCredentialListMapping{"SD1": {{FriendlyName: strp("Phones")}}}}
	r := newRun(src, &fakeSIPDomains{}, &fakeSIPCredLists{}, &fakeSIPACLs{}, Options{})
	if err := r.migrateCredListMappings("SD1", "acme.vml.voice.tel", "SDnew"); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if r.res.Count(StatusFailed) != 1 {
		t.Errorf("expected 1 failed item, got %+v", r.res.Items)
	}
}

func TestMigrateCredListMappings_AlreadyMapped(t *testing.T) {
	src := fakeSIPSource{credMaps: map[string][]twapi.ApiV2010SipCredentialListMapping{"SD1": {{FriendlyName: strp("Phones")}}}}
	domains := &fakeSIPDomains{existingCredMap: []voiceml.SIPDomainMapping{{Sid: strp("CLnew")}}}
	r := newRun(src, domains, &fakeSIPCredLists{}, &fakeSIPACLs{}, Options{})
	r.credListByName["Phones"] = "CLnew"
	if err := r.migrateCredListMappings("SD1", "acme.vml.voice.tel", "SDnew"); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if r.res.Count(StatusSkipped) != 1 {
		t.Errorf("expected 1 skipped item, got %+v", r.res.Items)
	}
}

func TestMigrateCredListMappings_DryRunPlanned(t *testing.T) {
	src := fakeSIPSource{credMaps: map[string][]twapi.ApiV2010SipCredentialListMapping{"SD1": {{FriendlyName: strp("Phones")}}}}
	r := newRun(src, &fakeSIPDomains{}, &fakeSIPCredLists{}, &fakeSIPACLs{}, Options{DryRun: true})
	r.credListByName["Phones"] = "CLnew"
	if err := r.migrateCredListMappings("SD1", "acme.vml.voice.tel", "SDnew"); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if r.res.Count(StatusPlanned) != 1 {
		t.Errorf("expected 1 planned item, got %+v", r.res.Items)
	}
}

func TestMigrateCredListMappings_CreateError(t *testing.T) {
	src := fakeSIPSource{credMaps: map[string][]twapi.ApiV2010SipCredentialListMapping{"SD1": {{FriendlyName: strp("Phones")}}}}
	domains := &fakeSIPDomains{createCredMapErr: errors.New("boom")}
	r := newRun(src, domains, &fakeSIPCredLists{}, &fakeSIPACLs{}, Options{})
	r.credListByName["Phones"] = "CLnew"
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
	src := fakeSIPSource{aclMaps: map[string][]twapi.ApiV2010SipIpAccessControlListMapping{"SD1": {{FriendlyName: strp("Office")}}}}
	r := newRun(src, &fakeSIPDomains{}, &fakeSIPCredLists{}, &fakeSIPACLs{}, Options{})
	if err := r.migrateACLMappings("SD1", "acme.vml.voice.tel", "SDnew"); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if r.res.Count(StatusFailed) != 1 {
		t.Errorf("expected 1 failed item, got %+v", r.res.Items)
	}
}

func TestMigrateACLMappings_AlreadyMapped(t *testing.T) {
	src := fakeSIPSource{aclMaps: map[string][]twapi.ApiV2010SipIpAccessControlListMapping{"SD1": {{FriendlyName: strp("Office")}}}}
	domains := &fakeSIPDomains{existingACLMap: []voiceml.SIPDomainMapping{{Sid: strp("ALnew")}}}
	r := newRun(src, domains, &fakeSIPCredLists{}, &fakeSIPACLs{}, Options{})
	r.aclByName["Office"] = "ALnew"
	if err := r.migrateACLMappings("SD1", "acme.vml.voice.tel", "SDnew"); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if r.res.Count(StatusSkipped) != 1 {
		t.Errorf("expected 1 skipped item, got %+v", r.res.Items)
	}
}

func TestMigrateACLMappings_DryRunPlanned(t *testing.T) {
	src := fakeSIPSource{aclMaps: map[string][]twapi.ApiV2010SipIpAccessControlListMapping{"SD1": {{FriendlyName: strp("Office")}}}}
	r := newRun(src, &fakeSIPDomains{}, &fakeSIPCredLists{}, &fakeSIPACLs{}, Options{DryRun: true})
	r.aclByName["Office"] = "ALnew"
	if err := r.migrateACLMappings("SD1", "acme.vml.voice.tel", "SDnew"); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if r.res.Count(StatusPlanned) != 1 {
		t.Errorf("expected 1 planned item, got %+v", r.res.Items)
	}
}

func TestMigrateACLMappings_CreateError(t *testing.T) {
	src := fakeSIPSource{aclMaps: map[string][]twapi.ApiV2010SipIpAccessControlListMapping{"SD1": {{FriendlyName: strp("Office")}}}}
	domains := &fakeSIPDomains{createACLMapErr: errors.New("boom")}
	r := newRun(src, domains, &fakeSIPCredLists{}, &fakeSIPACLs{}, Options{})
	r.aclByName["Office"] = "ALnew"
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
// DryRun-planned branch directly (unreachable via the full migrateSIP flow
// since dry-run never creates a credential list to hang credentials off of).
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
		credMaps:  map[string][]twapi.ApiV2010SipCredentialListMapping{"SD1": {{FriendlyName: strp("Phones")}}},
		aclMaps:   map[string][]twapi.ApiV2010SipIpAccessControlListMapping{"SD1": {{FriendlyName: strp("Office")}}},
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
		credMaps: map[string][]twapi.ApiV2010SipCredentialListMapping{"SD1": {{FriendlyName: strp("Phones")}}},
		authCredMaps: map[string][]twapi.ApiV2010SipAuthCallsCredentialListMapping{"SD1": {
			{FriendlyName: strp("Phones")},
			{FriendlyName: strp("Teammates")},
		}},
	}
	domains := &fakeSIPDomains{}
	r := newRun(src, domains, &fakeSIPCredLists{}, &fakeSIPACLs{}, Options{})
	r.credListByName["Phones"] = "CL1"
	r.credListByName["Teammates"] = "CL2"

	if err := r.migrateCredListMappings("SD1", "acme.vml.voice.tel", "SDnew"); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if len(domains.credMaps) != 2 || domains.credMaps[0] != "CL1" || domains.credMaps[1] != "CL2" {
		t.Errorf("cred maps=%+v want [CL1 CL2]", domains.credMaps)
	}
}

func TestMigrateACLMappings_ReadsAuthCallsAndDeDuplicates(t *testing.T) {
	src := fakeSIPSource{
		aclMaps: map[string][]twapi.ApiV2010SipIpAccessControlListMapping{"SD1": {{FriendlyName: strp("Office")}}},
		authACLMaps: map[string][]twapi.ApiV2010SipAuthCallsIpAccessControlListMapping{"SD1": {
			{FriendlyName: strp("Office")},
			{FriendlyName: strp("Support")},
		}},
	}
	domains := &fakeSIPDomains{}
	r := newRun(src, domains, &fakeSIPCredLists{}, &fakeSIPACLs{}, Options{})
	r.aclByName["Office"] = "AL1"
	r.aclByName["Support"] = "AL2"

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
	regSource := func(name string) fakeSIPSource {
		return fakeSIPSource{regMaps: map[string][]twapi.ApiV2010SipAuthRegistrationsCredentialListMapping{"SD1": {{FriendlyName: strp(name)}}}}
	}
	t.Run("created", func(t *testing.T) {
		domains := &fakeSIPDomains{}
		r := newRun(regSource("Phones"), domains, &fakeSIPCredLists{}, &fakeSIPACLs{}, Options{})
		r.credListByName["Phones"] = "CL1"
		if err := r.migrateRegistrationsMappings("SD1", "acme.vml.voice.tel", "SDnew"); err != nil {
			t.Fatalf("migrate: %v", err)
		}
		if len(domains.regMaps) != 1 || domains.regMaps[0] != "CL1" || r.res.Count(StatusCreated) != 1 {
			t.Errorf("reg maps=%+v result=%+v", domains.regMaps, *r.res)
		}
	})
	t.Run("already registered", func(t *testing.T) {
		domains := &fakeSIPDomains{existingRegMap: []voiceml.SIPAuthDomainMapping{{Sid: strp("CL1")}}}
		r := newRun(regSource("Phones"), domains, &fakeSIPCredLists{}, &fakeSIPACLs{}, Options{})
		r.credListByName["Phones"] = "CL1"
		if err := r.migrateRegistrationsMappings("SD1", "acme.vml.voice.tel", "SDnew"); err != nil {
			t.Fatalf("migrate: %v", err)
		}
		if len(domains.regMaps) != 0 || r.res.Count(StatusSkipped) != 1 {
			t.Errorf("reg maps=%+v result=%+v", domains.regMaps, *r.res)
		}
	})
	t.Run("missing credential list", func(t *testing.T) {
		r := newRun(regSource("Phones"), &fakeSIPDomains{}, &fakeSIPCredLists{}, &fakeSIPACLs{}, Options{})
		if err := r.migrateRegistrationsMappings("SD1", "acme.vml.voice.tel", "SDnew"); err != nil {
			t.Fatalf("migrate: %v", err)
		}
		if r.res.Count(StatusFailed) != 1 {
			t.Errorf("result=%+v", *r.res)
		}
	})
	t.Run("dry run", func(t *testing.T) {
		domains := &fakeSIPDomains{}
		r := newRun(regSource("Phones"), domains, &fakeSIPCredLists{}, &fakeSIPACLs{}, Options{DryRun: true})
		r.credListByName["Phones"] = "CL1"
		if err := r.migrateRegistrationsMappings("SD1", "acme.vml.voice.tel", "SDnew"); err != nil {
			t.Fatalf("migrate: %v", err)
		}
		if len(domains.regMaps) != 0 || r.res.Count(StatusPlanned) != 1 {
			t.Errorf("reg maps=%+v result=%+v", domains.regMaps, *r.res)
		}
	})
	t.Run("create error", func(t *testing.T) {
		domains := &fakeSIPDomains{createRegMapErr: errors.New("boom")}
		r := newRun(regSource("Phones"), domains, &fakeSIPCredLists{}, &fakeSIPACLs{}, Options{})
		r.credListByName["Phones"] = "CL1"
		if err := r.migrateRegistrationsMappings("SD1", "acme.vml.voice.tel", "SDnew"); err != nil {
			t.Fatalf("migrate: %v", err)
		}
		if r.res.Count(StatusFailed) != 1 || r.res.Items[0].Detail != "boom" {
			t.Errorf("result=%+v", *r.res)
		}
	})
	t.Run("already associated 21231", func(t *testing.T) {
		domains := &fakeSIPDomains{createRegMapErr: &voiceml.APIError{StatusCode: http.StatusBadRequest, Code: 21231, Message: "already associated"}}
		r := newRun(regSource("Phones"), domains, &fakeSIPCredLists{}, &fakeSIPACLs{}, Options{})
		r.credListByName["Phones"] = "CL1"
		if err := r.migrateRegistrationsMappings("SD1", "acme.vml.voice.tel", "SDnew"); err != nil {
			t.Fatalf("migrate: %v", err)
		}
		if r.res.Count(StatusSkipped) != 1 || !strings.Contains(r.res.Items[0].Detail, "21231") {
			t.Errorf("result=%+v", *r.res)
		}
	})
	t.Run("destination list error", func(t *testing.T) {
		r := newRun(regSource("Phones"), &fakeSIPDomains{listRegMapErr: errors.New("boom")}, &fakeSIPCredLists{}, &fakeSIPACLs{}, Options{})
		if err := r.migrateRegistrationsMappings("SD1", "acme.vml.voice.tel", "SDnew"); err == nil {
			t.Error("expected destination list error")
		}
	})
}

func TestMigrateMappings_AlreadyAssociatedIsSkip(t *testing.T) {
	conflict := &voiceml.APIError{StatusCode: http.StatusBadRequest, Code: 21231, Message: "already associated"}
	t.Run("credential list", func(t *testing.T) {
		domains := &fakeSIPDomains{createCredMapErr: conflict}
		src := fakeSIPSource{credMaps: map[string][]twapi.ApiV2010SipCredentialListMapping{"SD1": {{FriendlyName: strp("Phones")}}}}
		r := newRun(src, domains, &fakeSIPCredLists{}, &fakeSIPACLs{}, Options{})
		r.credListByName["Phones"] = "CL1"
		if err := r.migrateCredListMappings("SD1", "acme", "SDnew"); err != nil {
			t.Fatalf("migrate: %v", err)
		}
		if r.res.Count(StatusSkipped) != 1 || !strings.Contains(r.res.Items[0].Detail, "21231") {
			t.Errorf("result=%+v", *r.res)
		}
	})
	t.Run("ip acl", func(t *testing.T) {
		domains := &fakeSIPDomains{createACLMapErr: conflict}
		src := fakeSIPSource{aclMaps: map[string][]twapi.ApiV2010SipIpAccessControlListMapping{"SD1": {{FriendlyName: strp("Office")}}}}
		r := newRun(src, domains, &fakeSIPCredLists{}, &fakeSIPACLs{}, Options{})
		r.aclByName["Office"] = "AL1"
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
