package migrate

import (
	"context"
	"fmt"

	twapi "github.com/twilio/twilio-go/rest/api/v2010"
	voiceml "github.com/voicetel/voiceml-go-sdk"
)

// appSource is the slice of twilio-go used to read TwiML applications.
type appSource interface {
	ListApplication(params *twapi.ListApplicationParams) ([]twapi.ApiV2010Application, error)
}

// appDest is the slice of voiceml-go-sdk used to read/write applications.
type appDest interface {
	List(ctx context.Context, params voiceml.ListApplicationsParams) (*voiceml.ApplicationList, error)
	Create(ctx context.Context, params voiceml.ApplicationParams) (*voiceml.Application, error)
}

// applicationIterator is implemented by the real Applications service and
// reads every page. Fakes in tests need only implement appDest.
type applicationIterator interface {
	Iterate(ctx context.Context, params voiceml.ListApplicationsParams) *voiceml.Pager[voiceml.Application]
}

// allApplications reads every destination page when the destination supports
// Iterate, falling back to one List call for test fakes.
func allApplications(ctx context.Context, dst appDest, params voiceml.ListApplicationsParams) ([]voiceml.Application, error) {
	if it, ok := dst.(applicationIterator); ok {
		var out []voiceml.Application
		for app, err := range it.Iterate(ctx, params).All() {
			if err != nil {
				return nil, err
			}
			out = append(out, app)
		}
		return out, nil
	}
	existing, err := dst.List(ctx, params)
	if err != nil {
		return nil, err
	}
	return existing.Applications, nil
}

// Applications migrates TwiML Applications: friendly name, voice and SMS request
// URLs with their fallbacks, status callbacks, caller-ID lookup and the public
// Connect flag. Idempotent by friendly name: an application whose friendly name
// already exists on VoiceML is skipped. Twilio applications that share a friendly
// name are reported as failed, since nothing else tells them apart.
//
// Copied: FriendlyName, VoiceUrl, VoiceMethod, VoiceFallbackUrl,
// VoiceFallbackMethod, VoiceCallerIdLookup, StatusCallback,
// StatusCallbackMethod, MessageStatusCallback, SmsStatusCallback, SmsUrl,
// SmsMethod, SmsFallbackUrl, SmsFallbackMethod and
// PublicApplicationConnectEnabled. VoiceML's request-only StatusCallbackEvent
// has no Twilio application source.
//
// Twilio fields with no destination on VoiceML: AccountSid, ApiVersion,
// DateCreated, DateUpdated, Sid and Uri are server-assigned metadata and are
// left to the destination to generate.
type Applications struct{}

// Name implements Migrator.
func (Applications) Name() string { return "applications" }

// Migrate implements Migrator.
func (Applications) Migrate(ctx context.Context, c *Clients, opts Options) (Result, error) {
	return migrateApplications(ctx, c.Twilio, c.VoiceML.Applications, opts)
}

func migrateApplications(ctx context.Context, src appSource, dst appDest, opts Options) (Result, error) {
	res := Result{Resource: "applications"}

	apps, err := src.ListApplication(&twapi.ListApplicationParams{})
	if err != nil {
		return res, fmt.Errorf("list Twilio applications: %w", err)
	}

	existing, err := allApplications(ctx, dst, voiceml.ListApplicationsParams{})
	if err != nil {
		return res, fmt.Errorf("list VoiceML applications: %w", err)
	}

	have := make(map[string]bool, len(existing))
	for _, a := range existing {
		have[voiceml.StringValue(a.FriendlyName)] = true
	}

	shared := sharedNames(apps, twilioAppName)
	for _, a := range apps {
		name := deref(a.FriendlyName)
		item := ItemResult{ID: name}

		switch {
		case name == "":
			item.Status = StatusFailed
			item.Detail = "source application has no friendly_name"
		case shared[name]:
			item.Status = StatusFailed
			item.Detail = sharedNameDetail
		case have[name]:
			item.Status = StatusSkipped
			item.Detail = "already present on VoiceML"
		case opts.DryRun:
			item.Status = StatusPlanned
		default:
			if _, cErr := dst.Create(ctx, applicationParams(a)); cErr != nil {
				item.Status = StatusFailed
				item.Detail = cErr.Error()
			} else {
				item.Status = StatusCreated
			}
		}

		res.Items = append(res.Items, item)
	}

	return res, nil
}

// applicationParams maps a Twilio application onto VoiceML's create body. Twilio
// reports an unset URL as an empty string, which is left out rather than sent.
func applicationParams(a twapi.ApiV2010Application) voiceml.ApplicationParams {
	return voiceml.ApplicationParams{
		FriendlyName:                    a.FriendlyName,
		VoiceURL:                        a.VoiceUrl,
		VoiceMethod:                     a.VoiceMethod,
		VoiceFallbackURL:                nonEmpty(a.VoiceFallbackUrl),
		VoiceFallbackMethod:             nonEmpty(a.VoiceFallbackMethod),
		VoiceCallerIDLookup:             a.VoiceCallerIdLookup,
		StatusCallback:                  a.StatusCallback,
		StatusCallbackMethod:            a.StatusCallbackMethod,
		MessageStatusCallback:           nonEmpty(a.MessageStatusCallback),
		SmsStatusCallback:               nonEmpty(a.SmsStatusCallback),
		SmsURL:                          nonEmpty(a.SmsUrl),
		SmsMethod:                       nonEmpty(a.SmsMethod),
		SmsFallbackURL:                  nonEmpty(a.SmsFallbackUrl),
		SmsFallbackMethod:               nonEmpty(a.SmsFallbackMethod),
		PublicApplicationConnectEnabled: a.PublicApplicationConnectEnabled,
	}
}

// appLookupPageSize is the largest page the API serves, used for the
// application SID lookup listing.
const appLookupPageSize = 1000

// appBinding is where a reference to a Twilio application leads on VoiceML.
type appBinding struct {
	sid string // "" when it leads nowhere, which problem then explains
	// problem is why there is no SID.
	problem string
	// pending is set when migrating applications is all it takes.
	pending bool
}

// applicationBindings maps the SID of each Twilio application to the VoiceML
// application of the same friendly name. A name that several applications have,
// on either side, leads nowhere: a number bound to the wrong one of them would
// run another application's calls.
func applicationBindings(ctx context.Context, src appSource, dst appDest) (map[string]appBinding, error) {
	apps, err := src.ListApplication(&twapi.ListApplicationParams{})
	if err != nil {
		return nil, fmt.Errorf("list Twilio applications: %w", err)
	}

	pageSize := appLookupPageSize
	existing, err := allApplications(ctx, dst, voiceml.ListApplicationsParams{PageSize: &pageSize})
	if err != nil {
		return nil, fmt.Errorf("list VoiceML applications: %w", err)
	}

	sharedOnTwilio := sharedNames(apps, twilioAppName)
	sharedOnVoiceML := sharedNames(existing, voiceMLAppName)
	sidByName := make(map[string]string, len(existing))
	for _, a := range existing {
		sidByName[voiceMLAppName(a)] = deref(a.Sid)
	}

	out := make(map[string]appBinding, len(apps))
	for _, a := range apps {
		name := twilioAppName(a)
		b := appBinding{sid: sidByName[name]}
		switch {
		case name == "":
			b = appBinding{problem: "has no friendly name to find it by on VoiceML"}
		case sharedOnTwilio[name] || sharedOnVoiceML[name]:
			b = appBinding{problem: fmt.Sprintf("shares its name %q with another, so they cannot be told apart; rename one and run again", name)}
		case b.sid == "":
			b = appBinding{problem: fmt.Sprintf("(%s) is not on VoiceML; migrate applications first", name), pending: true}
		}
		out[deref(a.Sid)] = b
	}

	return out, nil
}

func twilioAppName(a twapi.ApiV2010Application) string { return deref(a.FriendlyName) }

func voiceMLAppName(a voiceml.Application) string { return deref(a.FriendlyName) }
