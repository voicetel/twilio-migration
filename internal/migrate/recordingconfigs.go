package migrate

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	twclient "github.com/twilio/twilio-go/client"
	twvoicev2 "github.com/twilio/twilio-go/rest/voice/v2"
	voiceml "github.com/voicetel/voiceml-go-sdk"
)

const (
	recordingConfigTwilioListURL = "https://voice.twilio.com/v2/Configurations/Recording"
	recordingConfigPageSize      = 1000
)

// recordingConfigSource is the slice of twilio-go's Voice v2 service used to
// read Recording Configurations. twilio-go v1.34.1 has no
// ListRecordingConfiguration method and its VoiceV2Response model omits both
// id and unique_name, so the list endpoint is read through RequestHandler.
type recordingConfigSource interface {
	RequestHandler() *twclient.RequestHandler
}

// recordingConfigDest is the slice of voiceml-go-sdk used to read and create
// Recording Configurations.
type recordingConfigDest interface {
	List(ctx context.Context, params *voiceml.ListVoiceV2RecordingConfigurationsParams) (*voiceml.VoiceV2RecordingConfigurationList, error)
	Create(ctx context.Context, params voiceml.CreateVoiceV2RecordingConfigurationParams) (*voiceml.VoiceV2RecordingConfiguration, error)
}

// recordingConfigSourceItem is one Recording Configuration on the Twilio
// Voice v2 wire. Only the fields the migrator reads are decoded.
type recordingConfigSourceItem struct {
	ID            string                          `json:"id"`
	UniqueName    *string                         `json:"unique_name"`
	Description   *string                         `json:"description"`
	Configuration *twvoicev2.VoiceV2Configuration `json:"configuration"`
}

type recordingConfigSourceMeta struct {
	NextToken string `json:"next_token"`
}

type recordingConfigSourcePage struct {
	Content []recordingConfigSourceItem `json:"content"`
	Meta    *recordingConfigSourceMeta  `json:"meta"`
}

// RecordingConfigurations migrates Voice v2 Recording Configurations
// (/v2/Configurations/Recording): description and the full configuration
// object (configurationType, compositionPolicy channels/trim/track,
// callRecordingStatusCallback and conferenceRecordingStatusCallback
// url/method/events, features type/featureId/description and
// mediaTransformations type/mediaTransformationId/description). VoiceML
// drops unknown configuration keys and fills in no defaults.
//
// Idempotent by unique_name: every page of both sides is read, and an item
// whose non-empty unique_name already exists on VoiceML is skipped (it is
// never updated in place). A source item with a null or empty unique_name has
// no stable natural key and is never created: it is reported as StatusFailed
// explaining why.
//
// Twilio's account default recording configuration is NOT migrated. Twilio
// stores it apart from the list, at /v2/AccountDefaultConfiguration/Recording
// (and the Default alias /v2/Configurations/Recording/Default). VoiceML
// mounts only /v2/Configurations/Recording and its instance route: it has no
// account-default endpoint (Default answers 404 code 404) and refuses any
// unique_name starting with "default" (case-insensitive) with code 46002.
// Any listed source item with a default-prefixed unique_name is therefore not
// created (in dry-run too) and is reported as StatusFailed explaining the
// reservation.
//
// Field validation (configuration enums, callback URLs, feature and media
// transformation types/IDs, and non-reserved unique_name rules and uniqueness)
// is left to VoiceML on live creates: a refused item is reported as
// StatusFailed carrying the server's error code and message (for example
// 46001 invalid enum value, 46002 invalid name or callback URL, 20422 payload
// format, 20001 missing/invalid field, or 400 code 400 name already taken).
// Dry-run never writes and reports other missing items as StatusPlanned, so a
// dry-run can still plan an item that live validation later refuses.
type RecordingConfigurations struct{}

// Name implements Migrator.
func (RecordingConfigurations) Name() string { return "recording-configurations" }

// Migrate implements Migrator.
func (RecordingConfigurations) Migrate(ctx context.Context, c *Clients, opts Options) (Result, error) {
	return migrateRecordingConfigs(ctx, c.TwilioVoiceV2, c.VoiceML.VoiceV2RecordingConfigurations, opts)
}

func migrateRecordingConfigs(ctx context.Context, src recordingConfigSource, dst recordingConfigDest, opts Options) (Result, error) {
	res := Result{Resource: "recording-configurations"}

	items, err := listTwilioRecordingConfigs(src.RequestHandler())
	if err != nil {
		return res, fmt.Errorf("list Twilio recording configurations: %w", err)
	}

	existing, err := listVoiceMLRecordingConfigs(ctx, dst)
	if err != nil {
		return res, fmt.Errorf("list VoiceML recording configurations: %w", err)
	}

	have := make(map[string]bool, len(existing))
	for _, e := range existing {
		have[deref(e.UniqueName)] = true
	}

	for _, in := range items {
		name := deref(in.UniqueName)
		item := ItemResult{ID: recordingConfigItemID(in)}

		switch {
		case name == "":
			item.Status = StatusFailed
			item.Detail = "source recording configuration has no unique_name to key the migration by"
		case strings.HasPrefix(strings.ToLower(name), "default"):
			item.Status = StatusFailed
			item.Detail = fmt.Sprintf("unique_name %q uses the reserved default prefix: VoiceML refuses it (code 46002) and has no account-default recording configuration counterpart", name)
		case have[name]:
			item.Status = StatusSkipped
			item.Detail = "already present on VoiceML"
		case opts.DryRun:
			item.Status = StatusPlanned
		default:
			_, cErr := dst.Create(ctx, voiceml.CreateVoiceV2RecordingConfigurationParams{
				UniqueName:    in.UniqueName,
				Description:   in.Description,
				Configuration: recordingConfigObject(in.Configuration),
			})
			if cErr != nil {
				item.Status = StatusFailed
				item.Detail = cErr.Error()
			} else {
				have[name] = true
				item.Status = StatusCreated
			}
		}

		res.Items = append(res.Items, item)
	}

	return res, nil
}

// fetchTwilioRecordingConfigPage reads one page of Twilio Recording
// Configurations, using pageToken for pages after the first.
func fetchTwilioRecordingConfigPage(handler *twclient.RequestHandler, token string) (*recordingConfigSourcePage, error) {
	query := url.Values{"pageSize": []string{strconv.Itoa(recordingConfigPageSize)}}
	if token != "" {
		query.Set("pageToken", token)
	}
	headers := map[string]interface{}{"Content-Type": "application/json"}

	resp, err := handler.Get(recordingConfigTwilioListURL, query, headers, "")
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	var page recordingConfigSourcePage
	if err := json.NewDecoder(resp.Body).Decode(&page); err != nil {
		return nil, err
	}
	return &page, nil
}

// listTwilioRecordingConfigs reads every page of Twilio Recording
// Configurations by following meta.next_token as the pageToken query
// parameter. A repeated non-empty token ends the walk rather than looping.
func listTwilioRecordingConfigs(handler *twclient.RequestHandler) ([]recordingConfigSourceItem, error) {
	var (
		out   []recordingConfigSourceItem
		token string
	)
	for {
		page, err := fetchTwilioRecordingConfigPage(handler, token)
		if err != nil {
			return nil, err
		}
		out = append(out, page.Content...)

		next := ""
		if page.Meta != nil {
			next = page.Meta.NextToken
		}
		if next == "" || next == token {
			return out, nil
		}
		token = next
	}
}

// listVoiceMLRecordingConfigs reads every page of VoiceML Recording
// Configurations by following meta.next_token as pageToken. A repeated
// non-empty token ends the walk rather than looping.
func listVoiceMLRecordingConfigs(ctx context.Context, dst recordingConfigDest) ([]voiceml.VoiceV2RecordingConfiguration, error) {
	pageSize := recordingConfigPageSize
	var (
		out   []voiceml.VoiceV2RecordingConfiguration
		token string
	)
	for {
		params := voiceml.ListVoiceV2RecordingConfigurationsParams{PageSize: &pageSize}
		if token != "" {
			params.PageToken = &token
		}
		page, err := dst.List(ctx, &params)
		if err != nil {
			return nil, err
		}
		if page == nil {
			return out, nil
		}
		out = append(out, page.Content...)

		next := ""
		if page.Meta != nil {
			next = deref(page.Meta.NextToken)
		}
		if next == "" || next == token {
			return out, nil
		}
		token = next
	}
}

func recordingConfigItemID(in recordingConfigSourceItem) string {
	if name := deref(in.UniqueName); name != "" {
		return name
	}
	if in.ID != "" {
		return in.ID
	}
	return "recording configuration"
}

// recordingConfigObject maps a Twilio configuration object onto VoiceML's
// create body. A nil source configuration stays nil so VoiceML's own refusal
// (code 20001) is surfaced rather than inventing a configuration.
func recordingConfigObject(in *twvoicev2.VoiceV2Configuration) *voiceml.VoiceV2RecordingConfigurationObject {
	if in == nil {
		return nil
	}
	return &voiceml.VoiceV2RecordingConfigurationObject{
		ConfigurationType:                 in.ConfigurationType,
		CompositionPolicy:                 recordingConfigPolicy(in.CompositionPolicy),
		CallRecordingStatusCallback:       recordingConfigCallback(in.CallRecordingStatusCallback),
		ConferenceRecordingStatusCallback: recordingConfigCallback(in.ConferenceRecordingStatusCallback),
		Features:                          recordingConfigFeatures(in.Features),
		MediaTransformations:              recordingConfigMedia(in.MediaTransformations),
	}
}

func recordingConfigPolicy(p *twvoicev2.VoiceV2CompositionPolicy) *voiceml.VoiceV2RecordingCompositionPolicy {
	if p == nil {
		return nil
	}
	return &voiceml.VoiceV2RecordingCompositionPolicy{
		Channels: p.Channels,
		Track:    p.Track,
		Trim:     p.Trim,
	}
}

func recordingConfigCallback(cb *twvoicev2.VoiceV2StatusCallback) *voiceml.VoiceV2RecordingStatusCallback {
	if cb == nil {
		return nil
	}
	return &voiceml.VoiceV2RecordingStatusCallback{
		Events: cb.Events,
		Method: cb.Method,
		URL:    cb.Url,
	}
}

func recordingConfigFeatures(in *[]twvoicev2.VoiceV2Feature) []voiceml.VoiceV2RecordingFeature {
	if in == nil {
		return nil
	}
	var out []voiceml.VoiceV2RecordingFeature
	for _, f := range *in {
		typ, id := f.Type, f.FeatureId
		out = append(out, voiceml.VoiceV2RecordingFeature{
			Description: f.Description,
			FeatureID:   &id,
			Type:        &typ,
		})
	}
	return out
}

func recordingConfigMedia(in *[]twvoicev2.VoiceV2MediaTransformation) []voiceml.VoiceV2RecordingMediaTransformation {
	if in == nil {
		return nil
	}
	var out []voiceml.VoiceV2RecordingMediaTransformation
	for _, m := range *in {
		typ, id := m.Type, m.MediaTransformationId
		out = append(out, voiceml.VoiceV2RecordingMediaTransformation{
			Description:           m.Description,
			MediaTransformationID: &id,
			Type:                  &typ,
		})
	}
	return out
}
