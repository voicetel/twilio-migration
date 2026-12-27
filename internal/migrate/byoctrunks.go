package migrate

import (
	"context"
	"fmt"
	"net/url"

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
// run after connection-policies (G2) and sip-trunking.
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
	have := make(map[string]bool, len(existingTrunks))
	newTrunkSIDByName := make(map[string]string, len(existingTrunks))
	for _, t := range existingTrunks {
		name := deref(t.FriendlyName)
		have[name] = true
		newTrunkSIDByName[name] = deref(t.Sid)
	}

	newPolicySIDByOldSID, err := byocConnectionPolicySIDMap(ctx, src, dst)
	if err != nil {
		return res, err
	}
	newDomainSIDByOldSID, err := byocDomainSIDMap(ctx, domainSrc, domainDst)
	if err != nil {
		return res, err
	}

	for _, t := range trunks {
		name := deref(t.FriendlyName)
		item := ItemResult{ID: name}

		switch {
		case name == "":
			item.Status = StatusFailed
			item.Detail = "source BYOC trunk has no friendly_name"
		case have[name]:
			item.Status = StatusSkipped
			item.Detail = "already present on VoiceML"
		case opts.DryRun:
			item.Status = StatusPlanned
		default:
			params := voiceml.CreateVoiceV1ByocTrunkParams{
				FriendlyName:         t.FriendlyName,
				VoiceURL:             t.VoiceUrl,
				VoiceMethod:          t.VoiceMethod,
				VoiceFallbackURL:     t.VoiceFallbackUrl,
				VoiceFallbackMethod:  t.VoiceFallbackMethod,
				StatusCallbackURL:    t.StatusCallbackUrl,
				StatusCallbackMethod: t.StatusCallbackMethod,
				CnamLookupEnabled:    t.CnamLookupEnabled,
			}

			if oldSID := deref(t.ConnectionPolicySid); oldSID != "" {
				newSID, ok := newPolicySIDByOldSID[oldSID]
				if !ok {
					item.Status = StatusFailed
					item.Detail = "no migrated connection policy for source SID " + oldSID
					res.Items = append(res.Items, item)
					continue
				}
				params.ConnectionPolicySid = &newSID
			}

			if oldSID := deref(t.FromDomainSid); oldSID != "" {
				newSID, ok := newDomainSIDByOldSID[oldSID]
				if !ok {
					item.Status = StatusFailed
					item.Detail = "no migrated SIP domain for source SID " + oldSID
					res.Items = append(res.Items, item)
					continue
				}
				params.FromDomainSid = &newSID
			}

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

		domain, domainOK := domainByName[domainName]
		switch {
		case !domainOK:
			res.Items = append(res.Items, ItemResult{ID: id, Status: StatusSkipped, Detail: "domain not present on VoiceML"})
			continue
		case trunkName == "":
			res.Items = append(res.Items, ItemResult{ID: id, Status: StatusFailed, Detail: "no Twilio BYOC trunk for source SID " + oldTrunkSID})
			continue
		}
		newTrunkSID, trunkOK := newTrunkSIDByName[trunkName]
		if !trunkOK {
			res.Items = append(res.Items, ItemResult{ID: id, Status: StatusFailed, Detail: "no migrated BYOC trunk named " + trunkName})
			continue
		}
		if deref(domain.ByocTrunkSid) == newTrunkSID {
			res.Items = append(res.Items, ItemResult{ID: id, Status: StatusSkipped, Detail: "already set"})
			continue
		}
		if opts.DryRun {
			res.Items = append(res.Items, ItemResult{ID: id, Status: StatusPlanned})
			continue
		}
		if _, uErr := domainDst.Update(ctx, deref(domain.Sid), voiceml.UpdateSIPDomainParams{ByocTrunkSid: &newTrunkSID}); uErr != nil {
			res.Items = append(res.Items, ItemResult{ID: id, Status: StatusFailed, Detail: uErr.Error()})
		} else {
			res.Items = append(res.Items, ItemResult{ID: id, Status: StatusCreated})
		}
	}
	return nil
}

// nextVoiceV1Page extracts the PageToken cursor from a /v1 list's
// meta.next_page_url.
func nextVoiceV1Page(meta voiceml.VoiceV1Meta) (voiceml.V1PageParams, bool, error) {
	if meta.NextPageURL == nil || *meta.NextPageURL == "" {
		return voiceml.V1PageParams{}, false, nil
	}
	u, err := url.Parse(*meta.NextPageURL)
	if err != nil {
		return voiceml.V1PageParams{}, false, err
	}
	token := u.Query().Get("PageToken")
	if token == "" {
		return voiceml.V1PageParams{}, false, fmt.Errorf("next page URL %q has no PageToken", *meta.NextPageURL)
	}
	return voiceml.V1PageParams{PageToken: &token}, true, nil
}

func listVoiceV1Pages[P any, T any](
	fetch func(params voiceml.V1PageParams) (P, error),
	meta func(P) voiceml.VoiceV1Meta,
	items func(P) []T,
) ([]T, error) {
	var out []T
	params := voiceml.V1PageParams{}
	for {
		page, err := fetch(params)
		if err != nil {
			return nil, err
		}
		out = append(out, items(page)...)
		next, ok, err := nextVoiceV1Page(meta(page))
		if err != nil {
			return nil, err
		}
		if !ok {
			return out, nil
		}
		params = next
	}
}

func allByocTrunks(ctx context.Context, dst byocTrunkDest) ([]voiceml.VoiceV1ByocTrunk, error) {
	return listVoiceV1Pages(
		func(params voiceml.V1PageParams) (*voiceml.VoiceV1ByocTrunkList, error) {
			return dst.ListByocTrunks(ctx, params)
		},
		func(page *voiceml.VoiceV1ByocTrunkList) voiceml.VoiceV1Meta { return page.Meta },
		func(page *voiceml.VoiceV1ByocTrunkList) []voiceml.VoiceV1ByocTrunk { return page.ByocTrunks },
	)
}

func allByocConnectionPolicies(ctx context.Context, dst byocTrunkDest) ([]voiceml.VoiceV1ConnectionPolicy, error) {
	return listVoiceV1Pages(
		func(params voiceml.V1PageParams) (*voiceml.VoiceV1ConnectionPolicyList, error) {
			return dst.ListConnectionPolicies(ctx, params)
		},
		func(page *voiceml.VoiceV1ConnectionPolicyList) voiceml.VoiceV1Meta { return page.Meta },
		func(page *voiceml.VoiceV1ConnectionPolicyList) []voiceml.VoiceV1ConnectionPolicy {
			return page.ConnectionPolicies
		},
	)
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
// new (VoiceML) ones by bridging through the friendly name they share.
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
	for _, p := range twilioPolicies {
		if newSID, ok := newSIDByName[deref(p.FriendlyName)]; ok {
			newSIDByOldSID[deref(p.Sid)] = newSID
		}
	}
	return newSIDByOldSID, nil
}

// byocDomainSIDMap resolves old (Twilio) SIP domain SIDs to new (VoiceML)
// ones by bridging through the translated domain name they share.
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
		if newSID, ok := newSIDByName[voiceMLDomainName(deref(d.DomainName))]; ok {
			newSIDByOldSID[deref(d.Sid)] = newSID
		}
	}
	return newSIDByOldSID, nil
}
