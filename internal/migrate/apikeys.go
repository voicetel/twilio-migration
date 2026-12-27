package migrate

import (
	"context"
	"fmt"
	"net/url"
	"strings"

	twapi "github.com/twilio/twilio-go/rest/api/v2010"
	voiceml "github.com/voicetel/voiceml-go-sdk"
)

// apiKeySource is the slice of twilio-go used to read API keys. Twilio's
// ListKey auto-paginates through StreamKey and never returns key secrets.
type apiKeySource interface {
	ListKey(params *twapi.ListKeyParams) ([]twapi.ApiV2010Key, error)
}

// apiKeyDest is the slice of voiceml-go-sdk used to read and create API keys.
type apiKeyDest interface {
	List(ctx context.Context, params voiceml.ListPageParams) (*voiceml.KeyList, error)
	Create(ctx context.Context, params voiceml.CreateKeyParams) (*voiceml.NewKey, error)
}

// apiKeyIterator is implemented by the real Keys service and reads every page.
// Fakes that only implement apiKeyDest use the List page-token fallback.
type apiKeyIterator interface {
	Iterate(ctx context.Context, params voiceml.ListPageParams) *voiceml.Pager[voiceml.Key]
}

// APIKeys migrates Twilio API signing keys to VoiceML API signing keys by
// creating a new key on VoiceML for each unmatched source key. Twilio never
// exposes an existing key's secret, so every migrated key gets a freshly
// generated VoiceML secret. On a live create, VoiceML returns the new SID and
// secret once; both are reported once through ItemResult.Detail (the same
// channel SIP passwords use) and never written to errors or logs.
//
// Idempotency matches by friendly-name count across every destination page.
// When the source has N keys named X and VoiceML already has M keys named X,
// the first min(N, M) source keys with that name are skipped and only the
// excess max(0, N-M) are created, so a second run after success skips all of
// them. Duplicate friendly names are therefore expected and supported: their
// item IDs are suffixed per occurrence ("build", "build (2)", ...) and never
// contain key material.
//
// Source keys with an empty or whitespace-only friendly name have no stable
// natural key: they are never created and never counted toward name matches,
// and are reported as skipped with an explanatory detail.
//
// Dry-run reports the keys that would be minted as planned and never calls
// Create. Because running this migrator mints new credentials, it is opt-in
// rather than part of Default(): it runs only when explicitly selected.
type APIKeys struct{}

var _ Migrator = APIKeys{}

// Name implements Migrator.
func (APIKeys) Name() string { return "api-keys" }

// Migrate implements Migrator.
func (APIKeys) Migrate(ctx context.Context, c *Clients, opts Options) (Result, error) {
	return apiKeyMigrate(ctx, c.Twilio, c.VoiceML.Keys, opts)
}

func apiKeyMigrate(ctx context.Context, src apiKeySource, dst apiKeyDest, opts Options) (Result, error) {
	res := Result{Resource: "api-keys"}

	keys, err := src.ListKey(&twapi.ListKeyParams{})
	if err != nil {
		return res, fmt.Errorf("list Twilio API keys: %w", err)
	}

	existing, err := apiKeyListAll(ctx, dst, voiceml.ListPageParams{})
	if err != nil {
		return res, fmt.Errorf("list VoiceML API keys: %w", err)
	}

	have := make(map[string]int, len(existing))
	for _, k := range existing {
		name := voiceml.StringValue(k.FriendlyName)
		if strings.TrimSpace(name) == "" {
			continue
		}
		have[name]++
	}

	seen := make(map[string]int, len(keys))
	for _, k := range keys {
		name := deref(k.FriendlyName)
		idBase := name
		if strings.TrimSpace(name) == "" {
			idBase = "unnamed API key"
		}
		seen[idBase]++
		id := idBase
		if seen[idBase] > 1 {
			id = fmt.Sprintf("%s (%d)", idBase, seen[idBase])
		}

		item := ItemResult{ID: id}
		switch {
		case strings.TrimSpace(name) == "":
			item.Status = StatusSkipped
			item.Detail = "source API key has no friendly name; reported, not created"
		case have[name] > 0:
			have[name]--
			item.Status = StatusSkipped
			item.Detail = "already present on VoiceML"
		case opts.DryRun:
			item.Status = StatusPlanned
			item.Detail = "would create a new API key with a freshly generated secret"
		case ctx.Err() != nil:
			// Nothing is sent any more, so no key can have been created.
			item.Status = StatusFailed
			item.Detail = ctx.Err().Error()
		default:
			created, cErr := dst.Create(ctx, voiceml.CreateKeyParams{FriendlyName: &name})
			if cErr != nil {
				item.Status = StatusFailed
				item.Detail = apiKeyErrorDetail(cErr)
			} else {
				item.Status = StatusCreated
				item.Detail = fmt.Sprintf("SID: %s, NEW secret (save now, shown once): %s",
					voiceml.StringValue(created.Sid), voiceml.StringValue(created.Secret))
			}
		}

		res.Items = append(res.Items, item)
	}

	return res, nil
}

// apiKeyErrorDetail explains a key that was not created for certain. Without an
// answer from the API (connection lost, run interrupted) VoiceML may have created
// it all the same, but its secret was only in that answer. Later runs would then
// skip the key as present.
func apiKeyErrorDetail(err error) string {
	if refusedByVoiceML(err) {
		return err.Error()
	}
	return err.Error() + "; the key may have been created all the same, with a secret nobody has seen: if VoiceML lists it, delete it there before running again"
}

// apiKeyListAll reads every destination key page. It prefers Iterate and
// falls back to following PageToken in NextPageURI for List-only fakes, with a
// seen-token guard so a repeated token cannot loop forever.
func apiKeyListAll(ctx context.Context, dst apiKeyDest, params voiceml.ListPageParams) ([]voiceml.Key, error) {
	if it, ok := dst.(apiKeyIterator); ok {
		var out []voiceml.Key
		for k, err := range it.Iterate(ctx, params).All() {
			if err != nil {
				return nil, err
			}
			out = append(out, k)
		}
		return out, nil
	}

	var out []voiceml.Key
	seen := make(map[string]bool)
	for {
		page, err := dst.List(ctx, params)
		if err != nil {
			return nil, err
		}
		out = append(out, page.Keys...)

		next, err := apiKeyNextPageToken(page.NextPageURI)
		if err != nil {
			return nil, err
		}
		if next == "" || seen[next] {
			return out, nil
		}
		seen[next] = true
		params.PageToken = next
	}
}

func apiKeyNextPageToken(nextPageURI *string) (string, error) {
	uri := voiceml.StringValue(nextPageURI)
	if uri == "" {
		return "", nil
	}
	u, err := url.Parse(uri)
	if err != nil {
		return "", fmt.Errorf("parse next page URI: %w", err)
	}
	return u.Query().Get("PageToken"), nil
}
