package migrate

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	twclient "github.com/twilio/twilio-go/client"
	twapi "github.com/twilio/twilio-go/rest/api/v2010"
	twroutes "github.com/twilio/twilio-go/rest/routes/v2"
	voiceml "github.com/voicetel/voiceml-go-sdk"
)

type inboundRegionListSource interface {
	ListIncomingPhoneNumber(params *twapi.ListIncomingPhoneNumberParams) ([]twapi.ApiV2010IncomingPhoneNumber, error)
	ListSipDomain(params *twapi.ListSipDomainParams) ([]twapi.ApiV2010SipDomain, error)
}

type inboundRegionRouteSource interface {
	FetchPhoneNumber(number string) (*twroutes.RoutesV2PhoneNumber, error)
	FetchSipDomain(domain string) (*twroutes.RoutesV2SipDomain, error)
}

type inboundRegionDest interface {
	ListPhoneNumbers(ctx context.Context) ([]voiceml.IncomingPhoneNumber, error)
	FetchPhoneNumber(ctx context.Context, number string) (*voiceml.RoutesV2PhoneNumber, error)
	UpdatePhoneNumber(ctx context.Context, number string, params voiceml.UpdateRoutesV2PhoneNumberParams) (*voiceml.RoutesV2PhoneNumber, error)
	ListSipDomains(ctx context.Context) ([]voiceml.SIPDomain, error)
	FetchSipDomain(ctx context.Context, domain string) (*voiceml.RoutesV2SipDomain, error)
	UpdateSipDomain(ctx context.Context, domain string, params voiceml.UpdateRoutesV2SipDomainParams) (*voiceml.RoutesV2SipDomain, error)
}

type inboundRegionClient struct {
	client *voiceml.Client
}

func (d inboundRegionClient) ListPhoneNumbers(ctx context.Context) ([]voiceml.IncomingPhoneNumber, error) {
	return collectPager(d.client.IncomingPhoneNumbers.Iterate(ctx, nil))
}

func (d inboundRegionClient) FetchPhoneNumber(ctx context.Context, number string) (*voiceml.RoutesV2PhoneNumber, error) {
	return d.client.RoutesV2.FetchPhoneNumber(ctx, number)
}

func (d inboundRegionClient) UpdatePhoneNumber(ctx context.Context, number string, params voiceml.UpdateRoutesV2PhoneNumberParams) (*voiceml.RoutesV2PhoneNumber, error) {
	return d.client.RoutesV2.UpdatePhoneNumber(ctx, number, params)
}

func (d inboundRegionClient) ListSipDomains(ctx context.Context) ([]voiceml.SIPDomain, error) {
	return collectPager(d.client.SIP.Domains.Iterate(ctx, voiceml.ListSIPParams{}))
}

func (d inboundRegionClient) FetchSipDomain(ctx context.Context, domain string) (*voiceml.RoutesV2SipDomain, error) {
	return d.client.RoutesV2.SipDomains.Fetch(ctx, domain)
}

func (d inboundRegionClient) UpdateSipDomain(ctx context.Context, domain string, params voiceml.UpdateRoutesV2SipDomainParams) (*voiceml.RoutesV2SipDomain, error) {
	return d.client.RoutesV2.SipDomains.Update(ctx, domain, params)
}

// InboundRegions migrates Twilio Routes v2 inbound processing regions for
// phone numbers and SIP domains that also exist on VoiceML. Idempotent: a
// resource whose VoiceML region already equals Twilio's is skipped; a
// resource with no route on Twilio or absent from VoiceML is skipped with the
// reason. A dry run plans the region of a resource that is still to be migrated,
// as a full run does that first. Twilio's Trunks route has no VoiceML
// counterpart.
type InboundRegions struct{}

// Name implements Migrator.
func (InboundRegions) Name() string { return "inbound-regions" }

// Migrate implements Migrator.
func (InboundRegions) Migrate(ctx context.Context, c *Clients, opts Options) (Result, error) {
	return migrateInboundRegions(ctx, c.Twilio, c.TwilioRoutesV2, inboundRegionClient{c.VoiceML}, opts)
}

func migrateInboundRegions(ctx context.Context, src inboundRegionListSource, routes inboundRegionRouteSource, dst inboundRegionDest, opts Options) (Result, error) {
	res := Result{Resource: "inbound-regions"}

	twilioNums, err := src.ListIncomingPhoneNumber(&twapi.ListIncomingPhoneNumberParams{})
	if err != nil {
		return res, fmt.Errorf("list Twilio phone numbers: %w", err)
	}
	voiceNums, err := dst.ListPhoneNumbers(ctx)
	if err != nil {
		return res, fmt.Errorf("list VoiceML phone numbers: %w", err)
	}
	numberOnVoiceML := make(map[string]bool, len(voiceNums))
	for _, n := range voiceNums {
		numberOnVoiceML[voiceml.StringValue(n.PhoneNumber)] = true
	}

	twilioDomains, err := src.ListSipDomain(&twapi.ListSipDomainParams{})
	if err != nil {
		return res, fmt.Errorf("list Twilio SIP domains: %w", err)
	}
	voiceDomains, err := dst.ListSipDomains(ctx)
	if err != nil {
		return res, fmt.Errorf("list VoiceML SIP domains: %w", err)
	}
	domainOnVoiceML := make(map[string]bool, len(voiceDomains))
	for _, d := range voiceDomains {
		domainOnVoiceML[voiceMLDomainName(voiceml.StringValue(d.DomainName))] = true
	}

	for _, n := range twilioNums {
		number := deref(n.PhoneNumber)
		item := ItemResult{ID: "phone-number " + number}
		switch {
		case number == "":
			item.Status = StatusFailed
			item.Detail = "source phone number has no phone_number value"
		case !numberOnVoiceML[number] && !opts.DryRun:
			item.Status = StatusSkipped
			item.Detail = "phone number is not present on VoiceML"
		default:
			migratePhoneRegion(ctx, routes, dst, number, numberOnVoiceML[number], opts, &item)
		}
		res.Items = append(res.Items, item)
	}

	for _, d := range twilioDomains {
		rawName := deref(d.DomainName)
		name := voiceMLDomainName(rawName)
		item := ItemResult{ID: "sip-domain " + rawName + " -> " + name}
		switch {
		case rawName == "":
			item.Status = StatusFailed
			item.Detail = "source SIP domain has no domain_name"
		case !domainOnVoiceML[name] && !opts.DryRun:
			item.Status = StatusSkipped
			item.Detail = "SIP domain is not present on VoiceML"
		default:
			migrateDomainRegion(ctx, routes, dst, rawName, name, domainOnVoiceML[name], opts, &item)
		}
		res.Items = append(res.Items, item)
	}

	return res, nil
}

func migratePhoneRegion(ctx context.Context, routes inboundRegionRouteSource, dst inboundRegionDest, number string, onVoiceML bool, opts Options, item *ItemResult) {
	twRoute, err := routes.FetchPhoneNumber(number)
	if err != nil {
		if isTwilioNotFound(err) {
			item.Status = StatusSkipped
			item.Detail = "no route on Twilio"
			return
		}
		item.Status = StatusFailed
		item.Detail = err.Error()
		return
	}
	twRegion := deref(twRoute.VoiceRegion)

	if !onVoiceML {
		planMissingRegion(item, "phone number", twRegion)
		return
	}

	voiceRoute, err := dst.FetchPhoneNumber(ctx, number)
	existing := ""
	switch {
	case err == nil:
		existing = deref(voiceRoute.VoiceRegion)
	case voiceml.IsNotFound(err):
		// No routes/v2 record yet; its default region is empty.
	default:
		item.Status = StatusFailed
		item.Detail = err.Error()
		return
	}

	if twRegion == existing {
		item.Status = StatusSkipped
		if twRegion == "" {
			item.Detail = "no voice region set on Twilio"
		} else {
			item.Detail = "voice region already matches"
		}
		return
	}
	if opts.DryRun {
		item.Status = StatusPlanned
		item.Detail = "would set voice region to " + quoteEmptyRegion(twRegion)
		return
	}
	if _, err := dst.UpdatePhoneNumber(ctx, number, voiceml.UpdateRoutesV2PhoneNumberParams{VoiceRegion: &twRegion}); err != nil {
		item.Status = StatusFailed
		item.Detail = err.Error()
		return
	}
	item.Status = StatusCreated
	item.Detail = "voice region set to " + quoteEmptyRegion(twRegion)
}

func migrateDomainRegion(ctx context.Context, routes inboundRegionRouteSource, dst inboundRegionDest, rawName, name string, onVoiceML bool, opts Options, item *ItemResult) {
	twRoute, err := routes.FetchSipDomain(rawName)
	if err != nil {
		if isTwilioNotFound(err) {
			item.Status = StatusSkipped
			item.Detail = "no route on Twilio"
			return
		}
		item.Status = StatusFailed
		item.Detail = err.Error()
		return
	}
	twRegion := deref(twRoute.VoiceRegion)

	if !onVoiceML {
		planMissingRegion(item, "SIP domain", twRegion)
		return
	}

	voiceRoute, err := dst.FetchSipDomain(ctx, name)
	existing := ""
	switch {
	case err == nil:
		existing = deref(voiceRoute.VoiceRegion)
	case voiceml.IsNotFound(err):
		// No routes/v2 record yet; its default region is empty.
	default:
		item.Status = StatusFailed
		item.Detail = err.Error()
		return
	}

	if twRegion == existing {
		item.Status = StatusSkipped
		if twRegion == "" {
			item.Detail = "no voice region set on Twilio"
		} else {
			item.Detail = "voice region already matches"
		}
		return
	}
	if opts.DryRun {
		item.Status = StatusPlanned
		item.Detail = "would set voice region to " + quoteEmptyRegion(twRegion)
		return
	}
	if _, err := dst.UpdateSipDomain(ctx, name, voiceml.UpdateRoutesV2SipDomainParams{VoiceRegion: &twRegion}); err != nil {
		item.Status = StatusFailed
		item.Detail = err.Error()
		return
	}
	item.Status = StatusCreated
	item.Detail = "voice region set to " + quoteEmptyRegion(twRegion)
}

// planMissingRegion reports, in a dry run, on a resource that VoiceML does not
// have yet. Once migrated it starts out in the default region.
func planMissingRegion(item *ItemResult, what, region string) {
	if region == "" {
		item.Status = StatusSkipped
		item.Detail = "no voice region set on Twilio"
		return
	}
	item.Status = StatusPlanned
	item.Detail = "would set voice region to " + region + "; the " + what + " has to be migrated to VoiceML first"
}

func quoteEmptyRegion(region string) string {
	if region == "" {
		return "default"
	}
	return region
}

func isTwilioNotFound(err error) bool {
	var restErr *twclient.TwilioRestError
	if errors.As(err, &restErr) && restErr.Status == http.StatusNotFound {
		return true
	}
	var v1Err *twclient.RestErrorV1
	return errors.As(err, &v1Err) && v1Err.HttpStatusCode == http.StatusNotFound
}
