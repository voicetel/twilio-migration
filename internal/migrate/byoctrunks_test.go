package migrate

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	twapi "github.com/twilio/twilio-go/rest/api/v2010"
	twvoice "github.com/twilio/twilio-go/rest/voice/v1"
	voiceml "github.com/voicetel/voiceml-go-sdk"
)

type fakeByocTrunkSource struct {
	trunks    []twvoice.VoiceV1ByocTrunk
	policies  []twvoice.VoiceV1ConnectionPolicy
	trunkErr  error
	policyErr error
}

func (f fakeByocTrunkSource) ListByocTrunk(*twvoice.ListByocTrunkParams) ([]twvoice.VoiceV1ByocTrunk, error) {
	if f.trunkErr != nil {
		return nil, f.trunkErr
	}
	return f.trunks, nil
}

func (f fakeByocTrunkSource) ListConnectionPolicy(*twvoice.ListConnectionPolicyParams) ([]twvoice.VoiceV1ConnectionPolicy, error) {
	if f.policyErr != nil {
		return nil, f.policyErr
	}
	return f.policies, nil
}

type fakeByocDomainSource struct {
	domains []twapi.ApiV2010SipDomain
	err     error
}

func (f fakeByocDomainSource) ListSipDomain(*twapi.ListSipDomainParams) ([]twapi.ApiV2010SipDomain, error) {
	if f.err != nil {
		return nil, f.err
	}
	return f.domains, nil
}

type fakeByocTrunkDest struct {
	existingTrunks   []voiceml.VoiceV1ByocTrunk
	existingPolicies []voiceml.VoiceV1ConnectionPolicy
	created          []voiceml.CreateVoiceV1ByocTrunkParams
	trunkMeta        voiceml.VoiceV1Meta
	trunkNext        map[string]*voiceml.VoiceV1ByocTrunkList
	policyMeta       voiceml.VoiceV1Meta
	policyNext       map[string]*voiceml.VoiceV1ConnectionPolicyList

	listTrunkErr, createErr, listPolicyErr error
}

func (f *fakeByocTrunkDest) ListByocTrunks(_ context.Context, p voiceml.V1PageParams) (*voiceml.VoiceV1ByocTrunkList, error) {
	if f.listTrunkErr != nil {
		return nil, f.listTrunkErr
	}
	if p.PageToken != nil {
		if page, ok := f.trunkNext[*p.PageToken]; ok {
			return page, nil
		}
		return nil, errors.New("unexpected trunk page token")
	}
	return &voiceml.VoiceV1ByocTrunkList{ByocTrunks: f.existingTrunks, Meta: f.trunkMeta}, nil
}

func (f *fakeByocTrunkDest) CreateByocTrunk(_ context.Context, p voiceml.CreateVoiceV1ByocTrunkParams) (*voiceml.VoiceV1ByocTrunk, error) {
	if f.createErr != nil {
		return nil, f.createErr
	}
	f.created = append(f.created, p)
	return &voiceml.VoiceV1ByocTrunk{Sid: strp("BYnew"), FriendlyName: p.FriendlyName}, nil
}

func (f *fakeByocTrunkDest) ListConnectionPolicies(_ context.Context, p voiceml.V1PageParams) (*voiceml.VoiceV1ConnectionPolicyList, error) {
	if f.listPolicyErr != nil {
		return nil, f.listPolicyErr
	}
	if p.PageToken != nil {
		if page, ok := f.policyNext[*p.PageToken]; ok {
			return page, nil
		}
		return nil, errors.New("unexpected policy page token")
	}
	return &voiceml.VoiceV1ConnectionPolicyList{ConnectionPolicies: f.existingPolicies, Meta: f.policyMeta}, nil
}

type fakeByocDomainDest struct {
	existing       []voiceml.SIPDomain
	err            error
	updateErr      error
	updatedDomains []string
	updates        []voiceml.UpdateSIPDomainParams
}

func (f *fakeByocDomainDest) List(context.Context, voiceml.ListSIPParams) (*voiceml.SIPDomainList, error) {
	if f.err != nil {
		return nil, f.err
	}
	return &voiceml.SIPDomainList{Domains: f.existing}, nil
}

func (f *fakeByocDomainDest) Update(_ context.Context, domainSid string, p voiceml.UpdateSIPDomainParams) (*voiceml.SIPDomain, error) {
	if f.updateErr != nil {
		return nil, f.updateErr
	}
	f.updatedDomains = append(f.updatedDomains, domainSid)
	f.updates = append(f.updates, p)
	return &voiceml.SIPDomain{Sid: strp(domainSid)}, nil
}

func TestMigrateByocTrunks_FullRemap(t *testing.T) {
	src := fakeByocTrunkSource{
		trunks: []twvoice.VoiceV1ByocTrunk{{
			FriendlyName:        strp("Carrier"),
			VoiceUrl:            strp("https://example.com/voice"),
			ConnectionPolicySid: strp("NYold"),
			FromDomainSid:       strp("SDold"),
		}},
		policies: []twvoice.VoiceV1ConnectionPolicy{{Sid: strp("NYold"), FriendlyName: strp("Primary")}},
	}
	domainSrc := fakeByocDomainSource{domains: []twapi.ApiV2010SipDomain{{Sid: strp("SDold"), DomainName: strp("acme.sip.twilio.com")}}}
	dst := &fakeByocTrunkDest{existingPolicies: []voiceml.VoiceV1ConnectionPolicy{{Sid: strp("NYnew"), FriendlyName: strp("Primary")}}}
	domainDst := &fakeByocDomainDest{existing: []voiceml.SIPDomain{{Sid: strp("SDnew"), DomainName: strp("acme.vml.voice.tel")}}}

	res, err := migrateByocTrunks(context.Background(), src, domainSrc, dst, domainDst, Options{})
	if err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if len(dst.created) != 1 {
		t.Fatalf("expected 1 created trunk, got %+v", dst.created)
	}
	c := dst.created[0]
	if c.ConnectionPolicySid == nil || *c.ConnectionPolicySid != "NYnew" {
		t.Errorf("connection policy SID not remapped: %+v", c)
	}
	if c.FromDomainSid == nil || *c.FromDomainSid != "SDnew" {
		t.Errorf("from-domain SID not remapped: %+v", c)
	}
	if res.Count(StatusCreated) != 1 {
		t.Errorf("counts: %+v", res)
	}
}

func TestMigrateByocTrunks_NoOptionalRefs(t *testing.T) {
	src := fakeByocTrunkSource{trunks: []twvoice.VoiceV1ByocTrunk{{FriendlyName: strp("Carrier")}}}
	dst := &fakeByocTrunkDest{}

	res, err := migrateByocTrunks(context.Background(), src, fakeByocDomainSource{}, dst, &fakeByocDomainDest{}, Options{})
	if err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if len(dst.created) != 1 || dst.created[0].ConnectionPolicySid != nil || dst.created[0].FromDomainSid != nil {
		t.Errorf("expected no refs set, got %+v", dst.created)
	}
	if res.Count(StatusCreated) != 1 {
		t.Errorf("counts: %+v", res)
	}
}

func TestMigrateByocTrunks_UnresolvableConnectionPolicy(t *testing.T) {
	src := fakeByocTrunkSource{
		trunks: []twvoice.VoiceV1ByocTrunk{{FriendlyName: strp("Carrier"), ConnectionPolicySid: strp("NYold")}},
		// No matching policy in Twilio's list at all, so the bridge map is empty.
	}
	res, err := migrateByocTrunks(context.Background(), src, fakeByocDomainSource{}, &fakeByocTrunkDest{}, &fakeByocDomainDest{}, Options{})
	if err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if res.Count(StatusFailed) != 1 {
		t.Errorf("expected 1 failed item, got %+v", res)
	}
}

func TestMigrateByocTrunks_UnresolvableFromDomain(t *testing.T) {
	src := fakeByocTrunkSource{
		trunks: []twvoice.VoiceV1ByocTrunk{{FriendlyName: strp("Carrier"), FromDomainSid: strp("SDold")}},
	}
	res, err := migrateByocTrunks(context.Background(), src, fakeByocDomainSource{}, &fakeByocTrunkDest{}, &fakeByocDomainDest{}, Options{})
	if err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if res.Count(StatusFailed) != 1 {
		t.Errorf("expected 1 failed item, got %+v", res)
	}
}

func TestMigrateByocTrunks_EmptyName(t *testing.T) {
	src := fakeByocTrunkSource{trunks: []twvoice.VoiceV1ByocTrunk{{}}}
	res, err := migrateByocTrunks(context.Background(), src, fakeByocDomainSource{}, &fakeByocTrunkDest{}, &fakeByocDomainDest{}, Options{})
	if err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if res.Count(StatusFailed) != 1 {
		t.Errorf("expected 1 failed item, got %+v", res)
	}
}

func TestMigrateByocTrunks_SkipsExisting(t *testing.T) {
	src := fakeByocTrunkSource{trunks: []twvoice.VoiceV1ByocTrunk{{FriendlyName: strp("Carrier")}}}
	dst := &fakeByocTrunkDest{existingTrunks: []voiceml.VoiceV1ByocTrunk{{FriendlyName: strp("Carrier")}}}
	res, err := migrateByocTrunks(context.Background(), src, fakeByocDomainSource{}, dst, &fakeByocDomainDest{}, Options{})
	if err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if res.Count(StatusSkipped) != 1 || len(dst.created) != 0 {
		t.Errorf("expected skip, got %+v / created=%+v", res, dst.created)
	}
}

func TestMigrateByocTrunks_DryRun(t *testing.T) {
	src := fakeByocTrunkSource{trunks: []twvoice.VoiceV1ByocTrunk{{FriendlyName: strp("Carrier")}}}
	dst := &fakeByocTrunkDest{}
	res, err := migrateByocTrunks(context.Background(), src, fakeByocDomainSource{}, dst, &fakeByocDomainDest{}, Options{DryRun: true})
	if err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if res.Count(StatusPlanned) != 1 || len(dst.created) != 0 {
		t.Errorf("expected planned, got %+v / created=%+v", res, dst.created)
	}
}

func TestMigrateByocTrunks_CreateError(t *testing.T) {
	src := fakeByocTrunkSource{trunks: []twvoice.VoiceV1ByocTrunk{{FriendlyName: strp("Carrier")}}}
	dst := &fakeByocTrunkDest{createErr: errors.New("boom")}
	res, err := migrateByocTrunks(context.Background(), src, fakeByocDomainSource{}, dst, &fakeByocDomainDest{}, Options{})
	if err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if res.Count(StatusFailed) != 1 {
		t.Errorf("expected 1 failed item, got %+v", res)
	}
}

func TestMigrateByocTrunks_ListErrors(t *testing.T) {
	cases := []struct {
		name      string
		src       fakeByocTrunkSource
		domainSrc fakeByocDomainSource
		dst       *fakeByocTrunkDest
		domainDst *fakeByocDomainDest
	}{
		{"twilio trunks", fakeByocTrunkSource{trunkErr: errors.New("x")}, fakeByocDomainSource{}, &fakeByocTrunkDest{}, &fakeByocDomainDest{}},
		{"voiceml trunks", fakeByocTrunkSource{}, fakeByocDomainSource{}, &fakeByocTrunkDest{listTrunkErr: errors.New("x")}, &fakeByocDomainDest{}},
		{"twilio policies", fakeByocTrunkSource{policyErr: errors.New("x")}, fakeByocDomainSource{}, &fakeByocTrunkDest{}, &fakeByocDomainDest{}},
		{"voiceml policies", fakeByocTrunkSource{}, fakeByocDomainSource{}, &fakeByocTrunkDest{listPolicyErr: errors.New("x")}, &fakeByocDomainDest{}},
		{"twilio domains", fakeByocTrunkSource{}, fakeByocDomainSource{err: errors.New("x")}, &fakeByocTrunkDest{}, &fakeByocDomainDest{}},
		{"voiceml domains", fakeByocTrunkSource{}, fakeByocDomainSource{}, &fakeByocTrunkDest{}, &fakeByocDomainDest{err: errors.New("x")}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if _, err := migrateByocTrunks(context.Background(), c.src, c.domainSrc, c.dst, c.domainDst, Options{}); err == nil {
				t.Errorf("%s: want error", c.name)
			}
		})
	}
}

func TestByocTrunksName(t *testing.T) {
	if (ByocTrunks{}).Name() != "byoc-trunks" {
		t.Errorf("name=%q", (ByocTrunks{}).Name())
	}
}

func TestNextVoiceV1Page(t *testing.T) {
	cases := []struct {
		name    string
		meta    voiceml.VoiceV1Meta
		wantOK  bool
		wantTok string
		wantErr bool
	}{
		{"nil", voiceml.VoiceV1Meta{}, false, "", false},
		{"empty", voiceml.VoiceV1Meta{NextPageURL: strp("")}, false, "", false},
		{"token", voiceml.VoiceV1Meta{NextPageURL: strp("https://x/v1/ByocTrunks?PageToken=p2")}, true, "p2", false},
		{"bad url", voiceml.VoiceV1Meta{NextPageURL: strp("://bad")}, false, "", true},
		{"no token", voiceml.VoiceV1Meta{NextPageURL: strp("https://x/v1/ByocTrunks?Page=1")}, false, "", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p, ok, err := nextVoiceV1Page(tc.meta)
			if (err != nil) != tc.wantErr || ok != tc.wantOK {
				t.Fatalf("ok=%v err=%v", ok, err)
			}
			if ok && (p.PageToken == nil || *p.PageToken != tc.wantTok) {
				t.Errorf("params=%+v want token %q", p, tc.wantTok)
			}
		})
	}
}

func TestAllByocTrunks_PaginationAndBadNextPage(t *testing.T) {
	dst := &fakeByocTrunkDest{
		existingTrunks: []voiceml.VoiceV1ByocTrunk{{FriendlyName: strp("One")}},
		trunkMeta:      voiceml.VoiceV1Meta{NextPageURL: strp("https://voiceml.test/v1/ByocTrunks?PageToken=p2")},
		trunkNext: map[string]*voiceml.VoiceV1ByocTrunkList{
			"p2": {ByocTrunks: []voiceml.VoiceV1ByocTrunk{{FriendlyName: strp("Two")}}},
		},
	}
	got, err := allByocTrunks(context.Background(), dst)
	if err != nil || len(got) != 2 {
		t.Fatalf("got=%+v err=%v", got, err)
	}
	bad := &fakeByocTrunkDest{trunkMeta: voiceml.VoiceV1Meta{NextPageURL: strp("://bad")}}
	if _, err := allByocTrunks(context.Background(), bad); err == nil {
		t.Error("expected bad next page error")
	}
}

func TestMigrateByocTrunks_PagesTrunksAndPolicies(t *testing.T) {
	t.Run("skips trunk on page two", func(t *testing.T) {
		src := fakeByocTrunkSource{trunks: []twvoice.VoiceV1ByocTrunk{{FriendlyName: strp("Carrier")}}}
		dst := &fakeByocTrunkDest{
			trunkMeta: voiceml.VoiceV1Meta{NextPageURL: strp("https://voiceml.test/v1/ByocTrunks?PageToken=p2")},
			trunkNext: map[string]*voiceml.VoiceV1ByocTrunkList{
				"p2": {ByocTrunks: []voiceml.VoiceV1ByocTrunk{{Sid: strp("BYold"), FriendlyName: strp("Carrier")}}},
			},
		}
		res, err := migrateByocTrunks(context.Background(), src, fakeByocDomainSource{}, dst, &fakeByocDomainDest{}, Options{})
		if err != nil {
			t.Fatalf("migrate: %v", err)
		}
		if res.Count(StatusSkipped) != 1 || len(dst.created) != 0 {
			t.Errorf("result=%+v created=%+v", res, dst.created)
		}
	})
	t.Run("resolves policy on page two", func(t *testing.T) {
		src := fakeByocTrunkSource{
			trunks:   []twvoice.VoiceV1ByocTrunk{{FriendlyName: strp("Carrier"), ConnectionPolicySid: strp("NYold"), FromDomainSid: strp("SDold")}},
			policies: []twvoice.VoiceV1ConnectionPolicy{{Sid: strp("NYold"), FriendlyName: strp("Primary")}},
		}
		dst := &fakeByocTrunkDest{
			policyMeta: voiceml.VoiceV1Meta{NextPageURL: strp("https://voiceml.test/v1/ConnectionPolicies?PageToken=p2")},
			policyNext: map[string]*voiceml.VoiceV1ConnectionPolicyList{
				"p2": {ConnectionPolicies: []voiceml.VoiceV1ConnectionPolicy{{Sid: strp("NYnew"), FriendlyName: strp("Primary")}}},
			},
		}
		domainSrc := fakeByocDomainSource{domains: []twapi.ApiV2010SipDomain{{Sid: strp("SDold"), DomainName: strp("acme.sip.twilio.com")}}}
		domainDst := &fakeByocDomainDest{existing: []voiceml.SIPDomain{{Sid: strp("SDnew"), DomainName: strp("acme.vml.voice.tel")}}}
		if _, err := migrateByocTrunks(context.Background(), src, domainSrc, dst, domainDst, Options{}); err != nil {
			t.Fatalf("migrate: %v", err)
		}
		if len(dst.created) != 1 || deref(dst.created[0].ConnectionPolicySid) != "NYnew" || deref(dst.created[0].FromDomainSid) != "SDnew" {
			t.Errorf("created=%+v", dst.created)
		}
	})
}

func TestMigrateByocTrunks_LinksDomainTrunk(t *testing.T) {
	baseSrc := fakeByocTrunkSource{trunks: []twvoice.VoiceV1ByocTrunk{{Sid: strp("BYold"), FriendlyName: strp("Carrier"), FromDomainSid: strp("SDold")}}}
	domainSrc := fakeByocDomainSource{domains: []twapi.ApiV2010SipDomain{{
		Sid: strp("SDold"), DomainName: strp("acme.sip.twilio.com"), ByocTrunkSid: strp("BYold"),
	}}}
	baseDst := &fakeByocTrunkDest{existingTrunks: []voiceml.VoiceV1ByocTrunk{{Sid: strp("BYnew"), FriendlyName: strp("Carrier")}}}

	t.Run("updates domain trunk", func(t *testing.T) {
		domainDst := &fakeByocDomainDest{existing: []voiceml.SIPDomain{{Sid: strp("SDnew"), DomainName: strp("acme.vml.voice.tel")}}}
		res, err := migrateByocTrunks(context.Background(), baseSrc, domainSrc, baseDst, domainDst, Options{})
		if err != nil {
			t.Fatalf("migrate: %v", err)
		}
		if len(domainDst.updatedDomains) != 1 || domainDst.updatedDomains[0] != "SDnew" ||
			deref(domainDst.updates[0].ByocTrunkSid) != "BYnew" {
			t.Errorf("updated=%v %+v", domainDst.updatedDomains, domainDst.updates)
		}
		found := false
		for _, it := range res.Items {
			if it.Status == StatusCreated && strings.Contains(it.ID, "domain acme.vml.voice.tel -> trunk Carrier") {
				found = true
			}
		}
		if !found {
			t.Errorf("link item missing: %+v", res.Items)
		}
	})
	t.Run("already set", func(t *testing.T) {
		domainDst := &fakeByocDomainDest{existing: []voiceml.SIPDomain{{Sid: strp("SDnew"), DomainName: strp("acme.vml.voice.tel"), ByocTrunkSid: strp("BYnew")}}}
		res, err := migrateByocTrunks(context.Background(), baseSrc, domainSrc, baseDst, domainDst, Options{})
		if err != nil {
			t.Fatalf("migrate: %v", err)
		}
		if len(domainDst.updatedDomains) != 0 || res.Count(StatusSkipped) != 2 {
			t.Errorf("updated=%v result=%+v", domainDst.updatedDomains, res)
		}
	})
	t.Run("dry run", func(t *testing.T) {
		domainDst := &fakeByocDomainDest{existing: []voiceml.SIPDomain{{Sid: strp("SDnew"), DomainName: strp("acme.vml.voice.tel")}}}
		res, err := migrateByocTrunks(context.Background(), baseSrc, domainSrc, baseDst, domainDst, Options{DryRun: true})
		if err != nil {
			t.Fatalf("migrate: %v", err)
		}
		if len(domainDst.updatedDomains) != 0 || res.Count(StatusPlanned) < 1 {
			t.Errorf("updated=%v result=%+v", domainDst.updatedDomains, res)
		}
	})
	t.Run("update error", func(t *testing.T) {
		domainDst := &fakeByocDomainDest{existing: []voiceml.SIPDomain{{Sid: strp("SDnew"), DomainName: strp("acme.vml.voice.tel")}}, updateErr: errors.New("boom")}
		res, err := migrateByocTrunks(context.Background(), baseSrc, domainSrc, baseDst, domainDst, Options{})
		if err != nil {
			t.Fatalf("migrate: %v", err)
		}
		if res.Count(StatusFailed) != 1 {
			t.Errorf("result=%+v", res)
		}
	})
	t.Run("domain missing on VoiceML", func(t *testing.T) {
		res, err := migrateByocTrunks(context.Background(), baseSrc, domainSrc, baseDst, &fakeByocDomainDest{}, Options{})
		if err != nil {
			t.Fatalf("migrate: %v", err)
		}
		if res.Count(StatusSkipped) != 2 {
			t.Errorf("result=%+v", res)
		}
	})
	t.Run("Twilio trunk missing", func(t *testing.T) {
		src := fakeByocTrunkSource{trunks: []twvoice.VoiceV1ByocTrunk{{Sid: strp("BYother"), FriendlyName: strp("Other")}}}
		dSrc := fakeByocDomainSource{domains: []twapi.ApiV2010SipDomain{{Sid: strp("SDold"), DomainName: strp("acme.sip.twilio.com"), ByocTrunkSid: strp("BYmissing")}}}
		ddst := &fakeByocDomainDest{existing: []voiceml.SIPDomain{{Sid: strp("SDnew"), DomainName: strp("acme.vml.voice.tel")}}}
		res, err := migrateByocTrunks(context.Background(), src, dSrc, &fakeByocTrunkDest{}, ddst, Options{})
		if err != nil {
			t.Fatalf("migrate: %v", err)
		}
		if res.Count(StatusFailed) != 1 {
			t.Errorf("result=%+v", res)
		}
	})
	t.Run("VoiceML trunk missing", func(t *testing.T) {
		dst := &fakeByocTrunkDest{createErr: errors.New("boom")}
		ddst := &fakeByocDomainDest{existing: []voiceml.SIPDomain{{Sid: strp("SDnew"), DomainName: strp("acme.vml.voice.tel")}}}
		res, err := migrateByocTrunks(context.Background(), baseSrc, domainSrc, dst, ddst, Options{})
		if err != nil {
			t.Fatalf("migrate: %v", err)
		}
		// One failed trunk and one failed domain link.
		if res.Count(StatusFailed) != 2 {
			t.Errorf("result=%+v", res)
		}
	})
}

func TestLinkDomainTrunks_ListErrors(t *testing.T) {
	if err := linkDomainTrunks(context.Background(), fakeByocDomainSource{err: errors.New("x")}, &fakeByocDomainDest{}, nil, nil, Options{}, &Result{}); err == nil {
		t.Error("expected source domain error")
	}
	if err := linkDomainTrunks(context.Background(), fakeByocDomainSource{}, &fakeByocDomainDest{err: errors.New("x")}, nil, nil, Options{}, &Result{}); err == nil {
		t.Error("expected destination domain error")
	}
}

type secondCallDomainSource struct {
	fakeByocDomainSource
	calls int
}

func (f *secondCallDomainSource) ListSipDomain(p *twapi.ListSipDomainParams) ([]twapi.ApiV2010SipDomain, error) {
	f.calls++
	if f.calls == 2 {
		return nil, errors.New("second list failed")
	}
	return f.fakeByocDomainSource.ListSipDomain(p)
}

func TestMigrateByocTrunks_PropagatesDomainLinkError(t *testing.T) {
	src := fakeByocTrunkSource{trunks: []twvoice.VoiceV1ByocTrunk{{FriendlyName: strp("Carrier")}}}
	domainSrc := &secondCallDomainSource{}
	if _, err := migrateByocTrunks(context.Background(), src, domainSrc, &fakeByocTrunkDest{}, &fakeByocDomainDest{}, Options{}); err == nil {
		t.Error("expected link domain list failure")
	}
}

func TestAllByocDomains_Pages(t *testing.T) {
	const path = "/2010-04-01/Accounts/AC00000000000000000000000000abcd/SIP/Domains.json"
	rt := appRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.Query().Get("PageToken") == "p2" {
			return appJSONResponse(req, http.StatusOK, `{"domains":[{"sid":"SD2","domain_name":"two.vml.voice.tel"}]}`), nil
		}
		return appJSONResponse(req, http.StatusOK, `{"domains":[{"sid":"SD1","domain_name":"one.vml.voice.tel"}],"next_page_uri":"https://voiceml.test`+path+`?PageToken=p2"}`), nil
	})
	client := newSIPTestClient(t, rt)
	got, err := allByocDomains(context.Background(), client.SIP.Domains, voiceml.ListSIPParams{})
	if err != nil || len(got) != 2 {
		t.Errorf("got=%+v err=%v", got, err)
	}
}
