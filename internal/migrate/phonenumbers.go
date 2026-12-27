package migrate

import (
	"context"
	"errors"
	"fmt"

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
// needs Applications to have run first. A number whose binding has no VoiceML
// match, or several, is reported as failed and not created: a later run would
// skip it as present and leave it unbound for good.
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

	var apps map[string]appBinding
	if bindsApplication(nums, have) {
		if apps, err = applicationBindings(ctx, appSrc, appDst); err != nil {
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
		default:
			item.Status, item.Detail = createPhoneNumber(ctx, dst, n, apps, opts)
		}

		res.Items = append(res.Items, item)
	}

	return res, nil
}

// portingNote goes with every planned number. Only the create tells whether a
// number is on the carrier account, so a dry run cannot say more.
const portingNote = "has to be on your VoiceTel carrier account by then: VoiceML refuses numbers that are not ported"

// createPhoneNumber creates one number that VoiceML does not have, or plans it.
func createPhoneNumber(ctx context.Context, dst phoneDest, n twapi.ApiV2010IncomingPhoneNumber, apps map[string]appBinding, opts Options) (ItemStatus, string) {
	voice, voiceErr := resolveApplication("voice", n.VoiceApplicationSid, apps)
	sms, smsErr := resolveApplication("SMS", n.SmsApplicationSid, apps)
	unresolved := errors.Join(voiceErr, smsErr)

	if opts.DryRun && (voiceErr == nil || voice.pending) && (smsErr == nil || sms.pending) {
		// A full run migrates the applications before the numbers.
		if unresolved != nil {
			return StatusPlanned, unresolved.Error() + "; " + portingNote
		}
		return StatusPlanned, portingNote
	}
	if unresolved != nil {
		return StatusFailed, unresolved.Error()
	}

	if _, err := dst.Create(ctx, phoneNumberParams(n, voice.sid, sms.sid)); err != nil {
		return StatusFailed, phoneCreateErrorDetail(err)
	}
	return StatusCreated, ""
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

// phoneNumberParams maps a Twilio number onto VoiceML's create body, with the
// VoiceML SIDs of the applications it is bound to. Twilio reports an unset value
// as an empty string, which is left out rather than sent.
func phoneNumberParams(n twapi.ApiV2010IncomingPhoneNumber, voiceApp, smsApp string) voiceml.CreateIncomingPhoneNumberParams {
	return voiceml.CreateIncomingPhoneNumberParams{
		PhoneNumber:          deref(n.PhoneNumber),
		VoiceURL:             nonEmpty(n.VoiceUrl),
		VoiceMethod:          nonEmpty(n.VoiceMethod),
		VoiceFallbackURL:     nonEmpty(n.VoiceFallbackUrl),
		VoiceFallbackMethod:  nonEmpty(n.VoiceFallbackMethod),
		VoiceApplicationSid:  nonEmpty(&voiceApp),
		SmsURL:               nonEmpty(n.SmsUrl),
		SmsMethod:            nonEmpty(n.SmsMethod),
		SmsFallbackURL:       nonEmpty(n.SmsFallbackUrl),
		SmsFallbackMethod:    nonEmpty(n.SmsFallbackMethod),
		SmsApplicationSid:    nonEmpty(&smsApp),
		StatusCallback:       nonEmpty(n.StatusCallback),
		StatusCallbackMethod: nonEmpty(n.StatusCallbackMethod),
		VoiceCallerIDLookup:  n.VoiceCallerIdLookup,
	}
}

// resolveApplication finds the VoiceML application for one of a number's
// bindings. A number without that binding gets an empty one and no error.
func resolveApplication(kind string, sid *string, apps map[string]appBinding) (appBinding, error) {
	if deref(sid) == "" {
		return appBinding{}, nil
	}

	b, ok := apps[*sid]
	if !ok {
		b.problem = "is not in the Twilio account"
	}
	if b.sid == "" {
		return b, fmt.Errorf("%s application %s %s", kind, *sid, b.problem)
	}

	return b, nil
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
