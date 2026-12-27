package migrate

import (
	"context"
	"fmt"
	"strings"

	twapi "github.com/twilio/twilio-go/rest/api/v2010"
	voiceml "github.com/voicetel/voiceml-go-sdk"
)

// phoneSource is the slice of twilio-go used to read phone numbers.
type phoneSource interface {
	ListIncomingPhoneNumber(params *twapi.ListIncomingPhoneNumberParams) ([]twapi.ApiV2010IncomingPhoneNumber, error)
}

// phoneDest is the slice of voiceml-go-sdk used to read/write phone numbers.
type phoneDest interface {
	List(ctx context.Context, params *voiceml.ListIncomingPhoneNumbersParams) (*voiceml.IncomingPhoneNumbersList, error)
	Create(ctx context.Context, params voiceml.CreateIncomingPhoneNumberParams) (*voiceml.IncomingPhoneNumber, error)
}

// phoneIterator is implemented by the real IncomingPhoneNumbers service and
// reads every page. Fakes in tests need only implement phoneDest.
type phoneIterator interface {
	Iterate(ctx context.Context, params *voiceml.ListIncomingPhoneNumbersParams) *voiceml.Pager[voiceml.IncomingPhoneNumber]
}

// allPhoneNumbers reads every destination page when the destination supports
// Iterate, falling back to one List call for test fakes.
func allPhoneNumbers(ctx context.Context, dst phoneDest, params *voiceml.ListIncomingPhoneNumbersParams) ([]voiceml.IncomingPhoneNumber, error) {
	if it, ok := dst.(phoneIterator); ok {
		var out []voiceml.IncomingPhoneNumber
		for num, err := range it.Iterate(ctx, params).All() {
			if err != nil {
				return nil, err
			}
			out = append(out, num)
		}
		return out, nil
	}
	existing, err := dst.List(ctx, params)
	if err != nil {
		return nil, err
	}
	return existing.IncomingPhoneNumbers, nil
}

// PhoneNumbers migrates IncomingPhoneNumbers (DIDs): the number, voice and SMS
// request URLs with their fallbacks, the status callback, caller-ID lookup and
// any binding to a TwiML application. Idempotent: a number already present on
// VoiceML is skipped.
//
// A number bound to an application routes through that application, so its SID
// is re-pointed at the VoiceML application with the same friendly name, which
// needs Applications to have run first. A binding with no VoiceML match does
// not block the number: it is created without that reference and the item's
// detail explains which binding was dropped.
//
// Twilio fields with no destination on VoiceML: FriendlyName (VoiceML derives
// it from the number), TrunkSid, AddressSid/AddressRequirements, IdentitySid,
// BundleSid, EmergencyStatus/EmergencyAddressSid/EmergencyAddressStatus,
// VoiceReceiveMode, Origin, Beta, Type, Capabilities, Status, SubresourceURIs,
// AccountSid, ApiVersion, DateCreated, DateUpdated, Sid and Uri. VoiceML's
// create body accepts no fields for those.
type PhoneNumbers struct{}

// Name implements Migrator.
func (PhoneNumbers) Name() string { return "phone-numbers" }

// Migrate implements Migrator.
func (PhoneNumbers) Migrate(ctx context.Context, c *Clients, opts Options) (Result, error) {
	return migratePhoneNumbers(ctx, c.Twilio, c.VoiceML.IncomingPhoneNumbers, c.Twilio, c.VoiceML.Applications, opts)
}

func migratePhoneNumbers(ctx context.Context, src phoneSource, dst phoneDest, appSrc appSource, appDst appDest, opts Options) (Result, error) {
	res := Result{Resource: "phone-numbers"}

	nums, err := src.ListIncomingPhoneNumber(&twapi.ListIncomingPhoneNumberParams{})
	if err != nil {
		return res, fmt.Errorf("list Twilio phone numbers: %w", err)
	}

	existing, err := allPhoneNumbers(ctx, dst, &voiceml.ListIncomingPhoneNumbersParams{})
	if err != nil {
		return res, fmt.Errorf("list VoiceML phone numbers: %w", err)
	}

	have := make(map[string]bool, len(existing))
	for _, n := range existing {
		have[voiceml.StringValue(n.PhoneNumber)] = true
	}

	var appSIDs map[string]string
	if !opts.DryRun && bindsApplication(nums, have) {
		if appSIDs, err = applicationSIDMap(ctx, appSrc, appDst); err != nil {
			return res, err
		}
	}

	for _, n := range nums {
		pn := deref(n.PhoneNumber)
		item := ItemResult{ID: pn}

		switch {
		case pn == "":
			item.Status = StatusFailed
			item.Detail = "source phone number has no phone_number value"
		case have[pn]:
			item.Status = StatusSkipped
			item.Detail = "already present on VoiceML"
		case opts.DryRun:
			item.Status = StatusPlanned
		default:
			params, note := phoneNumberParams(n, pn, appSIDs)
			if _, cErr := dst.Create(ctx, params); cErr != nil {
				item.Status = StatusFailed
				item.Detail = phoneCreateErrorDetail(cErr)
			} else {
				item.Status = StatusCreated
				item.Detail = note
			}
		}

		res.Items = append(res.Items, item)
	}

	return res, nil
}

// bindsApplication reports whether a number still to be created is bound to a
// TwiML application, the only case that needs the application lookup.
func bindsApplication(nums []twapi.ApiV2010IncomingPhoneNumber, have map[string]bool) bool {
	for _, n := range nums {
		if have[deref(n.PhoneNumber)] {
			continue
		}

		if deref(n.VoiceApplicationSid) != "" || deref(n.SmsApplicationSid) != "" {
			return true
		}
	}

	return false
}

// phoneNumberParams maps a Twilio number onto VoiceML's create body, re-pointing
// its application bindings. Twilio reports an unset value as an empty string,
// which is left out rather than sent. The returned note records any
// application references that could not be resolved and were omitted.
func phoneNumberParams(n twapi.ApiV2010IncomingPhoneNumber, pn string, appSIDs map[string]string) (voiceml.CreateIncomingPhoneNumberParams, string) {
	voiceApp, voiceNote := remapApplication("voice", n.VoiceApplicationSid, appSIDs)
	smsApp, smsNote := remapApplication("SMS", n.SmsApplicationSid, appSIDs)
	notes := make([]string, 0, 2)
	if voiceNote != "" {
		notes = append(notes, voiceNote)
	}
	if smsNote != "" {
		notes = append(notes, smsNote)
	}

	return voiceml.CreateIncomingPhoneNumberParams{
		PhoneNumber:          pn,
		VoiceURL:             n.VoiceUrl,
		VoiceMethod:          n.VoiceMethod,
		VoiceFallbackURL:     n.VoiceFallbackUrl,
		VoiceFallbackMethod:  n.VoiceFallbackMethod,
		VoiceApplicationSid:  voiceApp,
		SmsURL:               nonEmpty(n.SmsUrl),
		SmsMethod:            nonEmpty(n.SmsMethod),
		SmsFallbackURL:       nonEmpty(n.SmsFallbackUrl),
		SmsFallbackMethod:    nonEmpty(n.SmsFallbackMethod),
		SmsApplicationSid:    smsApp,
		StatusCallback:       nonEmpty(n.StatusCallback),
		StatusCallbackMethod: nonEmpty(n.StatusCallbackMethod),
		VoiceCallerIDLookup:  n.VoiceCallerIdLookup,
	}, strings.Join(notes, "; ")
}

// remapApplication resolves a number's application binding to its VoiceML SID.
// No binding yields nil; a binding with no VoiceML match is omitted and
// described in the returned note.
func remapApplication(kind string, sid *string, appSIDs map[string]string) (*string, string) {
	if deref(sid) == "" {
		return nil, ""
	}

	mapped, ok := appSIDs[*sid]
	if !ok {
		return nil, fmt.Sprintf("%s application %s has no match on VoiceML; created without the %s application binding", kind, *sid, kind)
	}

	return &mapped, ""
}

// phoneCreateErrorDetail turns a create failure into an item detail. VoiceML
// answers 404 for numbers that are not on the caller's carrier account.
func phoneCreateErrorDetail(err error) string {
	if voiceml.IsNotFound(err) {
		return "number must be ported to VoiceTel first: VoiceML only accepts numbers on your carrier account"
	}
	return err.Error()
}

// nonEmpty returns s, or nil when it is nil or points at an empty string.
func nonEmpty(s *string) *string {
	if deref(s) == "" {
		return nil
	}

	return s
}

// deref returns the pointed-to string, or "" for a nil pointer.
func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
