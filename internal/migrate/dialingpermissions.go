package migrate

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	twvoice "github.com/twilio/twilio-go/rest/voice/v1"
	voiceml "github.com/voicetel/voiceml-go-sdk"
)

const (
	dialingPermPageSize      = 1000
	dialingPermInheritanceID = "dialing-permissions-inheritance"
)

// dialingPermSource is the slice of twilio-go used to read Voice v1
// DialingPermissions countries (ListDialingPermissionsCountry auto-paginates
// through every page) and the account inheritance setting.
type dialingPermSource interface {
	ListDialingPermissionsCountry(params *twvoice.ListDialingPermissionsCountryParams) ([]twvoice.VoiceV1DialingPermissionsCountry, error)
	FetchDialingPermissionsSettings() (*twvoice.VoiceV1DialingPermissionsSettings, error)
}

// dialingPermDest is the slice of voiceml-go-sdk used to read and write Voice
// v1 DialingPermissions countries, bulk country updates and inheritance.
type dialingPermDest interface {
	ListDialingPermissionsCountries(ctx context.Context, params voiceml.ListVoiceV1DialingPermissionsCountriesParams) (*voiceml.VoiceV1DialingPermissionsCountryList, error)
	CreateDialingPermissionsBulkCountryUpdate(ctx context.Context, params voiceml.CreateVoiceV1DialingPermissionsBulkCountryUpdateParams) (*voiceml.VoiceV1DialingPermissionsCountryBulkUpdate, error)
	FetchSettings(ctx context.Context) (*voiceml.VoiceV1DialingPermissionsSettings, error)
	UpdateSettings(ctx context.Context, params voiceml.UpdateVoiceV1SettingsParams) (*voiceml.VoiceV1DialingPermissionsSettings, error)
}

type dialingPermFlags struct {
	low       bool
	special   bool
	tollfraud bool
}

// dialingPermBulkEntry is one entry of the JSON array passed as UpdateRequest
// to POST /v1/DialingPermissions/BulkCountryUpdates. The server requires every
// key present and non-null and rejects an unknown or repeated ISO code for the
// whole batch, so every entry carries all three booleans and only VoiceML-listed,
// de-duplicated ISO codes are ever sent.
type dialingPermBulkEntry struct {
	IsoCode                         string `json:"iso_code"`
	LowRiskNumbersEnabled           bool   `json:"low_risk_numbers_enabled"`
	HighRiskSpecialNumbersEnabled   bool   `json:"high_risk_special_numbers_enabled"`
	HighRiskTollfraudNumbersEnabled bool   `json:"high_risk_tollfraud_numbers_enabled"`
}

// DialingPermissions migrates Voice v1 Dialing Permissions: each country's
// three flags (low_risk_numbers_enabled, high_risk_special_numbers_enabled,
// high_risk_tollfraud_numbers_enabled) and the account's
// DialingPermissionsInheritance setting.
//
// Idempotency and batching: identity is the ISO country code (case-insensitive,
// upper-cased; duplicate source codes keep their first occurrence). Every
// destination page is read before comparing. Equal countries are skipped
// ("already equal on VoiceML"). All differing countries that VoiceML also lists
// are applied together in ONE POST /v1/DialingPermissions/BulkCountryUpdates
// call, whose UpdateRequest is a JSON array of objects carrying iso_code and
// all three boolean flags; a second run after a successful apply finds every
// country equal and sends no bulk request. If the bulk call fails, every
// country sent in that batch is reported StatusFailed with the server's error
// message. DialingPermissionsInheritance is copied via GET/POST /v1/Settings
// only when it differs (reported as item dialing-permissions-inheritance).
// Dry-run reads lists and settings on both sides and writes nothing.
//
// VoiceML low-risk / phone_regions behavior: on VoiceML a country's low-risk
// permission is backed by the account's phone_regions list (the same list the
// admin panel edits and call routing uses for region checks and national-format
// number normalization), except QY and VA which have no phone_regions mapping
// and keep low-risk on their country row. Turning low-risk on appends the
// country's regions to phone_regions (existing first region stays first unless
// phone_regions was empty); turning it off removes them, which can shift the
// account's first phone_regions entry (the default region for national-format
// numbers) to another region, or leave phone_regions empty and disable outbound
// calls. The tenant-facing VoiceML API does not expose phone_regions order, so
// affected item Details carry an explicit warning and caveats rather than
// claiming the side effects are invisible. Details also note what VoiceML
// stores but does not enforce: high_risk_tollfraud_numbers_enabled is reported
// by the API, but VoiceML does not enforce toll-fraud ranges on calls (Twilio
// does not publish them), US high-risk special does not enable +1 900 NANP
// premium numbers (refused by VoiceML with premium calling off), and
// DialingPermissionsInheritance is stored per account on VoiceML, which has no
// master-project inheritance hierarchy to enforce it. On non-dry-run updates
// the server responds 201 with update_count and update_request "accepted" (the
// flags then read back from phone_regions and the per-country rows).
//
// What is not migrated: Twilio countries that VoiceML does not list are
// reported StatusSkipped with the reason (never sent in the batch, where one
// unknown ISO code would fail everything) and produce StatusSkipped rather than
// an API failure; countries listed only on VoiceML are left untouched (they are
// not Twilio source items). Twilio's proprietary, dynamically updated blocklist
// (21216/13225 refusals) has no VoiceML equivalent. High-risk special prefixes
// are a read-only dataset on both sides: nothing to migrate.
type DialingPermissions struct{}

// Name implements Migrator.
func (DialingPermissions) Name() string { return "dialing-permissions" }

// Migrate implements Migrator.
func (DialingPermissions) Migrate(ctx context.Context, c *Clients, opts Options) (Result, error) {
	return migrateDialingPermissions(ctx, c.TwilioVoice, c.VoiceML.VoiceV1, opts)
}

func migrateDialingPermissions(ctx context.Context, src dialingPermSource, dst dialingPermDest, opts Options) (Result, error) {
	res := Result{Resource: "dialing-permissions"}

	srcCountries, err := src.ListDialingPermissionsCountry(&twvoice.ListDialingPermissionsCountryParams{})
	if err != nil {
		return res, fmt.Errorf("list Twilio dialing permissions countries: %w", err)
	}

	dstCountries, err := dialingPermAllCountries(ctx, dst)
	if err != nil {
		return res, fmt.Errorf("list VoiceML dialing permissions countries: %w", err)
	}

	dstByISO := make(map[string]dialingPermFlags, len(dstCountries))
	for _, c := range dstCountries {
		iso := strings.ToUpper(voiceml.StringValue(c.IsoCode))
		if iso != "" {
			dstByISO[iso] = dialingPermVoiceMLFlags(c)
		}
	}

	var batchEntries []dialingPermBulkEntry
	var batchIdx []int
	seen := make(map[string]bool, len(srcCountries))

	for _, c := range srcCountries {
		iso := strings.ToUpper(deref(c.IsoCode))
		if seen[iso] {
			continue
		}
		seen[iso] = true

		item := ItemResult{ID: iso}
		have, onDest := dstByISO[iso]
		want := dialingPermTwilioFlags(c)

		switch {
		case iso == "":
			item.Status = StatusFailed
			item.Detail = "source country has no iso_code"
		case !onDest:
			item.Status = StatusSkipped
			item.Detail = "country is not listed by VoiceML and cannot be updated there"
		case want == have:
			item.Status = StatusSkipped
			item.Detail = "already equal on VoiceML"
		default:
			item.Status = StatusPlanned
			item.Detail = dialingPermChangeDetail(iso, want, have)
			if !opts.DryRun {
				batchIdx = append(batchIdx, len(res.Items))
				batchEntries = append(batchEntries, dialingPermBulkEntry{
					IsoCode:                         iso,
					LowRiskNumbersEnabled:           want.low,
					HighRiskSpecialNumbersEnabled:   want.special,
					HighRiskTollfraudNumbersEnabled: want.tollfraud,
				})
			}
		}

		res.Items = append(res.Items, item)
	}

	if len(batchEntries) > 0 {
		dialingPermApplyBulk(ctx, dst, batchEntries, batchIdx, res.Items)
	}

	res.Items = append(res.Items, dialingPermInheritanceItem(ctx, src, dst, opts.DryRun))

	return res, nil
}

// dialingPermAllCountries reads every page of VoiceML's DialingPermissions
// Countries list. The server returns every match on one page unless PageSize
// limits it; PageSize is set to 1000 (server maximum) and Meta.NextPageURL is
// followed via its PageToken and Page parameters, stopping on an empty or
// repeated link.
func dialingPermAllCountries(ctx context.Context, dst dialingPermDest) ([]voiceml.VoiceV1DialingPermissionsCountry, error) {
	pageSize := voiceml.Int(dialingPermPageSize)
	params := voiceml.ListVoiceV1DialingPermissionsCountriesParams{
		ListPageParams: voiceml.ListPageParams{PageSize: pageSize},
	}
	seenLinks := make(map[string]bool)
	var out []voiceml.VoiceV1DialingPermissionsCountry

	for {
		page, err := dst.ListDialingPermissionsCountries(ctx, params)
		if err != nil {
			return nil, err
		}
		if page == nil {
			return out, nil
		}
		out = append(out, page.Content...)

		nextURL := voiceml.StringValue(page.Meta.NextPageURL)
		if nextURL == "" || seenLinks[nextURL] {
			return out, nil
		}
		seenLinks[nextURL] = true

		params, err = dialingPermNextPageParams(nextURL, pageSize)
		if err != nil {
			return nil, err
		}
	}
}

func dialingPermNextPageParams(rawURL string, pageSize *int) (voiceml.ListVoiceV1DialingPermissionsCountriesParams, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return voiceml.ListVoiceV1DialingPermissionsCountriesParams{}, fmt.Errorf("parse VoiceML countries next page URL: %w", err)
	}
	q := u.Query()
	params := voiceml.ListVoiceV1DialingPermissionsCountriesParams{
		ListPageParams: voiceml.ListPageParams{
			PageSize:  pageSize,
			PageToken: q.Get("PageToken"),
		},
	}
	if n, convErr := strconv.Atoi(q.Get("Page")); convErr == nil {
		params.Page = voiceml.Int(n)
	}
	return params, nil
}

func dialingPermApplyBulk(ctx context.Context, dst dialingPermDest, entries []dialingPermBulkEntry, idx []int, items []ItemResult) {
	// string and bool fields never fail json.Marshal.
	if b, mErr := json.Marshal(entries); mErr == nil {
		_, err := dst.CreateDialingPermissionsBulkCountryUpdate(ctx, voiceml.CreateVoiceV1DialingPermissionsBulkCountryUpdateParams{
			UpdateRequest: string(b),
		})
		for _, i := range idx {
			if err != nil {
				items[i].Status = StatusFailed
				items[i].Detail = err.Error()
			} else {
				items[i].Status = StatusCreated
			}
		}
	}
}

func dialingPermInheritanceItem(ctx context.Context, src dialingPermSource, dst dialingPermDest, dryRun bool) ItemResult {
	item := ItemResult{ID: dialingPermInheritanceID}

	srcSettings, err := src.FetchDialingPermissionsSettings()
	if err != nil {
		item.Status = StatusFailed
		item.Detail = fmt.Sprintf("fetch Twilio dialing permissions settings: %v", err)
		return item
	}

	dstSettings, err := dst.FetchSettings(ctx)
	if err != nil {
		item.Status = StatusFailed
		item.Detail = fmt.Sprintf("fetch VoiceML dialing permissions settings: %v", err)
		return item
	}

	var want, have bool
	if srcSettings != nil {
		want = voiceml.BoolValue(srcSettings.DialingPermissionsInheritance)
	}
	if dstSettings != nil {
		have = voiceml.BoolValue(dstSettings.DialingPermissionsInheritance)
	}

	switch {
	case want == have:
		item.Status = StatusSkipped
		item.Detail = "already equal on VoiceML"
	case dryRun:
		item.Status = StatusPlanned
		item.Detail = dialingPermInheritanceDetail(want, true)
	default:
		if _, uErr := dst.UpdateSettings(ctx, voiceml.UpdateVoiceV1SettingsParams{
			DialingPermissionsInheritance: voiceml.Bool(want),
		}); uErr != nil {
			item.Status = StatusFailed
			item.Detail = uErr.Error()
			return item
		}
		item.Status = StatusCreated
		item.Detail = dialingPermInheritanceDetail(want, false)
	}

	return item
}

func dialingPermInheritanceDetail(want bool, dryRun bool) string {
	verb := "set"
	if dryRun {
		verb = "would set"
	}
	return fmt.Sprintf("%s dialing_permissions_inheritance=%t (VoiceML stores it per account; it has no master-project inheritance hierarchy to enforce it)", verb, want)
}

func dialingPermTwilioFlags(c twvoice.VoiceV1DialingPermissionsCountry) dialingPermFlags {
	return dialingPermFlags{
		low:       voiceml.BoolValue(c.LowRiskNumbersEnabled),
		special:   voiceml.BoolValue(c.HighRiskSpecialNumbersEnabled),
		tollfraud: voiceml.BoolValue(c.HighRiskTollfraudNumbersEnabled),
	}
}

func dialingPermVoiceMLFlags(c voiceml.VoiceV1DialingPermissionsCountry) dialingPermFlags {
	return dialingPermFlags{
		low:       voiceml.BoolValue(c.LowRiskNumbersEnabled),
		special:   voiceml.BoolValue(c.HighRiskSpecialNumbersEnabled),
		tollfraud: voiceml.BoolValue(c.HighRiskTollfraudNumbersEnabled),
	}
}

func dialingPermChangeDetail(iso string, want, have dialingPermFlags) string {
	notes := []string{fmt.Sprintf(
		"apply low_risk=%t, high_risk_special=%t, high_risk_tollfraud=%t",
		want.low, want.special, want.tollfraud,
	)}
	if want.low != have.low {
		notes = append(notes, dialingPermLowRiskNote(iso, want.low))
	}
	if want.tollfraud != have.tollfraud {
		notes = append(notes, "toll-fraud flag is stored and reported by VoiceML but toll-fraud ranges are not enforced on calls")
	}
	if iso == "US" && want.special && want.special != have.special {
		notes = append(notes, "NANP premium +1 900 numbers remain refused on VoiceML regardless of this flag (premium calling is off)")
	}
	return strings.Join(notes, "; ")
}

func dialingPermLowRiskNote(iso string, on bool) string {
	if dialingPermUsesRowLowRisk(iso) {
		return "low-risk is stored on the VoiceML country row (no phone_regions mapping; VoiceML's region check passes region-less countries)"
	}
	if on {
		return "low-risk is stored in the account's phone_regions on VoiceML: its regions are appended (also used for call region validation and shared with the admin panel); the current first region stays first unless phone_regions was empty"
	}
	return "low-risk is stored in the account's phone_regions on VoiceML: its regions are removed from phone_regions; WARNING: if a removed region is the account's first phone_regions entry (national-format default), the default shifts to the next remaining region, and an empty phone_regions disables outbound calls (the tenant API does not expose phone_regions order — verify phone_regions after applying)"
}

func dialingPermUsesRowLowRisk(iso string) bool {
	return iso == "QY" || iso == "VA"
}
