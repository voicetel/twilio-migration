package migrate

import (
	"context"
	"fmt"

	twvoice "github.com/twilio/twilio-go/rest/voice/v1"
	voiceml "github.com/voicetel/voiceml-go-sdk"
)

// connPolicySource is the slice of twilio-go used to read Voice v1
// Connection Policies and their Targets. Both List methods auto-paginate on
// the Twilio side via their Stream methods.
type connPolicySource interface {
	ListConnectionPolicy(params *twvoice.ListConnectionPolicyParams) ([]twvoice.VoiceV1ConnectionPolicy, error)
	ListConnectionPolicyTarget(connectionPolicySid string, params *twvoice.ListConnectionPolicyTargetParams) ([]twvoice.VoiceV1ConnectionPolicyTarget, error)
}

// connPolicyDest is the slice of voiceml-go-sdk used to read/write
// Connection Policies and their nested Targets. The List methods return one
// page at a time, following meta.next_page_url's cursor.
type connPolicyDest interface {
	ListConnectionPolicies(ctx context.Context, params voiceml.V1PageParams) (*voiceml.VoiceV1ConnectionPolicyList, error)
	CreateConnectionPolicy(ctx context.Context, params voiceml.CreateVoiceV1ConnectionPolicyParams) (*voiceml.VoiceV1ConnectionPolicy, error)
	ListConnectionPolicyTargets(ctx context.Context, connectionPolicySid string, params voiceml.V1PageParams) (*voiceml.VoiceV1ConnectionPolicyTargetList, error)
	CreateConnectionPolicyTarget(ctx context.Context, connectionPolicySid string, params voiceml.CreateVoiceV1ConnectionPolicyTargetParams) (*voiceml.VoiceV1ConnectionPolicyTarget, error)
}

func allConnectionPolicies(ctx context.Context, dst connPolicyDest) ([]voiceml.VoiceV1ConnectionPolicy, error) {
	return listAllVoiceV1(ctx, func(ctx context.Context, params voiceml.V1PageParams) ([]voiceml.VoiceV1ConnectionPolicy, voiceml.VoiceV1Meta, error) {
		page, err := dst.ListConnectionPolicies(ctx, params)
		if err != nil {
			return nil, voiceml.VoiceV1Meta{}, err
		}
		return page.ConnectionPolicies, page.Meta, nil
	})
}

func allConnectionPolicyTargets(ctx context.Context, dst connPolicyDest, policySID string) ([]voiceml.VoiceV1ConnectionPolicyTarget, error) {
	return listAllVoiceV1(ctx, func(ctx context.Context, params voiceml.V1PageParams) ([]voiceml.VoiceV1ConnectionPolicyTarget, voiceml.VoiceV1Meta, error) {
		page, err := dst.ListConnectionPolicyTargets(ctx, policySID, params)
		if err != nil {
			return nil, voiceml.VoiceV1Meta{}, err
		}
		return page.Targets, page.Meta, nil
	})
}

// ConnectionPolicies migrates Voice v1 Connection Policies and their nested
// Targets. Policies are idempotent by friendly name across every destination
// page; Targets are idempotent by SIP URI count across every destination target
// page within their policy. Existing policies also have their missing targets
// synced. A policy whose name another has, on either side, is reported as
// failed: treating the two as one would send calls to each other's targets.
//
// Policy fields copied: FriendlyName (the only field in
// CreateVoiceV1ConnectionPolicyParams). Other Twilio policy fields (AccountSid,
// DateCreated, DateUpdated, Links, Sid, Url) are server-assigned metadata or
// links with no create destination.
//
// Target fields copied: Target, FriendlyName, Priority (always set, including
// explicit 0; Twilio range is 0-65535 with default 10 and lower = higher
// priority, whereas VoiceML defaults an omitted Priority to 10), Weight
// (always set; Twilio range 1-65535, default 10) and Enabled. Other Twilio
// target fields (AccountSid, Sid, DateCreated, DateUpdated, Url) are
// server-assigned metadata, and ConnectionPolicySid is replaced by nesting the
// target under the destination policy.
//
// On dry-run, targets of policies not yet on VoiceML are planned from the
// source without reading or writing destination targets under an empty SID.
// Produces SIDs a future byoc-trunks migrator will need to re-point, so this
// runs before any resource that references a connection policy.
type ConnectionPolicies struct{}

// Name implements Migrator.
func (ConnectionPolicies) Name() string { return "connection-policies" }

// Migrate implements Migrator.
func (ConnectionPolicies) Migrate(ctx context.Context, c *Clients, opts Options) (Result, error) {
	return migrateConnectionPolicies(ctx, c.TwilioVoice, c.VoiceML.VoiceV1, opts)
}

func twilioPolicyName(p twvoice.VoiceV1ConnectionPolicy) string { return deref(p.FriendlyName) }

func voiceMLPolicyName(p voiceml.VoiceV1ConnectionPolicy) string { return deref(p.FriendlyName) }

// sharedOnVoiceMLDetail explains an item whose counterpart cannot be told.
const sharedOnVoiceMLDetail = "several items on VoiceML have this name, so its counterpart cannot be told; rename or delete the others and run again"

func migrateConnectionPolicies(ctx context.Context, src connPolicySource, dst connPolicyDest, opts Options) (Result, error) {
	res := Result{Resource: "connection-policies"}

	policies, err := src.ListConnectionPolicy(&twvoice.ListConnectionPolicyParams{})
	if err != nil {
		return res, fmt.Errorf("list Twilio connection policies: %w", err)
	}

	existing, err := allConnectionPolicies(ctx, dst)
	if err != nil {
		return res, fmt.Errorf("list VoiceML connection policies: %w", err)
	}
	shared := sharedNames(policies, twilioPolicyName)
	sharedOnVoiceML := sharedNames(existing, voiceMLPolicyName)
	byName := make(map[string]string, len(existing))
	for _, p := range existing {
		byName[deref(p.FriendlyName)] = deref(p.Sid)
	}

	for _, p := range policies {
		name := deref(p.FriendlyName)
		newSID, ok := byName[name]
		item := ItemResult{ID: name}

		switch {
		case name == "":
			item.Status = StatusFailed
			item.Detail = "source connection policy has no friendly_name"
			res.Items = append(res.Items, item)
			continue
		case shared[name]:
			item.Status = StatusFailed
			item.Detail = sharedNameDetail
			res.Items = append(res.Items, item)
			continue
		case sharedOnVoiceML[name]:
			item.Status = StatusFailed
			item.Detail = sharedOnVoiceMLDetail
			res.Items = append(res.Items, item)
			continue
		case ok:
			item.Status = StatusSkipped
			item.Detail = "already present on VoiceML"
		case opts.DryRun:
			item.Status = StatusPlanned
		default:
			created, cErr := dst.CreateConnectionPolicy(ctx, voiceml.CreateVoiceV1ConnectionPolicyParams{FriendlyName: &name})
			if cErr != nil {
				item.Status = StatusFailed
				item.Detail = cErr.Error()
				res.Items = append(res.Items, item)
				continue
			}
			newSID = deref(created.Sid)
			byName[name] = newSID
			item.Status = StatusCreated
		}
		res.Items = append(res.Items, item)

		if newSID != "" || opts.DryRun {
			if err := migrateConnectionPolicyTargets(ctx, src, dst, deref(p.Sid), name, newSID, opts, &res); err != nil {
				return res, err
			}
		}
	}

	return res, nil
}

// migrateConnectionPolicyTargets copies the Targets of one Twilio connection
// policy into the corresponding VoiceML policy (voicemlPolicySid). Idempotent
// by SIP URI target count within its policy: each existing VoiceML target with
// a given URI accounts for one source target with that URI, and excess source
// targets are created (or planned on dry-run). When voicemlPolicySid is empty on
// a dry-run (a new policy), targets are planned from source without reading
// destination targets.
func migrateConnectionPolicyTargets(ctx context.Context, src connPolicySource, dst connPolicyDest, twilioPolicySid, policyLabel, voicemlPolicySid string, opts Options, res *Result) error {
	targets, err := src.ListConnectionPolicyTarget(twilioPolicySid, &twvoice.ListConnectionPolicyTargetParams{})
	if err != nil {
		return fmt.Errorf("list Twilio connection policy targets for %s: %w", policyLabel, err)
	}

	if voicemlPolicySid == "" && !opts.DryRun {
		return nil
	}

	have := make(map[string]int)
	if voicemlPolicySid != "" {
		existing, err := allConnectionPolicyTargets(ctx, dst, voicemlPolicySid)
		if err != nil {
			return fmt.Errorf("list VoiceML connection policy targets for %s: %w", policyLabel, err)
		}
		for _, t := range existing {
			have[deref(t.Target)]++
		}
	}

	for _, t := range targets {
		uri := deref(t.Target)
		id := "target " + uri + " (" + policyLabel + ")"

		switch {
		case uri == "":
			res.Items = append(res.Items, ItemResult{ID: id, Status: StatusFailed, Detail: "source target has no target URI"})
		case have[uri] > 0:
			have[uri]--
			res.Items = append(res.Items, ItemResult{ID: id, Status: StatusSkipped, Detail: "already present on VoiceML"})
		case opts.DryRun:
			res.Items = append(res.Items, ItemResult{ID: id, Status: StatusPlanned})
		default:
			params := voiceml.CreateVoiceV1ConnectionPolicyTargetParams{
				Target:       uri,
				FriendlyName: t.FriendlyName,
				Enabled:      t.Enabled,
			}
			params.Priority = &t.Priority
			params.Weight = &t.Weight
			if _, cErr := dst.CreateConnectionPolicyTarget(ctx, voicemlPolicySid, params); cErr != nil {
				res.Items = append(res.Items, ItemResult{ID: id, Status: StatusFailed, Detail: cErr.Error()})
			} else {
				res.Items = append(res.Items, ItemResult{ID: id, Status: StatusCreated})
			}
		}
	}

	return nil
}
