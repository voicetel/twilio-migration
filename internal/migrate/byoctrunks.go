package migrate

import (
	"context"
	"errors"
	"fmt"

	twapi "github.com/twilio/twilio-go/rest/api/v2010"
	twvoice "github.com/twilio/twilio-go/rest/voice/v1"
	voiceml "github.com/voicetel/voiceml-go-sdk"
)

// byocTrunkSource is the slice of twilio-go used to read BYOC Trunks and the
// Connection Policies they reference (for SID→friendly-name resolution).
type byocTrunkSource interface {
	ListByocTrunk(params *twvoice.ListByocTrunkParams) ([]twvoice.VoiceV1ByocTrunk, error)
	ListConnectionPolicy(params *twvoice.ListConnectionPolicyParams) ([]twvoice.VoiceV1ConnectionPolicy, error)
}

// byocDomainSource is the slice of twilio-go used to resolve a BYOC Trunk's
// FromDomainSid to a domain name.
type byocDomainSource interface {
	ListSipDomain(params *twapi.ListSipDomainParams) ([]twapi.ApiV2010SipDomain, error)
}

// byocTrunkDest is the slice of voiceml-go-sdk used to read/write BYOC Trunks
// and to look up the (already-migrated) Connection Policies they reference.
type byocTrunkDest interface {
	ListByocTrunks(ctx context.Context, params voiceml.V1PageParams) (*voiceml.VoiceV1ByocTrunkList, error)
	CreateByocTrunk(ctx context.Context, params voiceml.CreateVoiceV1ByocTrunkParams) (*voiceml.VoiceV1ByocTrunk, error)
	ListConnectionPolicies(ctx context.Context, params voiceml.V1PageParams) (*voiceml.VoiceV1ConnectionPolicyList, error)
}

// byocDomainDest is the slice of voiceml-go-sdk used to look up and update the
// (already-migrated) SIP domains a BYOC Trunk's FromDomainSid references.
type byocDomainDest interface {
	List(ctx context.Context, params voiceml.ListSIPParams) (*voiceml.SIPDomainList, error)
	Update(ctx context.Context, domainSid string, params voiceml.UpdateSIPDomainParams) (*voiceml.SIPDomain, error)
}

// ByocTrunks migrates Voice v1 BYOC (Bring Your Own Carrier) Trunks.
// Idempotent by friendly name. References a Connection Policy and,
// optionally, a SIP Domain — both are re-pointed at the corresponding
// already-migrated VoiceML resource (resolved by friendly name / translated
// domain name, since the source SIDs are meaningless on VoiceML). After the
// trunks exist, each migrated SIP domain whose Twilio counterpart names a BYOC
// trunk gets that trunk's VoiceML SID via SIP.Domains.Update. Must therefore
// run after connection-policies and sip-trunking.
//
// A trunk whose name another has, on either side, is reported as failed, and so
// are the links of domains to it.
type ByocTrunks struct{}

// Name implements Migrator.
func (ByocTrunks) Name() string { return "byoc-trunks" }

// Migrate implements Migrator.
func (ByocTrunks) Migrate(ctx context.Context, c *Clients, opts Options) (Result, error) {
	return migrateByocTrunks(ctx, c.TwilioVoice, c.Twilio, c.VoiceML.VoiceV1, c.VoiceML.SIP.Domains, opts)
}

func migrateByocTrunks(ctx context.Context, src byocTrunkSource, domainSrc byocDomainSource, dst byocTrunkDest, domainDst byocDomainDest, opts Options) (Result, error) {
	res := Result{Resource: "byoc-trunks"}

	trunks, err := src.ListByocTrunk(&twvoice.ListByocTrunkParams{})
	if err != nil {
		return res, fmt.Errorf("list Twilio BYOC trunks: %w", err)
	}

	existingTrunks, err := allByocTrunks(ctx, dst)
	if err != nil {
		return res, fmt.Errorf("list VoiceML BYOC trunks: %w", err)
	}
	have := make(map[string]string, len(existingTrunks))
	for _, t := range existingTrunks {
		have[voiceMLTrunkName(t)] = deref(t.Sid)
	}
	shared := sharedNames(trunks, twilioTrunkName)
	sharedOnVoiceML := sharedNames(existingTrunks, voiceMLTrunkName)

	newPolicySIDByOldSID, err := byocConnectionPolicySIDMap(ctx, src, dst)
	if err != nil {
		return res, err
	}
	newDomainSIDByOldSID, err := byocDomainSIDMap(ctx, domainSrc, domainDst)
	if err != nil {
		return res, err
	}

	// The trunks that domains can be linked to; "" when a dry run plans one.
	newTrunkSIDByName := make(map[string]string, len(trunks))
	for _, t := range trunks {
		name := deref(t.FriendlyName)
		params, refErr := byocTrunkParams(t, newPolicySIDByOldSID, newDomainSIDByOldSID, opts)
		item := ItemResult{ID: name}

		switch {
		case name == "":
			item.Status = StatusFailed
			item.Detail = "source BYOC trunk has no friendly_name"
		case shared[name]:
			item.Status = StatusFailed
			item.Detail = sharedNameDetail
		case sharedOnVoiceML[name]:
			item.Status = StatusFailed
			item.Detail = sharedOnVoiceMLDetail
		case hasKey(have, name):
			item.Status = StatusSkipped
			item.Detail = "already present on VoiceML"
			newTrunkSIDByName[name] = have[name]
		case refErr != nil:
			item.Status = StatusFailed
			item.Detail = refErr.Error()
		case opts.DryRun:
			item.Status = StatusPlanned
			newTrunkSIDByName[name] = ""
		default:
			if created, cErr := dst.CreateByocTrunk(ctx, params); cErr != nil {
				item.Status = StatusFailed
				item.Detail = cErr.Error()
			} else {
				item.Status = StatusCreated
				newTrunkSIDByName[name] = deref(created.Sid)
			}
		}

		res.Items = append(res.Items, item)
	}

	if err := linkDomainTrunks(ctx, domainSrc, domainDst, trunks, newTrunkSIDByName, opts, &res); err != nil {
		return res, err
	}

	return res, nil
}

func hasKey(m map[string]string, key string) bool {
	_, ok := m[key]
	return ok
}

func twilioTrunkName(t twvoice.VoiceV1ByocTrunk) string { return deref(t.FriendlyName) }

func voiceMLTrunkName(t voiceml.VoiceV1ByocTrunk) string { return deref(t.FriendlyName) }

// byocTrunkParams maps a Twilio trunk onto VoiceML's create body, re-pointing
// its policy and domain. An error says which of them has no counterpart.
func byocTrunkParams(t twvoice.VoiceV1ByocTrunk, policies, domains map[string]string, opts Options) (voiceml.CreateVoiceV1ByocTrunkParams, error) {
	policy, policyErr := bridgedSID(policies, "connection policy", t.ConnectionPolicySid, opts)
	domain, domainErr := bridgedSID(domains, "SIP domain", t.FromDomainSid, opts)
	return voiceml.CreateVoiceV1ByocTrunkParams{
		FriendlyName:         t.FriendlyName,
		VoiceURL:             t.VoiceUrl,
		VoiceMethod:          t.VoiceMethod,
		VoiceFallbackURL:     t.VoiceFallbackUrl,
		VoiceFallbackMethod:  t.VoiceFallbackMethod,
		StatusCallbackURL:    t.StatusCallbackUrl,
		StatusCallbackMethod: t.StatusCallbackMethod,
		CnamLookupEnabled:    t.CnamLookupEnabled,
		ConnectionPolicySid:  nonEmpty(&policy),
		FromDomainSid:        nonEmpty(&domain),
	}, errors.Join(policyErr, domainErr)
}

// bridgedSID looks up the VoiceML SID for a reference to something on Twilio.
// An unset reference gives "". The bridge has no entry for what cannot be
// matched, and "" for what is only yet to be migrated, which is good enough for
// a dry run: a full run migrates it first.
func bridgedSID(bridge map[string]string, what string, oldSID *string, opts Options) (string, error) {
	old := deref(oldSID)
	if old == "" {
		return "", nil
	}
	newSID, ok := bridge[old]
	if !ok || newSID == "" && !opts.DryRun {
		return "", fmt.Errorf("no migrated %s for source SID %s", what, old)
	}
	return newSID, nil
}

// linkDomainTrunks sets each migrated SIP domain's ByocTrunkSid from the trunk
// its Twilio counterpart names. It resolves the old domain/trunk SIDs by name
// so both sides map to their VoiceML resources.
func linkDomainTrunks(ctx context.Context, domainSrc byocDomainSource, domainDst byocDomainDest, twilioTrunks []twvoice.VoiceV1ByocTrunk, newTrunkSIDByName map[string]string, opts Options, res *Result) error {
	twilioDomains, err := domainSrc.ListSipDomain(&twapi.ListSipDomainParams{})
	if err != nil {
		return fmt.Errorf("list Twilio SIP domains for trunk links: %w", err)
	}
	voicemlDomains, err := allByocDomains(ctx, domainDst, voiceml.ListSIPParams{})
	if err != nil {
		return fmt.Errorf("list VoiceML SIP domains for trunk links: %w", err)
	}

	trunkNameByOldSID := make(map[string]string, len(twilioTrunks))
	for _, t := range twilioTrunks {
		trunkNameByOldSID[deref(t.Sid)] = deref(t.FriendlyName)
	}
	domainByName := make(map[string]voiceml.SIPDomain, len(voicemlDomains))
	for _, d := range voicemlDomains {
		domainByName[voiceMLDomainName(deref(d.DomainName))] = d
	}

	for _, d := range twilioDomains {
		oldTrunkSID := deref(d.ByocTrunkSid)
		if oldTrunkSID == "" {
			continue
		}
		domainName := voiceMLDomainName(deref(d.DomainName))
		trunkName := trunkNameByOldSID[oldTrunkSID]
		id := "domain " + domainName + " -> trunk " + trunkName
		if trunkName == "" {
			id = "domain " + domainName + " -> trunk " + oldTrunkSID
		}

		item := ItemResult{ID: id}
		newTrunkSID, trunkOK := newTrunkSIDByName[trunkName]
		domain, domainOK := domainByName[domainName]
		switch {
		case trunkName == "":
			item.Status, item.Detail = StatusFailed, "no Twilio BYOC trunk for source SID "+oldTrunkSID
		case !trunkOK:
			item.Status, item.Detail = StatusFailed, "no migrated BYOC trunk named "+trunkName
		case !domainOK && !opts.DryRun:
			item.Status, item.Detail = StatusFailed, "domain is not on VoiceML; migrate sip-trunking first"
		case newTrunkSID != "" && deref(domain.ByocTrunkSid) == newTrunkSID:
			item.Status, item.Detail = StatusSkipped, "already set"
		case opts.DryRun:
			item.Status = StatusPlanned
		default:
			if _, uErr := domainDst.Update(ctx, deref(domain.Sid), voiceml.UpdateSIPDomainParams{ByocTrunkSid: &newTrunkSID}); uErr != nil {
				item.Status, item.Detail = StatusFailed, uErr.Error()
			} else {
				item.Status = StatusCreated
			}
		}
		res.Items = append(res.Items, item)
	}
	return nil
}

func allByocTrunks(ctx context.Context, dst byocTrunkDest) ([]voiceml.VoiceV1ByocTrunk, error) {
	return listAllVoiceV1(ctx, func(ctx context.Context, params voiceml.V1PageParams) ([]voiceml.VoiceV1ByocTrunk, voiceml.VoiceV1Meta, error) {
		page, err := dst.ListByocTrunks(ctx, params)
		if err != nil {
			return nil, voiceml.VoiceV1Meta{}, err
		}
		return page.ByocTrunks, page.Meta, nil
	})
}

func allByocConnectionPolicies(ctx context.Context, dst byocTrunkDest) ([]voiceml.VoiceV1ConnectionPolicy, error) {
	return listAllVoiceV1(ctx, func(ctx context.Context, params voiceml.V1PageParams) ([]voiceml.VoiceV1ConnectionPolicy, voiceml.VoiceV1Meta, error) {
		page, err := dst.ListConnectionPolicies(ctx, params)
		if err != nil {
			return nil, voiceml.VoiceV1Meta{}, err
		}
		return page.ConnectionPolicies, page.Meta, nil
	})
}

type byocDomainIterator interface {
	Iterate(ctx context.Context, params voiceml.ListSIPParams) *voiceml.Pager[voiceml.SIPDomain]
}

func allByocDomains(ctx context.Context, dst byocDomainDest, params voiceml.ListSIPParams) ([]voiceml.SIPDomain, error) {
	if it, ok := dst.(byocDomainIterator); ok {
		return collectPager(it.Iterate(ctx, params))
	}
	page, err := dst.List(ctx, params)
	if err != nil {
		return nil, err
	}
	return page.Domains, nil
}

// byocConnectionPolicySIDMap resolves old (Twilio) connection policy SIDs to
// new (VoiceML) ones by bridging through the friendly name they share. See
// bridgedSID for what the map says about the others.
func byocConnectionPolicySIDMap(ctx context.Context, src byocTrunkSource, dst byocTrunkDest) (map[string]string, error) {
	twilioPolicies, err := src.ListConnectionPolicy(&twvoice.ListConnectionPolicyParams{})
	if err != nil {
		return nil, fmt.Errorf("list Twilio connection policies: %w", err)
	}
	voicemlPolicies, err := allByocConnectionPolicies(ctx, dst)
	if err != nil {
		return nil, fmt.Errorf("list VoiceML connection policies: %w", err)
	}

	newSIDByName := make(map[string]string, len(voicemlPolicies))
	for _, p := range voicemlPolicies {
		newSIDByName[deref(p.FriendlyName)] = deref(p.Sid)
	}

	newSIDByOldSID := make(map[string]string, len(twilioPolicies))
	shared := sharedNames(twilioPolicies, twilioPolicyName)
	sharedOnVoiceML := sharedNames(voicemlPolicies, voiceMLPolicyName)
	for _, p := range twilioPolicies {
		if name := twilioPolicyName(p); name != "" && !shared[name] && !sharedOnVoiceML[name] {
			newSIDByOldSID[deref(p.Sid)] = newSIDByName[name]
		}
	}
	return newSIDByOldSID, nil
}

// byocDomainSIDMap resolves old (Twilio) SIP domain SIDs to new (VoiceML)
// ones by bridging through the translated domain name they share. See
// bridgedSID for what the map says about the others.
func byocDomainSIDMap(ctx context.Context, src byocDomainSource, dst byocDomainDest) (map[string]string, error) {
	twilioDomains, err := src.ListSipDomain(&twapi.ListSipDomainParams{})
	if err != nil {
		return nil, fmt.Errorf("list Twilio SIP domains: %w", err)
	}
	voicemlDomains, err := allByocDomains(ctx, dst, voiceml.ListSIPParams{})
	if err != nil {
		return nil, fmt.Errorf("list VoiceML SIP domains: %w", err)
	}

	newSIDByName := make(map[string]string, len(voicemlDomains))
	for _, d := range voicemlDomains {
		newSIDByName[voiceMLDomainName(deref(d.DomainName))] = deref(d.Sid)
	}

	newSIDByOldSID := make(map[string]string, len(twilioDomains))
	for _, d := range twilioDomains {
		newSIDByOldSID[deref(d.Sid)] = newSIDByName[voiceMLDomainName(deref(d.DomainName))]
	}
	return newSIDByOldSID, nil
}
