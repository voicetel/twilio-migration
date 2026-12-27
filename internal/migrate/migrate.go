// Package migrate moves account CONFIGURATION from a Twilio account to a
// VoiceML account. It reads resources from Twilio with the official twilio-go
// SDK and writes them to VoiceML with the official voiceml-go-sdk — VoiceML's
// REST API is Twilio-compatible, so the shapes line up.
//
// Note: this migrates configuration (phone numbers, TwiML apps, SIP trunking,
// messaging config). It does NOT migrate historical usage records; Twilio's
// Bulk Export covers those (Messages/Calls/Conferences/Participants) and they
// are activity logs, not importable configuration.
package migrate

import (
	"context"
	"slices"
)

// Options controls a migration run.
type Options struct {
	// DryRun reports what would change without writing to VoiceML.
	DryRun bool
}

// ItemStatus is the outcome for a single migrated resource instance.
type ItemStatus string

const (
	// StatusCreated: the resource was created on VoiceML.
	StatusCreated ItemStatus = "created"
	// StatusSkipped: an equivalent resource already exists on VoiceML.
	StatusSkipped ItemStatus = "skipped"
	// StatusPlanned: dry-run; the resource would be created.
	StatusPlanned ItemStatus = "planned"
	// StatusFailed: creating the resource on VoiceML failed.
	StatusFailed ItemStatus = "failed"
)

// ItemResult is the outcome for one source resource.
type ItemResult struct {
	// ID identifies the source resource to a human (phone number, friendly
	// name, SID, ...).
	ID     string
	Status ItemStatus
	// Detail carries an error message or an explanatory note.
	Detail string
}

// Result aggregates the per-item outcomes for one resource type.
type Result struct {
	Resource string
	Items    []ItemResult
}

// Count returns the number of items with the given status.
func (r Result) Count(s ItemStatus) int {
	n := 0
	for _, it := range r.Items {
		if it.Status == s {
			n++
		}
	}
	return n
}

// HasFailures reports whether any item failed.
func (r Result) HasFailures() bool { return r.Count(StatusFailed) > 0 }

// Migrator migrates one resource type from Twilio to VoiceML.
type Migrator interface {
	// Name is the stable, lower-case identifier used by --only and in output.
	Name() string
	// Migrate reads the resource from Twilio and writes it to VoiceML. A
	// returned error means the resource could not be enumerated at all;
	// per-item write failures are recorded in the Result, not returned.
	Migrate(ctx context.Context, c *Clients, opts Options) (Result, error)
}

// Default returns the migrators of a run that names none, in dependency order:
// a migrator that re-points references runs after those that migrate what they
// refer to.
func Default() []Migrator {
	return []Migrator{
		Applications{},
		// Bound to Applications.
		PhoneNumbers{},
		// Emergency caller IDs are PhoneNumbers.
		SIP{},
		// Sender pools hold PhoneNumbers.
		Messaging{},
		Queues{},
		IPRecords{},
		ConnectionPolicies{},
		// Refer to ConnectionPolicies and SIP domains.
		ByocTrunks{},
		// Bind IPRecords to SIP domains.
		SourceIPMappings{},
		// Set on PhoneNumbers and SIP domains.
		InboundRegions{},
		DialingPermissions{},
		RecordingConfigurations{},
		// Refer to Messaging services.
		Conversations{},
		// Fills the Services that Conversations creates.
		ConversationServices{},
		Assistants{},
	}
}

// OptIn returns the migrators that run only when they are named, because they
// do more than copy configuration: APIKeys issues new credentials.
func OptIn() []Migrator {
	return []Migrator{APIKeys{}}
}

// Select returns the migrators to run. Without names these are the defaults;
// otherwise the named ones among defaults and optIn, each once and in that
// order whatever the order of the names, since later ones depend on earlier
// ones. Names that match nothing are returned as unknown.
func Select(defaults, optIn []Migrator, only []string) (selected []Migrator, unknown []string) {
	if len(only) == 0 {
		return defaults, nil
	}

	wanted := make(map[string]bool, len(only))
	for _, name := range only {
		wanted[name] = true
	}
	known := make(map[string]bool)
	for _, m := range slices.Concat(defaults, optIn) {
		known[m.Name()] = true
		if wanted[m.Name()] {
			selected = append(selected, m)
		}
	}
	for _, name := range only {
		if !known[name] {
			unknown = append(unknown, name)
		}
	}
	return selected, unknown
}

// Run executes each migrator in turn and hands its Result to done as soon as it
// finishes, so that details which exist nowhere else (generated passwords) are
// not held back until the end of the run. A migrator that fails to enumerate
// its resource is recorded as a single failed item and does not stop the run.
//
// Once ctx is cancelled no further migrator starts, and Run returns ctx's
// error. The Result of a migrator already running is still handed to done.
func Run(ctx context.Context, c *Clients, migrators []Migrator, opts Options, done func(Result)) error {
	for _, m := range migrators {
		if err := ctx.Err(); err != nil {
			return err
		}
		res, err := m.Migrate(ctx, c, opts)
		if res.Resource == "" {
			res.Resource = m.Name()
		}
		if err != nil {
			res.Items = append(res.Items, ItemResult{
				ID:     m.Name(),
				Status: StatusFailed,
				Detail: err.Error(),
			})
		}
		done(res)
	}
	return ctx.Err()
}
