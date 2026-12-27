package migrate

import (
	"context"
	"fmt"

	twapi "github.com/twilio/twilio-go/rest/api/v2010"
	voiceml "github.com/voicetel/voiceml-go-sdk"
)

type queueSource interface {
	// ListQueue auto-paginates on the Twilio side via StreamQueue.
	ListQueue(params *twapi.ListQueueParams) ([]twapi.ApiV2010Queue, error)
}

type queueDest interface {
	List(ctx context.Context, params voiceml.ListPageParams) (*voiceml.QueueList, error)
	Create(ctx context.Context, params voiceml.CreateQueueParams) (*voiceml.Queue, error)
}

// queueIterator is implemented by the real QueuesService and reads every page.
// Fakes in tests need only implement queueDest.
type queueIterator interface {
	Iterate(ctx context.Context, params voiceml.ListPageParams) *voiceml.Pager[voiceml.Queue]
}

// allQueues reads every destination page when the destination supports
// Iterate, falling back to one List call for test fakes.
func allQueues(ctx context.Context, dst queueDest, params voiceml.ListPageParams) ([]voiceml.Queue, error) {
	if it, ok := dst.(queueIterator); ok {
		var out []voiceml.Queue
		for q, err := range it.Iterate(ctx, params).All() {
			if err != nil {
				return nil, err
			}
			out = append(out, q)
		}
		return out, nil
	}
	existing, err := dst.List(ctx, params)
	if err != nil {
		return nil, err
	}
	return existing.Queues, nil
}

// Queues migrates call Queues. Idempotent by friendly name: a queue whose
// friendly name already exists on VoiceML (on any destination page) is skipped.
// Source queues that share a non-empty friendly name are reported as failed for
// renaming, because VoiceML queue friendly names must be unique and the source
// queues cannot be told apart.
//
// Copied: FriendlyName and MaxSize (when > 0; VoiceML accepts 1-5000 and
// defaults MaxSize to 1000 when omitted, matching Twilio's default of 1000 and
// maximum of 5000). Twilio fields with no destination: CurrentSize and
// AverageWaitTime are live queue statistics rather than configuration, and
// AccountSid, DateCreated, DateUpdated, Sid and Uri are server-assigned metadata.
type Queues struct{}

// Name implements Migrator.
func (Queues) Name() string { return "queues" }

// Migrate implements Migrator.
func (Queues) Migrate(ctx context.Context, c *Clients, opts Options) (Result, error) {
	return migrateQueues(ctx, c.Twilio, c.VoiceML.Queues, opts)
}

func migrateQueues(ctx context.Context, src queueSource, dst queueDest, opts Options) (Result, error) {
	res := Result{Resource: "queues"}

	queues, err := src.ListQueue(&twapi.ListQueueParams{})
	if err != nil {
		return res, fmt.Errorf("list Twilio queues: %w", err)
	}

	existing, err := allQueues(ctx, dst, voiceml.ListPageParams{})
	if err != nil {
		return res, fmt.Errorf("list VoiceML queues: %w", err)
	}

	have := make(map[string]bool, len(existing))
	for _, q := range existing {
		have[voiceml.StringValue(q.FriendlyName)] = true
	}
	shared := sharedNames(queues, func(q twapi.ApiV2010Queue) string { return deref(q.FriendlyName) })

	for _, q := range queues {
		name := deref(q.FriendlyName)
		item := ItemResult{ID: name}

		switch {
		case name == "":
			item.Status = StatusFailed
			item.Detail = "source queue has no friendly_name"
		case shared[name]:
			item.Status = StatusFailed
			item.Detail = sharedNameDetail
		case have[name]:
			item.Status = StatusSkipped
			item.Detail = "already present on VoiceML"
		case opts.DryRun:
			item.Status = StatusPlanned
		default:
			params := voiceml.CreateQueueParams{FriendlyName: name}
			if q.MaxSize > 0 {
				ms := q.MaxSize
				params.MaxSize = &ms
			}
			if _, cErr := dst.Create(ctx, params); cErr != nil {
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
