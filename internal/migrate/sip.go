package migrate

import (
	"context"
	"errors"
	"fmt"

	twapi "github.com/twilio/twilio-go/rest/api/v2010"
	voiceml "github.com/voicetel/voiceml-go-sdk"
)

// sipSource is the slice of twilio-go used to read SIP trunking config.
type sipSource interface {
	ListSipDomain(params *twapi.ListSipDomainParams) ([]twapi.ApiV2010SipDomain, error)
	ListSipCredentialList(params *twapi.ListSipCredentialListParams) ([]twapi.ApiV2010SipCredentialList, error)
	ListSipCredential(credentialListSid string, params *twapi.ListSipCredentialParams) ([]twapi.ApiV2010SipCredential, error)
	ListSipIpAccessControlList(params *twapi.ListSipIpAccessControlListParams) ([]twapi.ApiV2010SipIpAccessControlList, error)
	ListSipIpAddress(ipAccessControlListSid string, params *twapi.ListSipIpAddressParams) ([]twapi.ApiV2010SipIpAddress, error)
	ListSipCredentialListMapping(domainSid string, params *twapi.ListSipCredentialListMappingParams) ([]twapi.ApiV2010SipCredentialListMapping, error)
	ListSipIpAccessControlListMapping(domainSid string, params *twapi.ListSipIpAccessControlListMappingParams) ([]twapi.ApiV2010SipIpAccessControlListMapping, error)
	ListSipAuthCallsCredentialListMapping(domainSid string, params *twapi.ListSipAuthCallsCredentialListMappingParams) ([]twapi.ApiV2010SipAuthCallsCredentialListMapping, error)
	ListSipAuthCallsIpAccessControlListMapping(domainSid string, params *twapi.ListSipAuthCallsIpAccessControlListMappingParams) ([]twapi.ApiV2010SipAuthCallsIpAccessControlListMapping, error)
	ListSipAuthRegistrationsCredentialListMapping(domainSid string, params *twapi.ListSipAuthRegistrationsCredentialListMappingParams) ([]twapi.ApiV2010SipAuthRegistrationsCredentialListMapping, error)
}

type sipDomainsDest interface {
	List(ctx context.Context, params voiceml.ListSIPParams) (*voiceml.SIPDomainList, error)
	Create(ctx context.Context, params voiceml.CreateSIPDomainParams) (*voiceml.SIPDomain, error)
	ListCredentialListMappings(ctx context.Context, domainSid string, params voiceml.ListPageParams) (*voiceml.SIPCredentialListMappingList, error)
	CreateCredentialListMapping(ctx context.Context, domainSid string, params voiceml.CreateSIPCredentialListMappingParams) (*voiceml.SIPDomainMapping, error)
	ListIpAccessControlListMappings(ctx context.Context, domainSid string, params voiceml.ListPageParams) (*voiceml.SIPIpAccessControlListMappingList, error)
	CreateIpAccessControlListMapping(ctx context.Context, domainSid string, params voiceml.CreateSIPIpAccessControlListMappingParams) (*voiceml.SIPDomainMapping, error)
	ListAuthRegistrationsCredentialListMappings(ctx context.Context, domainSid string, params voiceml.ListPageParams) (*voiceml.SIPAuthDomainMappingList, error)
	CreateAuthRegistrationsCredentialListMapping(ctx context.Context, domainSid string, params voiceml.CreateSIPCredentialListMappingParams) (*voiceml.SIPAuthDomainMapping, error)
}

type sipCredListsDest interface {
	List(ctx context.Context, params voiceml.ListSIPParams) (*voiceml.SIPCredentialListList, error)
	Create(ctx context.Context, params voiceml.CreateSIPCredentialListParams) (*voiceml.SIPCredentialList, error)
	ListCredentials(ctx context.Context, credentialListSid string, params voiceml.ListPageParams) (*voiceml.SIPCredentialPage, error)
	CreateCredential(ctx context.Context, credentialListSid string, params voiceml.CreateSIPCredentialParams) (*voiceml.SIPCredential, error)
}

type sipACLsDest interface {
	List(ctx context.Context, params voiceml.ListSIPParams) (*voiceml.SIPIpAccessControlListList, error)
	Create(ctx context.Context, params voiceml.CreateSIPIpAccessControlListParams) (*voiceml.SIPIpAccessControlList, error)
	ListIpAddresses(ctx context.Context, aclSid string, params voiceml.ListSIPParams) (*voiceml.SIPIpAddressList, error)
	CreateIpAddress(ctx context.Context, aclSid string, params voiceml.CreateSIPIpAddressParams) (*voiceml.SIPIpAddress, error)
}

// sipPager follows the SDK pagination links for mapping lists, which do not
// expose Iterate. The real *voiceml.Client implements it.
type sipPager interface {
	NextPage(ctx context.Context, current voiceml.PageLinks, next any) (bool, error)
}

// SIP migrates the full SIP-trunking graph: credential lists (+ credentials),
// IP access control lists (+ IP addresses), domains, and the domain↔list and
// domain↔ACL mappings that bind them, including Auth/Registrations credential
// list mappings (the only mapping that lets a device register on VoiceML).
//
// CREDENTIAL PASSWORDS ARE NEVER COPIED. Twilio does not expose a credential's
// password, so this tool cannot read it. Each migrated credential is created on
// VoiceML with a brand-new, freshly generated password, which is reported so
// the operator can redistribute it to devices. Nothing device-side keeps
// working until the new password is distributed.
//
// Twilio domain names are translated from <label>.sip[.<edge>].twilio.com to
// <label>.vml.voice.tel before create and exists checks. VoiceML's domain
// TransferCallerId, TransferMode, Recording and MessageWaiting settings are
// extensions with no Twilio source; Twilio's AuthType, ApiVersion, Sid, Uri and
// subresource metadata have no create destination. ByocTrunkSid is linked
// later by the byoc-trunks migrator (#15). ACL IP entries whose Twilio friendly
// name is empty use the IP address itself as FriendlyName, which VoiceML
// requires to be non-empty.
type SIP struct{}

// Name implements Migrator.
func (SIP) Name() string { return "sip-trunking" }

// Migrate implements Migrator.
func (SIP) Migrate(ctx context.Context, c *Clients, opts Options) (Result, error) {
	return migrateSIP(ctx, c.Twilio, c.VoiceML.SIP.Domains, c.VoiceML.SIP.CredentialLists, c.VoiceML.SIP.IpAccessControlLists, c.VoiceML, c.Twilio, c.VoiceML.IncomingPhoneNumbers, opts)
}

// sipRun carries the shared state for one SIP migration: the accumulating
// result, the source/dest handles, and the source-list-SID→VoiceML-list-SID maps
// used to re-point domain mappings at the matching VoiceML resources.
type sipRun struct {
	ctx       context.Context
	src       sipSource
	domains   sipDomainsDest
	credLists sipCredListsDest
	acls      sipACLsDest
	pager     sipPager
	phoneSrc  phoneSource
	phoneDst  phoneDest
	opts      Options
	res       *Result

	// The VoiceML SID is "" for what a dry run only plans.
	credListSIDByOldSID map[string]string // Twilio cred-list SID → VoiceML cred-list SID
	aclSIDByOldSID      map[string]string // Twilio ACL SID → VoiceML ACL SID
	domainBySID         map[string]string // VoiceML domain name → new VoiceML domain SID
}

func migrateSIP(ctx context.Context, src sipSource, domains sipDomainsDest, credLists sipCredListsDest, acls sipACLsDest, pager sipPager, phoneSrc phoneSource, phoneDst phoneDest, opts Options) (Result, error) {
	res := Result{Resource: "sip-trunking"}
	r := &sipRun{
		ctx: ctx, src: src, domains: domains, credLists: credLists, acls: acls, pager: pager,
		phoneSrc: phoneSrc, phoneDst: phoneDst, opts: opts, res: &res,
		credListSIDByOldSID: map[string]string{},
		aclSIDByOldSID:      map[string]string{},
		domainBySID:         map[string]string{},
	}

	if err := r.migrateCredentialLists(); err != nil {
		return res, err
	}
	if err := r.migrateAccessControlLists(); err != nil {
		return res, err
	}
	if err := r.migrateDomains(); err != nil {
		return res, err
	}
	if err := r.migrateMappings(); err != nil {
		return res, err
	}

	return res, nil
}

func (r *sipRun) add(id string, status ItemStatus, detail string) {
	r.res.Items = append(r.res.Items, ItemResult{ID: id, Status: status, Detail: detail})
}

// migrateCredentialLists creates each credential list (matched by friendly
// name against queues of pre-existing VoiceML lists so duplicate friendly
// names pair 1-to-1), records the source SID→VoiceML SID map, then migrates
// each list's credentials with freshly generated passwords.
func (r *sipRun) migrateCredentialLists() error {
	lists, err := r.src.ListSipCredentialList(&twapi.ListSipCredentialListParams{})
	if err != nil {
		return fmt.Errorf("list Twilio SIP credential lists: %w", err)
	}
	existing, err := allSIPCredentialLists(r.ctx, r.credLists, voiceml.ListSIPParams{})
	if err != nil {
		return fmt.Errorf("list VoiceML SIP credential lists: %w", err)
	}
	availByName := make(map[string][]string, len(existing))
	for _, l := range existing {
		name := deref(l.FriendlyName)
		availByName[name] = append(availByName[name], deref(l.Sid))
	}

	for _, l := range lists {
		name := deref(l.FriendlyName)
		newSID := popQueuedSID(availByName, name)
		switch {
		case name == "":
			r.add("credential-list", StatusFailed, "source credential list has no friendly_name")
			continue
		case newSID != "":
			r.add("credential-list "+name, StatusSkipped, "already present on VoiceML")
		case r.opts.DryRun:
			r.add("credential-list "+name, StatusPlanned, "")
		default:
			created, cErr := r.credLists.Create(r.ctx, voiceml.CreateSIPCredentialListParams{FriendlyName: name})
			if cErr != nil {
				r.add("credential-list "+name, StatusFailed, cErr.Error())
				continue
			}
			newSID = deref(created.Sid)
			r.add("credential-list "+name, StatusCreated, "")
		}

		// Migrate the credentials in this Twilio list into the corresponding
		// VoiceML list, which has no SID yet when a dry run plans it.
		if newSID != "" || r.opts.DryRun {
			if oldSID := deref(l.Sid); oldSID != "" {
				r.credListSIDByOldSID[oldSID] = newSID
			}
			if err := r.migrateCredentials(deref(l.Sid), name, newSID); err != nil {
				return err
			}
		}
	}

	return nil
}

func popQueuedSID(queues map[string][]string, name string) string {
	q := queues[name]
	if len(q) == 0 {
		return ""
	}
	queues[name] = q[1:]
	return q[0]
}

// migrateCredentials copies the usernames from a Twilio credential list into the
// VoiceML list, minting a NEW password for each (Twilio never returns the
// original). Idempotent by username. The generated password is reported.
func (r *sipRun) migrateCredentials(twilioListSid, twilioListLabel, voicemlListSid string) error {
	creds, err := r.src.ListSipCredential(twilioListSid, &twapi.ListSipCredentialParams{})
	if err != nil {
		return fmt.Errorf("list Twilio SIP credentials for %s: %w", twilioListLabel, err)
	}
	existing, err := allSIPCredentials(r.ctx, r.credLists, voicemlListSid, voiceml.ListPageParams{})
	if err != nil {
		return fmt.Errorf("list VoiceML SIP credentials: %w", err)
	}
	have := make(map[string]bool, len(existing))
	for _, c := range existing {
		have[deref(c.Username)] = true
	}

	for _, cr := range creds {
		username := deref(cr.Username)
		id := "credential " + username + " (" + twilioListLabel + ")"
		switch {
		case username == "":
			r.add(id, StatusFailed, "source credential has no username")
		case have[username]:
			r.add(id, StatusSkipped, "already present on VoiceML")
		case r.opts.DryRun:
			r.add(id, StatusPlanned, "password will be generated (Twilio does not expose the original)")
		case r.ctx.Err() != nil:
			// Nothing is sent any more, so there is no password to report.
			r.add(id, StatusFailed, r.ctx.Err().Error())
		default:
			pw, gErr := generatePassword()
			if gErr != nil {
				r.add(id, StatusFailed, gErr.Error())
				continue
			}
			if _, cErr := r.credLists.CreateCredential(r.ctx, voicemlListSid, voiceml.CreateSIPCredentialParams{
				Username: username,
				Password: pw,
			}); cErr != nil {
				r.add(id, StatusFailed, credentialErrorDetail(cErr, pw))
				continue
			}
			r.add(id, StatusCreated, "NEW generated password (redistribute to device): "+pw)
		}
	}

	return nil
}

// credentialErrorDetail explains a credential that was not created for certain.
// Without an answer from the API (connection lost, run interrupted) VoiceML may
// have stored it all the same. Later runs would then skip it, so this is the
// only chance to learn its password.
func credentialErrorDetail(err error, password string) string {
	if refusedByVoiceML(err) {
		return err.Error()
	}
	return err.Error() + "; the credential may have been created all the same, with this NEW generated password: " + password
}

// migrateAccessControlLists creates each IP ACL (matched by friendly name
// against queues of pre-existing VoiceML ACLs so duplicate friendly names pair
// 1-to-1), records the source SID→VoiceML SID map, then migrates each ACL's IP
// addresses.
func (r *sipRun) migrateAccessControlLists() error {
	acls, err := r.src.ListSipIpAccessControlList(&twapi.ListSipIpAccessControlListParams{})
	if err != nil {
		return fmt.Errorf("list Twilio SIP IP ACLs: %w", err)
	}
	existing, err := allSIPACLs(r.ctx, r.acls, voiceml.ListSIPParams{})
	if err != nil {
		return fmt.Errorf("list VoiceML SIP IP ACLs: %w", err)
	}
	availByName := make(map[string][]string, len(existing))
	for _, a := range existing {
		name := deref(a.FriendlyName)
		availByName[name] = append(availByName[name], deref(a.Sid))
	}

	for _, a := range acls {
		name := deref(a.FriendlyName)
		newSID := popQueuedSID(availByName, name)
		switch {
		case name == "":
			r.add("ip-acl", StatusFailed, "source IP ACL has no friendly_name")
			continue
		case newSID != "":
			r.add("ip-acl "+name, StatusSkipped, "already present on VoiceML")
		case r.opts.DryRun:
			r.add("ip-acl "+name, StatusPlanned, "")
		default:
			created, cErr := r.acls.Create(r.ctx, voiceml.CreateSIPIpAccessControlListParams{FriendlyName: name})
			if cErr != nil {
				r.add("ip-acl "+name, StatusFailed, cErr.Error())
				continue
			}
			newSID = deref(created.Sid)
			r.add("ip-acl "+name, StatusCreated, "")
		}

		if newSID != "" || r.opts.DryRun {
			if oldSID := deref(a.Sid); oldSID != "" {
				r.aclSIDByOldSID[oldSID] = newSID
			}
			if err := r.migrateIPAddresses(deref(a.Sid), name, newSID); err != nil {
				return err
			}
		}
	}

	return nil
}

// migrateIPAddresses copies the IP entries of a Twilio ACL into the VoiceML ACL.
// Idempotent by IP address and prefix length. When Twilio's ACL IP entry has an
// empty (or nil) friendly name, the IP address itself is used as FriendlyName
// because VoiceML requires a non-empty friendly name.
func (r *sipRun) migrateIPAddresses(twilioACLSid, aclLabel, voicemlACLSid string) error {
	addrs, err := r.src.ListSipIpAddress(twilioACLSid, &twapi.ListSipIpAddressParams{})
	if err != nil {
		return fmt.Errorf("list Twilio SIP IP addresses for %s: %w", aclLabel, err)
	}
	existing, err := allSIPIPAddresses(r.ctx, r.acls, voicemlACLSid, voiceml.ListSIPParams{})
	if err != nil {
		return fmt.Errorf("list VoiceML SIP IP addresses: %w", err)
	}
	have := make(map[string]bool, len(existing))
	for _, ip := range existing {
		have[ipRange(deref(ip.IpAddress), ip.CidrPrefixLength)] = true
	}

	for _, ip := range addrs {
		addr := deref(ip.IpAddress)
		entry := ipRange(addr, ip.CidrPrefixLength)
		id := "ip " + entry + " (" + aclLabel + ")"
		switch {
		case addr == "":
			r.add(id, StatusFailed, "source IP address is empty")
		case have[entry]:
			r.add(id, StatusSkipped, "already present on VoiceML")
		case r.opts.DryRun:
			r.add(id, StatusPlanned, "")
		default:
			friendlyName := deref(ip.FriendlyName)
			if friendlyName == "" {
				friendlyName = addr
			}
			params := voiceml.CreateSIPIpAddressParams{
				FriendlyName: friendlyName,
				IpAddress:    addr,
			}
			if ip.CidrPrefixLength > 0 {
				cidr := ip.CidrPrefixLength
				params.CidrPrefixLength = &cidr
			}
			if _, cErr := r.acls.CreateIpAddress(r.ctx, voicemlACLSid, params); cErr != nil {
				r.add(id, StatusFailed, cErr.Error())
			} else {
				r.add(id, StatusCreated, "")
			}
		}
	}

	return nil
}

// migrateDomains creates each SIP domain (idempotent by translated domain name)
// and records the name→new-SID map for the mapping phase.
func (r *sipRun) migrateDomains() error {
	domains, err := r.src.ListSipDomain(&twapi.ListSipDomainParams{})
	if err != nil {
		return fmt.Errorf("list Twilio SIP domains: %w", err)
	}
	existing, err := allSIPDomains(r.ctx, r.domains, voiceml.ListSIPParams{})
	if err != nil {
		return fmt.Errorf("list VoiceML SIP domains: %w", err)
	}
	for _, d := range existing {
		r.domainBySID[voiceMLDomainName(deref(d.DomainName))] = deref(d.Sid)
	}

	needsCaller := false
	for _, d := range domains {
		if deref(d.EmergencyCallerSid) != "" {
			needsCaller = true
			break
		}
	}
	var callers map[string]string
	if needsCaller {
		callers, err = r.emergencyCallerSIDMap()
		if err != nil {
			return err
		}
	}

	for _, d := range domains {
		name := deref(d.DomainName)
		newName := voiceMLDomainName(name)
		id := "domain " + name + " -> " + newName
		switch {
		case name == "":
			r.add("domain", StatusFailed, "source domain has no domain_name")
		case r.domainBySID[newName] != "":
			r.add(id, StatusSkipped, "already present on VoiceML")
		case r.opts.DryRun:
			r.domainBySID[newName] = "" // planned
			r.add(id, StatusPlanned, "")
		default:
			params, note := sipDomainParams(d, newName, callers)
			created, cErr := r.domains.Create(r.ctx, params)
			if cErr != nil {
				detail := cErr.Error()
				var apiErr *voiceml.APIError
				if errors.As(cErr, &apiErr) && apiErr.Code == 21232 {
					detail += " — domain label is already taken on VoiceML outside this account (or reserved); choose another label"
				}
				r.add(id, StatusFailed, detail)
				continue
			}
			r.domainBySID[newName] = deref(created.Sid)
			r.add(id, StatusCreated, note)
		}
	}

	return nil
}

func sipDomainParams(d twapi.ApiV2010SipDomain, newName string, callers map[string]string) (voiceml.CreateSIPDomainParams, string) {
	emergencyCaller, note := remapEmergencyCaller(d.EmergencyCallerSid, callers)
	return voiceml.CreateSIPDomainParams{
		DomainName:                newName,
		FriendlyName:              d.FriendlyName,
		VoiceURL:                  d.VoiceUrl,
		VoiceMethod:               d.VoiceMethod,
		VoiceFallbackURL:          d.VoiceFallbackUrl,
		VoiceFallbackMethod:       d.VoiceFallbackMethod,
		VoiceStatusCallbackURL:    d.VoiceStatusCallbackUrl,
		VoiceStatusCallbackMethod: d.VoiceStatusCallbackMethod,
		SipRegistration:           d.SipRegistration,
		Secure:                    d.Secure,
		EmergencyCallingEnabled:   d.EmergencyCallingEnabled,
		EmergencyCallerSid:        emergencyCaller,
	}, note
}

func remapEmergencyCaller(sid *string, callers map[string]string) (*string, string) {
	if deref(sid) == "" {
		return nil, ""
	}
	if mapped, ok := callers[*sid]; ok {
		return &mapped, ""
	}
	return nil, fmt.Sprintf("emergency caller %s has no match on VoiceML; left unset", *sid)
}

func (r *sipRun) emergencyCallerSIDMap() (map[string]string, error) {
	twilioNums, err := r.phoneSrc.ListIncomingPhoneNumber(&twapi.ListIncomingPhoneNumberParams{})
	if err != nil {
		return nil, fmt.Errorf("list Twilio phone numbers for emergency caller lookup: %w", err)
	}
	dstNums, err := allPhoneNumbers(r.ctx, r.phoneDst, &voiceml.ListIncomingPhoneNumbersParams{})
	if err != nil {
		return nil, fmt.Errorf("list VoiceML phone numbers for emergency caller lookup: %w", err)
	}
	byNumber := make(map[string]string, len(dstNums))
	for _, n := range dstNums {
		byNumber[deref(n.PhoneNumber)] = deref(n.Sid)
	}
	out := make(map[string]string, len(twilioNums))
	for _, n := range twilioNums {
		oldSID := deref(n.Sid)
		newSID := byNumber[deref(n.PhoneNumber)]
		if oldSID != "" && newSID != "" {
			out[oldSID] = newSID
		}
	}
	return out, nil
}

// migrateMappings re-creates each domain's credential-list and IP-ACL mappings,
// re-pointing them at the VoiceML lists matched or created for the source lists
// (bridged by source list SID). On a live run, source mappings whose destination
// domain has no SID (create failed or returned none) are reported StatusSkipped
// with the domain as the reason instead of being silently omitted.
func (r *sipRun) migrateMappings() error {
	domains, err := r.src.ListSipDomain(&twapi.ListSipDomainParams{})
	if err != nil {
		return fmt.Errorf("list Twilio SIP domains (mappings): %w", err)
	}

	for _, d := range domains {
		domainName := deref(d.DomainName)
		newDomainName := voiceMLDomainName(domainName)
		newDomainSID, ok := r.domainBySID[newDomainName]
		if domainName == "" || !ok && r.opts.DryRun {
			// A nameless source domain was already reported failed in
			// migrateDomains; dry-run only plans mappings for domains matched
			// or planned on VoiceML.
			continue
		}

		if err := r.migrateCredListMappings(deref(d.Sid), newDomainName, newDomainSID); err != nil {
			return err
		}
		if err := r.migrateRegistrationsMappings(deref(d.Sid), newDomainName, newDomainSID); err != nil {
			return err
		}
		if err := r.migrateACLMappings(deref(d.Sid), newDomainName, newDomainSID); err != nil {
			return err
		}
	}

	return nil
}

type mappingRef struct {
	oldSID string
	name   string
}

// mappingRefSet de-duplicates source mappings by source list SID (m.Sid), not
// friendly name: Twilio allows two distinct lists to share a friendly name,
// while each mapping's Sid is the mapped list's SID on both platforms.
type mappingRefSet struct {
	seen map[string]bool
	refs []mappingRef
}

func (s *mappingRefSet) add(oldSID, name string) {
	if s.seen[oldSID] {
		return
	}
	s.seen[oldSID] = true
	s.refs = append(s.refs, mappingRef{oldSID: oldSID, name: name})
}

func mappingLabel(name, oldSID string) string {
	if oldSID == "" {
		return name
	}
	if name == "" {
		return oldSID
	}
	return name + " (" + oldSID + ")"
}

func (r *sipRun) migrateCredListMappings(twilioDomainSid, domainName, newDomainSID string) error {
	maps, err := r.src.ListSipCredentialListMapping(twilioDomainSid, &twapi.ListSipCredentialListMappingParams{})
	if err != nil {
		return fmt.Errorf("list Twilio credential-list mappings for %s: %w", domainName, err)
	}
	authMaps, err := r.src.ListSipAuthCallsCredentialListMapping(twilioDomainSid, &twapi.ListSipAuthCallsCredentialListMappingParams{})
	if err != nil {
		return fmt.Errorf("list Twilio Auth/Calls credential-list mappings for %s: %w", domainName, err)
	}
	refs := mappingRefSet{seen: make(map[string]bool)}
	for _, m := range maps {
		refs.add(deref(m.Sid), deref(m.FriendlyName))
	}
	for _, m := range authMaps {
		refs.add(deref(m.Sid), deref(m.FriendlyName))
	}

	existing, err := collectSIPCredMappings(r.ctx, r.domains, r.pager, newDomainSID)
	if err != nil {
		return fmt.Errorf("list VoiceML credential-list mappings: %w", err)
	}
	mapped := make(map[string]bool, len(existing))
	for _, m := range existing {
		mapped[deref(m.Sid)] = true
	}

	for _, ref := range refs.refs {
		id := "cred-list-mapping " + mappingLabel(ref.name, ref.oldSID) + " -> " + domainName
		newListSID, ok := r.credListSIDByOldSID[ref.oldSID]
		switch {
		case newDomainSID == "" && !r.opts.DryRun:
			// Root cause first: with no destination domain no mapping can be
			// attached, so report each source mapping skipped rather than failing
			// on an unmigrated list or silently dropping it.
			r.add(id, StatusSkipped, "domain "+domainName+" is not present on VoiceML, so this mapping was not attached")
		case !ok || newListSID == "" && !r.opts.DryRun:
			r.add(id, StatusFailed, fmt.Sprintf("no migrated credential list for source SID %s (friendly name %q)", ref.oldSID, ref.name))
		case mapped[newListSID]:
			r.add(id, StatusSkipped, "already mapped on VoiceML")
		case r.opts.DryRun:
			r.add(id, StatusPlanned, "")
		default:
			if _, cErr := r.domains.CreateCredentialListMapping(r.ctx, newDomainSID, voiceml.CreateSIPCredentialListMappingParams{CredentialListSid: newListSID}); cErr != nil {
				if isAlreadyAssociated(cErr) {
					r.add(id, StatusSkipped, "already associated on VoiceML (21231)")
				} else {
					r.add(id, StatusFailed, cErr.Error())
				}
			} else {
				mapped[newListSID] = true
				r.add(id, StatusCreated, "")
			}
		}
	}

	return nil
}

func (r *sipRun) migrateRegistrationsMappings(twilioDomainSid, domainName, newDomainSID string) error {
	maps, err := r.src.ListSipAuthRegistrationsCredentialListMapping(twilioDomainSid, &twapi.ListSipAuthRegistrationsCredentialListMappingParams{})
	if err != nil {
		return fmt.Errorf("list Twilio Auth/Registrations credential-list mappings for %s: %w", domainName, err)
	}
	refs := mappingRefSet{seen: make(map[string]bool)}
	for _, m := range maps {
		refs.add(deref(m.Sid), deref(m.FriendlyName))
	}

	existing, err := collectSIPRegistrationMappings(r.ctx, r.domains, r.pager, newDomainSID)
	if err != nil {
		return fmt.Errorf("list VoiceML registration mappings: %w", err)
	}
	mapped := make(map[string]bool, len(existing))
	for _, m := range existing {
		mapped[deref(m.Sid)] = true
	}

	for _, ref := range refs.refs {
		id := "registration-mapping " + mappingLabel(ref.name, ref.oldSID) + " -> " + domainName
		newListSID, ok := r.credListSIDByOldSID[ref.oldSID]
		switch {
		case newDomainSID == "" && !r.opts.DryRun:
			r.add(id, StatusSkipped, "domain "+domainName+" is not present on VoiceML, so this mapping was not attached")
		case !ok || newListSID == "" && !r.opts.DryRun:
			r.add(id, StatusFailed, fmt.Sprintf("no migrated credential list for source SID %s (friendly name %q)", ref.oldSID, ref.name))
		case mapped[newListSID]:
			r.add(id, StatusSkipped, "already registered on VoiceML")
		case r.opts.DryRun:
			r.add(id, StatusPlanned, "")
		default:
			if _, cErr := r.domains.CreateAuthRegistrationsCredentialListMapping(r.ctx, newDomainSID, voiceml.CreateSIPCredentialListMappingParams{CredentialListSid: newListSID}); cErr != nil {
				if isAlreadyAssociated(cErr) {
					r.add(id, StatusSkipped, "already associated on VoiceML (21231)")
				} else {
					r.add(id, StatusFailed, cErr.Error())
				}
			} else {
				mapped[newListSID] = true
				r.add(id, StatusCreated, "")
			}
		}
	}

	return nil
}

func (r *sipRun) migrateACLMappings(twilioDomainSid, domainName, newDomainSID string) error {
	maps, err := r.src.ListSipIpAccessControlListMapping(twilioDomainSid, &twapi.ListSipIpAccessControlListMappingParams{})
	if err != nil {
		return fmt.Errorf("list Twilio IP-ACL mappings for %s: %w", domainName, err)
	}
	authMaps, err := r.src.ListSipAuthCallsIpAccessControlListMapping(twilioDomainSid, &twapi.ListSipAuthCallsIpAccessControlListMappingParams{})
	if err != nil {
		return fmt.Errorf("list Twilio Auth/Calls IP-ACL mappings for %s: %w", domainName, err)
	}
	refs := mappingRefSet{seen: make(map[string]bool)}
	for _, m := range maps {
		refs.add(deref(m.Sid), deref(m.FriendlyName))
	}
	for _, m := range authMaps {
		refs.add(deref(m.Sid), deref(m.FriendlyName))
	}

	existing, err := collectSIPACLMappings(r.ctx, r.domains, r.pager, newDomainSID)
	if err != nil {
		return fmt.Errorf("list VoiceML IP-ACL mappings: %w", err)
	}
	mapped := make(map[string]bool, len(existing))
	for _, m := range existing {
		mapped[deref(m.Sid)] = true
	}

	for _, ref := range refs.refs {
		id := "ip-acl-mapping " + mappingLabel(ref.name, ref.oldSID) + " -> " + domainName
		newACLSID, ok := r.aclSIDByOldSID[ref.oldSID]
		switch {
		case newDomainSID == "" && !r.opts.DryRun:
			r.add(id, StatusSkipped, "domain "+domainName+" is not present on VoiceML, so this mapping was not attached")
		case !ok || newACLSID == "" && !r.opts.DryRun:
			r.add(id, StatusFailed, fmt.Sprintf("no migrated IP ACL for source SID %s (friendly name %q)", ref.oldSID, ref.name))
		case mapped[newACLSID]:
			r.add(id, StatusSkipped, "already mapped on VoiceML")
		case r.opts.DryRun:
			r.add(id, StatusPlanned, "")
		default:
			if _, cErr := r.domains.CreateIpAccessControlListMapping(r.ctx, newDomainSID, voiceml.CreateSIPIpAccessControlListMappingParams{IpAccessControlListSid: newACLSID}); cErr != nil {
				if isAlreadyAssociated(cErr) {
					r.add(id, StatusSkipped, "already associated on VoiceML (21231)")
				} else {
					r.add(id, StatusFailed, cErr.Error())
				}
			} else {
				mapped[newACLSID] = true
				r.add(id, StatusCreated, "")
			}
		}
	}

	return nil
}

func isAlreadyAssociated(err error) bool {
	var apiErr *voiceml.APIError
	return errors.As(err, &apiErr) && apiErr.Code == 21231
}

// --- pagination helpers ---

func collectPager[T any](pager *voiceml.Pager[T]) ([]T, error) {
	var out []T
	for item, err := range pager.All() {
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, nil
}

type sipDomainIterator interface {
	Iterate(ctx context.Context, params voiceml.ListSIPParams) *voiceml.Pager[voiceml.SIPDomain]
}

func allSIPDomains(ctx context.Context, dst sipDomainsDest, params voiceml.ListSIPParams) ([]voiceml.SIPDomain, error) {
	if it, ok := dst.(sipDomainIterator); ok {
		return collectPager(it.Iterate(ctx, params))
	}
	page, err := dst.List(ctx, params)
	if err != nil {
		return nil, err
	}
	return page.Domains, nil
}

type sipCredListIterator interface {
	Iterate(ctx context.Context, params voiceml.ListSIPParams) *voiceml.Pager[voiceml.SIPCredentialList]
}

func allSIPCredentialLists(ctx context.Context, dst sipCredListsDest, params voiceml.ListSIPParams) ([]voiceml.SIPCredentialList, error) {
	if it, ok := dst.(sipCredListIterator); ok {
		return collectPager(it.Iterate(ctx, params))
	}
	page, err := dst.List(ctx, params)
	if err != nil {
		return nil, err
	}
	return page.CredentialLists, nil
}

type sipCredentialIterator interface {
	IterateCredentials(ctx context.Context, credentialListSid string, params voiceml.ListPageParams) *voiceml.Pager[voiceml.SIPCredential]
}

func allSIPCredentials(ctx context.Context, dst sipCredListsDest, listSID string, params voiceml.ListPageParams) ([]voiceml.SIPCredential, error) {
	if listSID == "" {
		return nil, nil // only planned, so it holds nothing yet
	}
	if it, ok := dst.(sipCredentialIterator); ok {
		return collectPager(it.IterateCredentials(ctx, listSID, params))
	}
	page, err := dst.ListCredentials(ctx, listSID, params)
	if err != nil {
		return nil, err
	}
	return page.Credentials, nil
}

type sipACLIterator interface {
	Iterate(ctx context.Context, params voiceml.ListSIPParams) *voiceml.Pager[voiceml.SIPIpAccessControlList]
}

func allSIPACLs(ctx context.Context, dst sipACLsDest, params voiceml.ListSIPParams) ([]voiceml.SIPIpAccessControlList, error) {
	if it, ok := dst.(sipACLIterator); ok {
		return collectPager(it.Iterate(ctx, params))
	}
	page, err := dst.List(ctx, params)
	if err != nil {
		return nil, err
	}
	return page.IpAccessControlLists, nil
}

type sipIPAddressIterator interface {
	IterateIpAddresses(ctx context.Context, aclSid string, params voiceml.ListSIPParams) *voiceml.Pager[voiceml.SIPIpAddress]
}

func allSIPIPAddresses(ctx context.Context, dst sipACLsDest, aclSID string, params voiceml.ListSIPParams) ([]voiceml.SIPIpAddress, error) {
	if aclSID == "" {
		return nil, nil // only planned, so it holds nothing yet
	}
	if it, ok := dst.(sipIPAddressIterator); ok {
		return collectPager(it.IterateIpAddresses(ctx, aclSID, params))
	}
	page, err := dst.ListIpAddresses(ctx, aclSID, params)
	if err != nil {
		return nil, err
	}
	return page.IpAddresses, nil
}

func collectSIPCredMappings(ctx context.Context, dst sipDomainsDest, pager sipPager, domainSID string) ([]voiceml.SIPDomainMapping, error) {
	if domainSID == "" {
		return nil, nil // only planned or not created on VoiceML, so nothing to list
	}
	page, err := dst.ListCredentialListMappings(ctx, domainSID, voiceml.ListPageParams{})
	if err != nil {
		return nil, err
	}
	var out []voiceml.SIPDomainMapping
	for {
		out = append(out, page.CredentialListMappings...)
		next := &voiceml.SIPCredentialListMappingList{}
		more, pErr := pager.NextPage(ctx, page.Page, next)
		if pErr != nil {
			return nil, pErr
		}
		if !more {
			return out, nil
		}
		page = next
	}
}

func collectSIPACLMappings(ctx context.Context, dst sipDomainsDest, pager sipPager, domainSID string) ([]voiceml.SIPDomainMapping, error) {
	if domainSID == "" {
		return nil, nil // only planned or not created on VoiceML, so nothing to list
	}
	page, err := dst.ListIpAccessControlListMappings(ctx, domainSID, voiceml.ListPageParams{})
	if err != nil {
		return nil, err
	}
	var out []voiceml.SIPDomainMapping
	for {
		out = append(out, page.IpAccessControlListMappings...)
		next := &voiceml.SIPIpAccessControlListMappingList{}
		more, pErr := pager.NextPage(ctx, page.Page, next)
		if pErr != nil {
			return nil, pErr
		}
		if !more {
			return out, nil
		}
		page = next
	}
}

func collectSIPRegistrationMappings(ctx context.Context, dst sipDomainsDest, pager sipPager, domainSID string) ([]voiceml.SIPAuthDomainMapping, error) {
	if domainSID == "" {
		return nil, nil // only planned or not created on VoiceML, so nothing to list
	}
	page, err := dst.ListAuthRegistrationsCredentialListMappings(ctx, domainSID, voiceml.ListPageParams{})
	if err != nil {
		return nil, err
	}
	var out []voiceml.SIPAuthDomainMapping
	for {
		out = append(out, page.Contents...)
		next := &voiceml.SIPAuthDomainMappingList{}
		more, pErr := pager.NextPage(ctx, page.Page, next)
		if pErr != nil {
			return nil, pErr
		}
		if !more {
			return out, nil
		}
		page = next
	}
}
