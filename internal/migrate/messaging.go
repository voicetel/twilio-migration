package migrate

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	twmsg "github.com/twilio/twilio-go/rest/messaging/v1"
	voiceml "github.com/voicetel/voiceml-go-sdk"
)

type messagingSource interface {
	ListService(params *twmsg.ListServiceParams) ([]twmsg.MessagingV1Service, error)
	ListPhoneNumber(serviceSid string, params *twmsg.ListPhoneNumberParams) ([]twmsg.MessagingV1PhoneNumber, error)
}

type messagingDest interface {
	List(ctx context.Context, params voiceml.V1PageParams) (*voiceml.MessagingServiceList, error)
	Create(ctx context.Context, params voiceml.CreateMessagingServiceParams) (*voiceml.MessagingService, error)
	ListPhoneNumbers(ctx context.Context, serviceSid string, params voiceml.ListMessagingServicePhoneNumbersParams) (*voiceml.MessagingServicePhoneNumberList, error)
	CreatePhoneNumber(ctx context.Context, serviceSid string, params voiceml.CreateMessagingServicePhoneNumberParams) (*voiceml.MessagingServicePhoneNumber, error)
}

// messagingNumbers reads every VoiceML IncomingPhoneNumber page so sender pool
// entries can be mapped from E.164 to the number's PN SID.
type messagingNumbers interface {
	All(ctx context.Context) ([]voiceml.IncomingPhoneNumber, error)
}

// messagingPager follows the SDK's meta.next_page_url links, including their
// PageToken/Page parameters. The real *voiceml.Client implements it.
type messagingPager interface {
	NextPage(ctx context.Context, current voiceml.PageLinks, next any) (bool, error)
}

type messagingNumbersAdapter struct {
	svc *voiceml.IncomingPhoneNumbersService
}

func (a messagingNumbersAdapter) All(ctx context.Context) ([]voiceml.IncomingPhoneNumber, error) {
	var out []voiceml.IncomingPhoneNumber
	for num, err := range a.svc.Iterate(ctx, nil).All() {
		if err != nil {
			return nil, err
		}
		out = append(out, num)
	}
	return out, nil
}

// Messaging migrates Messaging Services: the webhook and send settings, plus
// each service's sender pool. Idempotent by friendly name for services and by
// the resolved IncomingPhoneNumber SID for pool entries. The sender pool is
// synced even when the service already exists on VoiceML. A service whose name
// another has, on either side, is reported as failed and its pool left alone.
//
// Short codes, alpha senders, channel senders and A2P registrations do not
// exist on VoiceML and are not migrated. Twilio's AdvancedOptOut setting is
// absent (it is a VoiceML extension with no Twilio source), and UsAppToPerson,
// URL, Links, AccountSid, DateCreated and DateUpdated are read-only metadata.
type Messaging struct{}

// Name implements Migrator.
func (Messaging) Name() string { return "messaging" }

// Migrate implements Migrator.
func (Messaging) Migrate(ctx context.Context, c *Clients, opts Options) (Result, error) {
	return migrateMessaging(ctx, c.TwilioMessaging, c.VoiceML.MessagingV1.Services, c.VoiceML, messagingNumbersAdapter{c.VoiceML.IncomingPhoneNumbers}, opts)
}

func migrateMessaging(ctx context.Context, src messagingSource, dst messagingDest, pager messagingPager, nums messagingNumbers, opts Options) (Result, error) {
	res := Result{Resource: "messaging"}

	services, err := src.ListService(&twmsg.ListServiceParams{})
	if err != nil {
		return res, fmt.Errorf("list Twilio messaging services: %w", err)
	}

	existing, err := listAllMessagingServices(ctx, dst, pager, voiceml.V1PageParams{})
	if err != nil {
		return res, fmt.Errorf("list VoiceML messaging services: %w", err)
	}

	shared := sharedNames(services, func(s twmsg.MessagingV1Service) string { return deref(s.FriendlyName) })
	sharedOnVoiceML := sharedNames(existing, func(s voiceml.MessagingService) string { return deref(s.FriendlyName) })
	sidByName := make(map[string]string, len(existing))
	present := make(map[string]bool, len(existing))
	for _, s := range existing {
		name := deref(s.FriendlyName)
		present[name] = true
		sidByName[name] = deref(s.Sid)
	}

	var pnSIDByNumber map[string]string
	numbersLoaded := false
	loadNumbers := func() error {
		if numbersLoaded {
			return nil
		}
		allNumbers, nErr := nums.All(ctx)
		if nErr != nil {
			return fmt.Errorf("list VoiceML phone numbers: %w", nErr)
		}
		pnSIDByNumber = make(map[string]string, len(allNumbers))
		for _, n := range allNumbers {
			pnSIDByNumber[deref(n.PhoneNumber)] = deref(n.Sid)
		}
		numbersLoaded = true
		return nil
	}

	for _, s := range services {
		name := deref(s.FriendlyName)
		item := ItemResult{ID: name}
		serviceSID := sidByName[name]

		switch {
		case name == "":
			item.Status = StatusFailed
			item.Detail = "source messaging service has no friendly_name"
		case shared[name] || sharedOnVoiceML[name]:
			// Its senders could end up in the other service's pool.
			item.Status = StatusFailed
			item.Detail = sharedOnVoiceMLDetail
			if shared[name] {
				item.Detail = sharedNameDetail
			}
			res.Items = append(res.Items, item)
			continue
		case present[name]:
			item.Status = StatusSkipped
			item.Detail = "already present on VoiceML"
		case opts.DryRun:
			item.Status = StatusPlanned
		default:
			created, cErr := dst.Create(ctx, messagingServiceParams(s, name))
			if cErr != nil {
				item.Status = StatusFailed
				item.Detail = cErr.Error()
			} else {
				item.Status = StatusCreated
				serviceSID = deref(created.Sid)
			}
		}
		res.Items = append(res.Items, item)

		// A service planned on dry-run has no VoiceML SID yet, but its source
		// sender pool is still read and planned against existing VoiceML numbers.
		planNewPool := opts.DryRun && !present[name] && name != ""
		if serviceSID == "" && !planNewPool {
			continue
		}
		entries, pErr := src.ListPhoneNumber(deref(s.Sid), &twmsg.ListPhoneNumberParams{})
		if pErr != nil {
			return res, fmt.Errorf("list Twilio sender pool for %s: %w", name, pErr)
		}
		if len(entries) == 0 {
			continue
		}
		if err := loadNumbers(); err != nil {
			return res, err
		}
		if err := migrateMessagingPool(ctx, dst, pager, opts, serviceSID, name, entries, pnSIDByNumber, &res); err != nil {
			return res, err
		}
	}

	return res, nil
}

func messagingServiceParams(s twmsg.MessagingV1Service, name string) voiceml.CreateMessagingServiceParams {
	params := voiceml.CreateMessagingServiceParams{
		FriendlyName:              name,
		InboundRequestURL:         s.InboundRequestUrl,
		InboundMethod:             s.InboundMethod,
		FallbackURL:               s.FallbackUrl,
		FallbackMethod:            s.FallbackMethod,
		StatusCallback:            s.StatusCallback,
		StickySender:              s.StickySender,
		MmsConverter:              s.MmsConverter,
		SmartEncoding:             s.SmartEncoding,
		ScanMessageContent:        s.ScanMessageContent,
		FallbackToLongCode:        s.FallbackToLongCode,
		AreaCodeGeomatch:          s.AreaCodeGeomatch,
		SynchronousValidation:     s.SynchronousValidation,
		Usecase:                   s.Usecase,
		UseInboundWebhookOnNumber: s.UseInboundWebhookOnNumber,
	}
	if s.ValidityPeriod > 0 {
		vp := s.ValidityPeriod
		params.ValidityPeriod = &vp
	}
	return params
}

func migrateMessagingPool(ctx context.Context, dst messagingDest, pager messagingPager, opts Options, voicemlServiceSID, serviceName string, numbers []twmsg.MessagingV1PhoneNumber, pnSIDByNumber map[string]string, res *Result) error {
	inPool := make(map[string]bool)
	// A service that only exists as a dry-run plan has no VoiceML SID and no
	// destination pool to read yet.
	if voicemlServiceSID != "" {
		existing, err := listAllMessagingPoolNumbers(ctx, dst, pager, voicemlServiceSID, voiceml.ListMessagingServicePhoneNumbersParams{})
		if err != nil {
			return fmt.Errorf("list VoiceML sender pool for %s: %w", serviceName, err)
		}
		for _, entry := range existing {
			inPool[entry.Sid] = true
		}
	}

	for _, num := range numbers {
		e164 := deref(num.PhoneNumber)
		id := "pool " + e164 + " (" + serviceName + ")"
		pnSID := pnSIDByNumber[e164]

		switch {
		case e164 == "":
			res.Items = append(res.Items, ItemResult{ID: "pool (" + serviceName + ")", Status: StatusFailed, Detail: "source sender pool entry has no phone_number"})
			continue
		case pnSID == "" && opts.DryRun:
			// A full run migrates the numbers before the pools.
			res.Items = append(res.Items, ItemResult{ID: id, Status: StatusPlanned, Detail: "phone number " + e164 + " has to be migrated to VoiceML first"})
			continue
		case pnSID == "":
			res.Items = append(res.Items, ItemResult{ID: id, Status: StatusFailed, Detail: "phone number " + e164 + " is not present on VoiceML; migrate phone numbers first"})
			continue
		case inPool[pnSID]:
			res.Items = append(res.Items, ItemResult{ID: id, Status: StatusSkipped, Detail: "already in this sender pool"})
			continue
		case opts.DryRun:
			res.Items = append(res.Items, ItemResult{ID: id, Status: StatusPlanned})
			continue
		}

		if _, cErr := dst.CreatePhoneNumber(ctx, voicemlServiceSID, voiceml.CreateMessagingServicePhoneNumberParams{PhoneNumberSid: pnSID}); cErr != nil {
			if skip, detail := messagingPoolErrorDetail(cErr); skip {
				res.Items = append(res.Items, ItemResult{ID: id, Status: StatusSkipped, Detail: detail})
			} else {
				res.Items = append(res.Items, ItemResult{ID: id, Status: StatusFailed, Detail: detail})
			}
		} else {
			res.Items = append(res.Items, ItemResult{ID: id, Status: StatusCreated})
		}
	}
	return nil
}

func messagingPoolErrorDetail(err error) (skip bool, detail string) {
	var apiErr *voiceml.APIError
	if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusConflict {
		switch apiErr.Code {
		case 21710:
			return true, "already in this sender pool (409/21710)"
		case 21712:
			return false, "phone number is already pooled under another Messaging Service (409/21712)"
		}
	}
	return false, err.Error()
}

func listAllMessagingServices(ctx context.Context, dst messagingDest, pager messagingPager, params voiceml.V1PageParams) ([]voiceml.MessagingService, error) {
	var out []voiceml.MessagingService
	page, err := dst.List(ctx, params)
	if err != nil {
		return nil, err
	}
	for {
		out = append(out, page.Services...)
		next := &voiceml.MessagingServiceList{}
		more, pErr := pager.NextPage(ctx, page.Meta, next)
		if pErr != nil {
			return nil, pErr
		}
		if !more {
			return out, nil
		}
		page = next
	}
}

func listAllMessagingPoolNumbers(ctx context.Context, dst messagingDest, pager messagingPager, serviceSID string, params voiceml.ListMessagingServicePhoneNumbersParams) ([]voiceml.MessagingServicePhoneNumber, error) {
	var out []voiceml.MessagingServicePhoneNumber
	page, err := dst.ListPhoneNumbers(ctx, serviceSID, params)
	if err != nil {
		return nil, err
	}
	for {
		out = append(out, page.PhoneNumbers...)
		next := &voiceml.MessagingServicePhoneNumberList{}
		more, pErr := pager.NextPage(ctx, page.Meta, next)
		if pErr != nil {
			return nil, pErr
		}
		if !more {
			return out, nil
		}
		page = next
	}
}
