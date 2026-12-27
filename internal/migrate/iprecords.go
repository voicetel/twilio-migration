package migrate

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"

	twvoice "github.com/twilio/twilio-go/rest/voice/v1"
	voiceml "github.com/voicetel/voiceml-go-sdk"
)

// ipRecordSource is the slice of twilio-go used to read Voice v1 IP Records.
type ipRecordSource interface {
	// ListIpRecord auto-paginates on the Twilio side via StreamIpRecord.
	ListIpRecord(params *twvoice.ListIpRecordParams) ([]twvoice.VoiceV1IpRecord, error)
}

// ipRecordDest is the slice of voiceml-go-sdk used to read/write IP Records.
type ipRecordDest interface {
	ListIpRecords(ctx context.Context, params voiceml.V1PageParams) (*voiceml.VoiceV1IpRecordList, error)
	CreateIpRecord(ctx context.Context, params voiceml.CreateVoiceV1IpRecordParams) (*voiceml.VoiceV1IpRecord, error)
}

// listAllVoiceV1 reads every page of a Voice v1 list endpoint, following the
// Page / PageToken cursor carried by meta.next_page_url until no next page
// remains. It never loops forever on a repeated next_page_url.
func listAllVoiceV1[T any](ctx context.Context, fetch func(context.Context, voiceml.V1PageParams) ([]T, voiceml.VoiceV1Meta, error)) ([]T, error) {
	var out []T
	var params voiceml.V1PageParams
	var lastNextURL string
	for {
		items, meta, err := fetch(ctx, params)
		if err != nil {
			return nil, err
		}
		out = append(out, items...)
		if !meta.HasNextPage() {
			return out, nil
		}
		nextURL := *meta.NextPageURL
		if nextURL == lastNextURL {
			return nil, fmt.Errorf("next page URL repeats cursor %q", nextURL)
		}
		next, err := nextV1PageParams(nextURL)
		if err != nil {
			return nil, err
		}
		lastNextURL = nextURL
		params = next
	}
}

// nextV1PageParams extracts the PageToken and Page cursor query parameters
// from a Voice v1 meta.next_page_url for the next List call.
func nextV1PageParams(nextPageURL string) (voiceml.V1PageParams, error) {
	u, err := url.Parse(nextPageURL)
	if err != nil {
		return voiceml.V1PageParams{}, fmt.Errorf("parse next page URL: %w", err)
	}
	q := u.Query()
	var params voiceml.V1PageParams
	if token := q.Get("PageToken"); token != "" {
		params.PageToken = voiceml.String(token)
	}
	if page := q.Get("Page"); page != "" {
		n, err := strconv.Atoi(page)
		if err != nil {
			return voiceml.V1PageParams{}, fmt.Errorf("parse next page number %q: %w", page, err)
		}
		params.Page = voiceml.Int(n)
	}
	if params.PageToken == nil && params.Page == nil {
		return voiceml.V1PageParams{}, fmt.Errorf("next page URL %q carries no page cursor", nextPageURL)
	}
	return params, nil
}

func allIPRecords(ctx context.Context, dst ipRecordDest) ([]voiceml.VoiceV1IpRecord, error) {
	return listAllVoiceV1(ctx, func(ctx context.Context, params voiceml.V1PageParams) ([]voiceml.VoiceV1IpRecord, voiceml.VoiceV1Meta, error) {
		page, err := dst.ListIpRecords(ctx, params)
		if err != nil {
			return nil, voiceml.VoiceV1Meta{}, err
		}
		return page.IpRecords, page.Meta, nil
	})
}

// ipRange names what an IP entry covers: the address alone for a single host,
// which is also what an unset prefix length means on both sides, and the address
// with its prefix length otherwise. Entries that differ in it are different.
func ipRange(addr string, prefixLength int) string {
	if addr == "" || prefixLength == 0 || prefixLength == 32 {
		return addr
	}
	return addr + "/" + strconv.Itoa(prefixLength)
}

// IPRecords migrates Voice v1 IP Records (standalone allowed source IPs).
// Idempotent by IP address and prefix length across every destination page.
//
// VoiceML 0.9.22 has no way to allocate addresses to an account and refuses
// every new record with 403 code 20003, so only records it already has count as
// migrated. The create is sent all the same, to work once VoiceML accepts it.
//
// Copied: IpAddress, FriendlyName and CidrPrefixLength (when > 0; omitted
// otherwise so the destination's default full-host /32 prefix applies, matching
// Twilio's default of 32). Twilio fields with no destination: AccountSid,
// DateCreated, DateUpdated, Sid and Url are server-assigned metadata.
// Standalone: does not itself reference any other resource, but
// SourceIPMappings needs its SIDs, so this runs early in Default().
type IPRecords struct{}

// Name implements Migrator.
func (IPRecords) Name() string { return "ip-records" }

// Migrate implements Migrator.
func (IPRecords) Migrate(ctx context.Context, c *Clients, opts Options) (Result, error) {
	return migrateIPRecords(ctx, c.TwilioVoice, c.VoiceML.VoiceV1, opts)
}

func migrateIPRecords(ctx context.Context, src ipRecordSource, dst ipRecordDest, opts Options) (Result, error) {
	res := Result{Resource: "ip-records"}

	records, err := src.ListIpRecord(&twvoice.ListIpRecordParams{})
	if err != nil {
		return res, fmt.Errorf("list Twilio IP records: %w", err)
	}

	existing, err := allIPRecords(ctx, dst)
	if err != nil {
		return res, fmt.Errorf("list VoiceML IP records: %w", err)
	}

	have := make(map[string]bool, len(existing))
	for _, r := range existing {
		have[ipRange(deref(r.IpAddress), r.CidrPrefixLength)] = true
	}

	for _, r := range records {
		addr := deref(r.IpAddress)
		id := ipRange(addr, r.CidrPrefixLength)
		item := ItemResult{ID: id}

		switch {
		case addr == "":
			item.Status = StatusFailed
			item.Detail = "source IP record has no ip_address"
		case have[id]:
			item.Status = StatusSkipped
			item.Detail = "already present on VoiceML"
		case opts.DryRun:
			item.Status = StatusPlanned
			item.Detail = ipRecordRefusalNote
		default:
			params := voiceml.CreateVoiceV1IpRecordParams{
				IpAddress:    addr,
				FriendlyName: r.FriendlyName,
			}
			if r.CidrPrefixLength > 0 {
				cidr := r.CidrPrefixLength
				params.CidrPrefixLength = &cidr
			}
			if _, cErr := dst.CreateIpRecord(ctx, params); cErr != nil {
				item.Status = StatusFailed
				item.Detail = ipRecordErrorDetail(cErr)
			} else {
				item.Status = StatusCreated
			}
		}

		res.Items = append(res.Items, item)
	}

	return res, nil
}

// ipRecordRefusalNote says what to expect of a new IP record.
const ipRecordRefusalNote = "VoiceML does not accept new IP records at present, whatever the address; nothing is wrong with the Twilio account"

// codeIPNotClaimable is VoiceML's error code for an IP address or CIDR block
// that the account may not claim.
const codeIPNotClaimable = 20003

func ipRecordErrorDetail(err error) string {
	var apiErr *voiceml.APIError
	if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusForbidden && apiErr.Code == codeIPNotClaimable {
		return err.Error() + "; " + ipRecordRefusalNote
	}
	return err.Error()
}
