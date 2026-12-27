package migrate

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	twmsg "github.com/twilio/twilio-go/rest/messaging/v1"
	voiceml "github.com/voicetel/voiceml-go-sdk"
)

type fakeMsgSource struct {
	services     []twmsg.MessagingV1Service
	err          error
	phoneNumbers map[string][]twmsg.MessagingV1PhoneNumber
	poolErr      error
}

func (f fakeMsgSource) ListService(*twmsg.ListServiceParams) ([]twmsg.MessagingV1Service, error) {
	return f.services, f.err
}

func (f fakeMsgSource) ListPhoneNumber(serviceSid string, _ *twmsg.ListPhoneNumberParams) ([]twmsg.MessagingV1PhoneNumber, error) {
	if f.poolErr != nil {
		return nil, f.poolErr
	}
	return f.phoneNumbers[serviceSid], nil
}

type fakeMsgDest struct {
	existing        []voiceml.MessagingService
	serviceMeta     voiceml.VoiceV1Meta
	listErr         error
	createErr       error
	created         []voiceml.CreateMessagingServiceParams
	existingPool    map[string][]voiceml.MessagingServicePhoneNumber
	poolMeta        voiceml.VoiceV1Meta
	poolListErr     error
	poolCreateErr   error
	createdPool     map[string][]voiceml.CreateMessagingServicePhoneNumberParams
	poolListSIDs    []string
	poolCreateCalls int
}

func (f *fakeMsgDest) List(context.Context, voiceml.V1PageParams) (*voiceml.MessagingServiceList, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	return &voiceml.MessagingServiceList{Services: f.existing, Meta: f.serviceMeta}, nil
}

func (f *fakeMsgDest) Create(_ context.Context, p voiceml.CreateMessagingServiceParams) (*voiceml.MessagingService, error) {
	if f.createErr != nil {
		return nil, f.createErr
	}
	f.created = append(f.created, p)
	return &voiceml.MessagingService{Sid: strp("MGnew"), FriendlyName: strp(p.FriendlyName)}, nil
}

func (f *fakeMsgDest) ListPhoneNumbers(_ context.Context, serviceSid string, _ voiceml.ListMessagingServicePhoneNumbersParams) (*voiceml.MessagingServicePhoneNumberList, error) {
	f.poolListSIDs = append(f.poolListSIDs, serviceSid)
	if f.poolListErr != nil {
		return nil, f.poolListErr
	}
	return &voiceml.MessagingServicePhoneNumberList{PhoneNumbers: f.existingPool[serviceSid], Meta: f.poolMeta}, nil
}

func (f *fakeMsgDest) CreatePhoneNumber(_ context.Context, serviceSid string, p voiceml.CreateMessagingServicePhoneNumberParams) (*voiceml.MessagingServicePhoneNumber, error) {
	f.poolCreateCalls++
	if f.poolCreateErr != nil {
		return nil, f.poolCreateErr
	}
	if f.createdPool == nil {
		f.createdPool = map[string][]voiceml.CreateMessagingServicePhoneNumberParams{}
	}
	f.createdPool[serviceSid] = append(f.createdPool[serviceSid], p)
	return &voiceml.MessagingServicePhoneNumber{Sid: p.PhoneNumberSid}, nil
}

type fakeMsgNumbers struct {
	nums  []voiceml.IncomingPhoneNumber
	err   error
	calls int
}

func (f *fakeMsgNumbers) All(context.Context) ([]voiceml.IncomingPhoneNumber, error) {
	f.calls++
	if f.err != nil {
		return nil, f.err
	}
	return f.nums, nil
}

type fakeMsgPager struct {
	serviceNext map[string]*voiceml.MessagingServiceList
	poolNext    map[string]*voiceml.MessagingServicePhoneNumberList
	err         error
}

func (p *fakeMsgPager) NextPage(_ context.Context, current voiceml.PageLinks, next any) (bool, error) {
	meta, ok := current.(voiceml.VoiceV1Meta)
	if !ok || meta.NextPageURL == nil || *meta.NextPageURL == "" {
		return false, nil
	}
	if p.err != nil {
		return false, p.err
	}
	switch out := next.(type) {
	case *voiceml.MessagingServiceList:
		page := p.serviceNext[*meta.NextPageURL]
		if page == nil {
			return false, nil
		}
		*out = *page
		return true, nil
	case *voiceml.MessagingServicePhoneNumberList:
		page := p.poolNext[*meta.NextPageURL]
		if page == nil {
			return false, nil
		}
		*out = *page
		return true, nil
	}
	return false, nil
}

func TestMigrateMessaging(t *testing.T) {
	src := fakeMsgSource{services: []twmsg.MessagingV1Service{
		{FriendlyName: strp("Alerts"), InboundRequestUrl: strp("https://a.example/sms")},
		{FriendlyName: strp("Existing")}, // skip
		{FriendlyName: nil},              // fail
	}}
	dst := &fakeMsgDest{existing: []voiceml.MessagingService{{FriendlyName: strp("Existing")}}}

	res, err := migrateMessaging(context.Background(), src, dst, &fakeMsgPager{}, &fakeMsgNumbers{}, Options{})
	if err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if res.Count(StatusCreated) != 1 || res.Count(StatusSkipped) != 1 || res.Count(StatusFailed) != 1 {
		t.Errorf("counts: %+v", res)
	}
	if len(dst.created) != 1 || dst.created[0].InboundRequestURL == nil || *dst.created[0].InboundRequestURL != "https://a.example/sms" {
		t.Errorf("inbound url not mapped: %+v", dst.created)
	}
}

func TestMigrateMessagingDryRunAndErrors(t *testing.T) {
	src := fakeMsgSource{services: []twmsg.MessagingV1Service{{FriendlyName: strp("M")}}}
	dst := &fakeMsgDest{}
	res, err := migrateMessaging(context.Background(), src, dst, &fakeMsgPager{}, &fakeMsgNumbers{}, Options{DryRun: true})
	if err != nil || res.Count(StatusPlanned) != 1 {
		t.Fatalf("dry run: err=%v res=%+v", err, res)
	}
	if len(dst.created) != 0 || dst.poolCreateCalls != 0 || len(dst.poolListSIDs) != 0 {
		t.Errorf("dry run touched destination: created=%+v poolCreateCalls=%d poolListSIDs=%v", dst.created, dst.poolCreateCalls, dst.poolListSIDs)
	}

	unnamed := fakeMsgSource{
		services:     []twmsg.MessagingV1Service{{Sid: strp("MGnoname"), FriendlyName: nil}},
		phoneNumbers: map[string][]twmsg.MessagingV1PhoneNumber{"MGnoname": {{PhoneNumber: strp("+12025550100")}}},
	}
	nums := &fakeMsgNumbers{}
	dst = &fakeMsgDest{}
	res, err = migrateMessaging(context.Background(), unnamed, dst, &fakeMsgPager{}, nums, Options{DryRun: true})
	if err != nil || res.Count(StatusFailed) != 1 || len(res.Items) != 1 {
		t.Fatalf("dry run unnamed service: err=%v res=%+v", err, res)
	}
	if nums.calls != 0 || len(dst.poolListSIDs) != 0 {
		t.Errorf("unnamed service pool should not be planned: nums.calls=%d poolListSIDs=%v", nums.calls, dst.poolListSIDs)
	}

	res, _ = migrateMessaging(context.Background(), src, &fakeMsgDest{createErr: errors.New("x")}, &fakeMsgPager{}, &fakeMsgNumbers{}, Options{})
	if res.Count(StatusFailed) != 1 {
		t.Errorf("create error: %+v", res)
	}
	if _, err := migrateMessaging(context.Background(), fakeMsgSource{err: errors.New("d")}, &fakeMsgDest{}, &fakeMsgPager{}, &fakeMsgNumbers{}, Options{}); err == nil {
		t.Error("want source error")
	}
	if _, err := migrateMessaging(context.Background(), src, &fakeMsgDest{listErr: errors.New("d")}, &fakeMsgPager{}, &fakeMsgNumbers{}, Options{}); err == nil {
		t.Error("want dest list error")
	}
}

func TestMigrateMessaging_SharedNames(t *testing.T) {
	src := fakeMsgSource{
		services: []twmsg.MessagingV1Service{
			{Sid: strp("MG1"), FriendlyName: strp("Twin")}, {Sid: strp("MG2"), FriendlyName: strp("Twin")}, {Sid: strp("MG3"), FriendlyName: strp("Copied")},
		},
		phoneNumbers: map[string][]twmsg.MessagingV1PhoneNumber{
			"MG1": {{PhoneNumber: strp("+1")}}, "MG2": {{PhoneNumber: strp("+2")}}, "MG3": {{PhoneNumber: strp("+3")}},
		},
	}
	nums := &fakeMsgNumbers{nums: []voiceml.IncomingPhoneNumber{
		{Sid: strp("PN1"), PhoneNumber: strp("+1")}, {Sid: strp("PN2"), PhoneNumber: strp("+2")}, {Sid: strp("PN3"), PhoneNumber: strp("+3")},
	}}
	dst := &fakeMsgDest{existing: []voiceml.MessagingService{
		{Sid: strp("MGa"), FriendlyName: strp("Twin")}, {Sid: strp("MGb"), FriendlyName: strp("Copied")}, {Sid: strp("MGc"), FriendlyName: strp("Copied")},
	}}

	for _, dryRun := range []bool{false, true} {
		res, err := migrateMessaging(context.Background(), src, dst, &fakeMsgPager{}, nums, Options{DryRun: dryRun})
		if err != nil {
			t.Fatalf("migrate: %v", err)
		}
		want := []ItemResult{
			{ID: "Twin", Status: StatusFailed, Detail: sharedNameDetail},
			{ID: "Twin", Status: StatusFailed, Detail: sharedNameDetail},
			{ID: "Copied", Status: StatusFailed, Detail: sharedOnVoiceMLDetail},
		}
		if !slices.Equal(res.Items, want) {
			t.Errorf("dry run %v: items=%+v, want %+v", dryRun, res.Items, want)
		}
	}
	assertNoMsgWrites(t, dst)
}

func TestMessagingName(t *testing.T) {
	if (Messaging{}).Name() != "messaging" {
		t.Errorf("name=%q", (Messaging{}).Name())
	}
}

func TestMigrateMessaging_CopiesAllSettings(t *testing.T) {
	src := fakeMsgSource{services: []twmsg.MessagingV1Service{
		{
			FriendlyName:              strp("Full"),
			InboundRequestUrl:         strp("https://a.example/in"),
			InboundMethod:             strp("POST"),
			FallbackUrl:               strp("https://a.example/fb"),
			FallbackMethod:            strp("GET"),
			StatusCallback:            strp("https://a.example/status"),
			StickySender:              boolp(true),
			MmsConverter:              boolp(true),
			SmartEncoding:             boolp(true),
			ScanMessageContent:        strp("enabled"),
			FallbackToLongCode:        boolp(true),
			AreaCodeGeomatch:          boolp(true),
			SynchronousValidation:     boolp(true),
			ValidityPeriod:            3600,
			Usecase:                   strp("marketing"),
			UseInboundWebhookOnNumber: boolp(true),
		},
		{FriendlyName: strp("Zero"), ValidityPeriod: 0},
	}}
	dst := &fakeMsgDest{}

	if _, err := migrateMessaging(context.Background(), src, dst, &fakeMsgPager{}, &fakeMsgNumbers{}, Options{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if len(dst.created) != 2 {
		t.Fatalf("created=%+v", dst.created)
	}
	got := dst.created[0]
	if deref(got.InboundRequestURL) != "https://a.example/in" || deref(got.InboundMethod) != "POST" ||
		deref(got.FallbackURL) != "https://a.example/fb" || deref(got.FallbackMethod) != "GET" ||
		deref(got.StatusCallback) != "https://a.example/status" ||
		deref(got.ScanMessageContent) != "enabled" || deref(got.Usecase) != "marketing" {
		t.Errorf("string settings not mapped: %+v", got)
	}
	if got.ValidityPeriod == nil || *got.ValidityPeriod != 3600 {
		t.Errorf("ValidityPeriod=%v", got.ValidityPeriod)
	}
	for name, v := range map[string]*bool{
		"StickySender":              got.StickySender,
		"MmsConverter":              got.MmsConverter,
		"SmartEncoding":             got.SmartEncoding,
		"FallbackToLongCode":        got.FallbackToLongCode,
		"AreaCodeGeomatch":          got.AreaCodeGeomatch,
		"SynchronousValidation":     got.SynchronousValidation,
		"UseInboundWebhookOnNumber": got.UseInboundWebhookOnNumber,
	} {
		if v == nil || !*v {
			t.Errorf("%s=%v want true", name, v)
		}
	}
	if got.AdvancedOptOut != nil {
		t.Errorf("AdvancedOptOut should be unset, got %v", *got.AdvancedOptOut)
	}
	if dst.created[1].ValidityPeriod != nil {
		t.Errorf("zero validity period was sent: %v", *dst.created[1].ValidityPeriod)
	}
}

func TestMigrateMessaging_SyncsExistingServicePool(t *testing.T) {
	src := fakeMsgSource{
		services: []twmsg.MessagingV1Service{{Sid: strp("MGtw1"), FriendlyName: strp("Existing")}},
		phoneNumbers: map[string][]twmsg.MessagingV1PhoneNumber{"MGtw1": {
			{Sid: strp("PNpoolEntry"), PhoneNumber: strp("+12025550100")},
		}},
	}
	dst := &fakeMsgDest{existing: []voiceml.MessagingService{{Sid: strp("MGvm1"), FriendlyName: strp("Existing")}}}
	nums := &fakeMsgNumbers{nums: []voiceml.IncomingPhoneNumber{{Sid: strp("PN1"), PhoneNumber: strp("+12025550100")}}}

	res, err := migrateMessaging(context.Background(), src, dst, &fakeMsgPager{}, nums, Options{})
	if err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if res.Count(StatusSkipped) != 1 || res.Count(StatusCreated) != 1 {
		t.Errorf("result: %+v", res)
	}
	if len(dst.createdPool["MGvm1"]) != 1 || dst.createdPool["MGvm1"][0].PhoneNumberSid != "PN1" {
		t.Errorf("pool create=%+v", dst.createdPool)
	}
	if len(dst.created) != 0 {
		t.Errorf("existing service was recreated: %+v", dst.created)
	}
}

func TestMigrateMessaging_PoolSkipsExisting(t *testing.T) {
	src := fakeMsgSource{
		services: []twmsg.MessagingV1Service{{Sid: strp("MGtw1"), FriendlyName: strp("Svc")}},
		phoneNumbers: map[string][]twmsg.MessagingV1PhoneNumber{"MGtw1": {
			{PhoneNumber: strp("+12025550100")},
		}},
	}
	dst := &fakeMsgDest{
		existing: []voiceml.MessagingService{{Sid: strp("MGvm1"), FriendlyName: strp("Svc")}},
		existingPool: map[string][]voiceml.MessagingServicePhoneNumber{"MGvm1": {
			{Sid: "PN1", PhoneNumber: "+12025550100"},
		}},
	}
	nums := &fakeMsgNumbers{nums: []voiceml.IncomingPhoneNumber{{Sid: strp("PN1"), PhoneNumber: strp("+12025550100")}}}

	res, err := migrateMessaging(context.Background(), src, dst, &fakeMsgPager{}, nums, Options{})
	if err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if res.Count(StatusSkipped) != 2 || len(dst.createdPool) != 0 {
		t.Errorf("result=%+v createdPool=%+v", res, dst.createdPool)
	}
}

func TestMigrateMessaging_PoolErrors(t *testing.T) {
	cases := []struct {
		name       string
		err        error
		wantStatus ItemStatus
		wantDetail string
	}{
		{"same pool 21710", &voiceml.APIError{StatusCode: http.StatusConflict, Code: 21710, Message: "same"}, StatusSkipped, "21710"},
		{"other service 21712", &voiceml.APIError{StatusCode: http.StatusConflict, Code: 21712, Message: "other"}, StatusFailed, "another Messaging Service"},
		{"other error", errors.New("boom"), StatusFailed, "boom"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			src := fakeMsgSource{
				services: []twmsg.MessagingV1Service{{Sid: strp("MGtw1"), FriendlyName: strp("Svc")}},
				phoneNumbers: map[string][]twmsg.MessagingV1PhoneNumber{"MGtw1": {
					{PhoneNumber: strp("+12025550100")},
				}},
			}
			dst := &fakeMsgDest{
				existing:      []voiceml.MessagingService{{Sid: strp("MGvm1"), FriendlyName: strp("Svc")}},
				poolCreateErr: tc.err,
			}
			nums := &fakeMsgNumbers{nums: []voiceml.IncomingPhoneNumber{{Sid: strp("PN1"), PhoneNumber: strp("+12025550100")}}}

			res, err := migrateMessaging(context.Background(), src, dst, &fakeMsgPager{}, nums, Options{})
			if err != nil {
				t.Fatalf("migrate: %v", err)
			}
			poolItems := res.Items[1:]
			if len(poolItems) != 1 || poolItems[0].Status != tc.wantStatus || !strings.Contains(poolItems[0].Detail, tc.wantDetail) {
				t.Errorf("pool items=%+v", poolItems)
			}
		})
	}
}

func TestMigrateMessaging_PoolNumberMissingOnVoiceML(t *testing.T) {
	src := fakeMsgSource{
		services: []twmsg.MessagingV1Service{{Sid: strp("MGtw1"), FriendlyName: strp("Svc")}},
		phoneNumbers: map[string][]twmsg.MessagingV1PhoneNumber{"MGtw1": {
			{PhoneNumber: strp("+19999999999")},
		}},
	}
	dst := &fakeMsgDest{existing: []voiceml.MessagingService{{Sid: strp("MGvm1"), FriendlyName: strp("Svc")}}}

	res, err := migrateMessaging(context.Background(), src, dst, &fakeMsgPager{}, &fakeMsgNumbers{}, Options{})
	if err != nil {
		t.Fatalf("migrate should not fail hard: %v", err)
	}
	if res.Count(StatusFailed) != 1 || len(dst.createdPool) != 0 {
		t.Errorf("result=%+v createdPool=%+v", res, dst.createdPool)
	}
	if !strings.Contains(res.Items[1].Detail, "not present on VoiceML") {
		t.Errorf("detail=%q", res.Items[1].Detail)
	}
}

func TestMigrateMessaging_PoolDryRun(t *testing.T) {
	src := fakeMsgSource{
		services: []twmsg.MessagingV1Service{{Sid: strp("MGtw1"), FriendlyName: strp("Svc")}},
		phoneNumbers: map[string][]twmsg.MessagingV1PhoneNumber{"MGtw1": {
			{PhoneNumber: strp("+12025550100")},
			{PhoneNumber: strp("+12025550101")},
		}},
	}
	dst := &fakeMsgDest{
		existing: []voiceml.MessagingService{{Sid: strp("MGvm1"), FriendlyName: strp("Svc")}},
		existingPool: map[string][]voiceml.MessagingServicePhoneNumber{
			"MGvm1": {{Sid: "PN1", PhoneNumber: "+12025550100"}},
		},
	}
	nums := &fakeMsgNumbers{nums: []voiceml.IncomingPhoneNumber{
		{Sid: strp("PN1"), PhoneNumber: strp("+12025550100")},
		{Sid: strp("PN2"), PhoneNumber: strp("+12025550101")},
	}}

	res, err := migrateMessaging(context.Background(), src, dst, &fakeMsgPager{}, nums, Options{DryRun: true})
	if err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if res.Count(StatusPlanned) != 1 || res.Count(StatusSkipped) != 2 || res.Count(StatusCreated) != 0 {
		t.Errorf("result=%+v", res)
	}
	if res.Items[1].Status != StatusSkipped || res.Items[2].Status != StatusPlanned {
		t.Errorf("pool items=%+v", res.Items[1:])
	}
	if len(dst.created) != 0 || dst.poolCreateCalls != 0 || len(dst.createdPool) != 0 {
		t.Errorf("dry run created pool entries: %+v", dst)
	}
	if len(dst.poolListSIDs) != 1 || dst.poolListSIDs[0] != "MGvm1" {
		t.Errorf("poolListSIDs=%v", dst.poolListSIDs)
	}
}

func TestMigrateMessaging_DryRunNewServicePool(t *testing.T) {
	t.Run("two pool numbers on VoiceML", func(t *testing.T) {
		src := fakeMsgSource{
			services: []twmsg.MessagingV1Service{{Sid: strp("MGtwNew"), FriendlyName: strp("NewSvc")}},
			phoneNumbers: map[string][]twmsg.MessagingV1PhoneNumber{"MGtwNew": {
				{PhoneNumber: strp("+12025550100")},
				{PhoneNumber: strp("+12025550101")},
			}},
		}
		dst := &fakeMsgDest{}
		nums := &fakeMsgNumbers{nums: []voiceml.IncomingPhoneNumber{
			{Sid: strp("PN1"), PhoneNumber: strp("+12025550100")},
			{Sid: strp("PN2"), PhoneNumber: strp("+12025550101")},
		}}

		res, err := migrateMessaging(context.Background(), src, dst, &fakeMsgPager{}, nums, Options{DryRun: true})
		if err != nil {
			t.Fatalf("migrate: %v", err)
		}
		if len(res.Items) != 3 || res.Count(StatusPlanned) != 3 || res.Count(StatusCreated) != 0 || res.Count(StatusFailed) != 0 {
			t.Fatalf("result=%+v", res)
		}
		wantIDs := []string{"NewSvc", "pool +12025550100 (NewSvc)", "pool +12025550101 (NewSvc)"}
		for i, wantID := range wantIDs {
			if res.Items[i].ID != wantID || res.Items[i].Status != StatusPlanned {
				t.Errorf("item[%d]=%+v want ID %q planned", i, res.Items[i], wantID)
			}
		}
		if nums.calls != 1 {
			t.Errorf("nums.calls=%d want 1", nums.calls)
		}
		assertNoMsgWrites(t, dst)
	})

	t.Run("mixed new and existing services share number lookup", func(t *testing.T) {
		src := fakeMsgSource{
			services: []twmsg.MessagingV1Service{
				{Sid: strp("MGtwNew"), FriendlyName: strp("NewSvc")},
				{Sid: strp("MGtwOld"), FriendlyName: strp("OldSvc")},
			},
			phoneNumbers: map[string][]twmsg.MessagingV1PhoneNumber{
				"MGtwNew": {
					{PhoneNumber: strp("+12025550100")},
					{PhoneNumber: strp("+12025550102")},
				},
				"MGtwOld": {
					{PhoneNumber: strp("+12025550100")},
					{PhoneNumber: strp("+12025550101")},
				},
			},
		}
		dst := &fakeMsgDest{
			existing: []voiceml.MessagingService{{Sid: strp("MGvmOld"), FriendlyName: strp("OldSvc")}},
			existingPool: map[string][]voiceml.MessagingServicePhoneNumber{
				"MGvmOld": {{Sid: "PN1"}},
			},
		}
		nums := &fakeMsgNumbers{nums: []voiceml.IncomingPhoneNumber{
			{Sid: strp("PN1"), PhoneNumber: strp("+12025550100")},
			{Sid: strp("PN2"), PhoneNumber: strp("+12025550101")},
		}}

		res, err := migrateMessaging(context.Background(), src, dst, &fakeMsgPager{}, nums, Options{DryRun: true})
		if err != nil {
			t.Fatalf("migrate: %v", err)
		}
		if nums.calls != 1 {
			t.Errorf("nums.calls=%d want 1", nums.calls)
		}
		if len(res.Items) != 6 {
			t.Fatalf("items=%+v", res.Items)
		}
		want := []ItemResult{
			{ID: "NewSvc", Status: StatusPlanned},
			{ID: "pool +12025550100 (NewSvc)", Status: StatusPlanned},
			{ID: "pool +12025550102 (NewSvc)", Status: StatusPlanned, Detail: "phone number +12025550102 has to be migrated to VoiceML first"},
			{ID: "OldSvc", Status: StatusSkipped, Detail: "already present on VoiceML"},
			{ID: "pool +12025550100 (OldSvc)", Status: StatusSkipped, Detail: "already in this sender pool"},
			{ID: "pool +12025550101 (OldSvc)", Status: StatusPlanned},
		}
		for i, w := range want {
			if res.Items[i] != w {
				t.Errorf("item[%d]=%+v want %+v", i, res.Items[i], w)
			}
		}
		if len(dst.poolListSIDs) != 1 || dst.poolListSIDs[0] != "MGvmOld" {
			t.Errorf("poolListSIDs=%v want [MGvmOld]", dst.poolListSIDs)
		}
		if len(dst.created) != 0 || dst.poolCreateCalls != 0 {
			t.Errorf("dry run wrote to destination: %+v", dst)
		}
	})

	t.Run("entries missing phone_number or VoiceML number", func(t *testing.T) {
		src := fakeMsgSource{
			services: []twmsg.MessagingV1Service{{Sid: strp("MGtwNew"), FriendlyName: strp("NewSvc")}},
			phoneNumbers: map[string][]twmsg.MessagingV1PhoneNumber{"MGtwNew": {
				{PhoneNumber: nil},
				{PhoneNumber: strp("")},
				{PhoneNumber: strp("+19999999999")},
				{PhoneNumber: strp("+12025550100")},
			}},
		}
		dst := &fakeMsgDest{}
		nums := &fakeMsgNumbers{nums: []voiceml.IncomingPhoneNumber{
			{Sid: strp("PN1"), PhoneNumber: strp("+12025550100")},
		}}

		res, err := migrateMessaging(context.Background(), src, dst, &fakeMsgPager{}, nums, Options{DryRun: true})
		if err != nil {
			t.Fatalf("migrate: %v", err)
		}
		want := []ItemResult{
			{ID: "NewSvc", Status: StatusPlanned},
			{ID: "pool (NewSvc)", Status: StatusFailed, Detail: "source sender pool entry has no phone_number"},
			{ID: "pool (NewSvc)", Status: StatusFailed, Detail: "source sender pool entry has no phone_number"},
			{ID: "pool +19999999999 (NewSvc)", Status: StatusPlanned, Detail: "phone number +19999999999 has to be migrated to VoiceML first"},
			{ID: "pool +12025550100 (NewSvc)", Status: StatusPlanned},
		}
		if len(res.Items) != len(want) {
			t.Fatalf("items=%+v", res.Items)
		}
		for i, w := range want {
			if res.Items[i] != w {
				t.Errorf("item[%d]=%+v want %+v", i, res.Items[i], w)
			}
		}
		if nums.calls != 1 {
			t.Errorf("nums.calls=%d want 1", nums.calls)
		}
		assertNoMsgWrites(t, dst)
	})

	t.Run("only entry without phone_number still loads numbers", func(t *testing.T) {
		src := fakeMsgSource{
			services:     []twmsg.MessagingV1Service{{Sid: strp("MGtwNew"), FriendlyName: strp("NewSvc")}},
			phoneNumbers: map[string][]twmsg.MessagingV1PhoneNumber{"MGtwNew": {{PhoneNumber: nil}}},
		}
		dst := &fakeMsgDest{}
		nums := &fakeMsgNumbers{}

		res, err := migrateMessaging(context.Background(), src, dst, &fakeMsgPager{}, nums, Options{DryRun: true})
		if err != nil {
			t.Fatalf("migrate: %v", err)
		}
		if res.Count(StatusPlanned) != 1 || res.Count(StatusFailed) != 1 || nums.calls != 1 {
			t.Errorf("res=%+v nums.calls=%d", res, nums.calls)
		}
		assertNoMsgWrites(t, dst)
	})

	t.Run("empty source pool skips number and pool loads", func(t *testing.T) {
		src := fakeMsgSource{
			services:     []twmsg.MessagingV1Service{{Sid: strp("MGtwNew"), FriendlyName: strp("NewSvc")}},
			phoneNumbers: map[string][]twmsg.MessagingV1PhoneNumber{},
		}
		dst := &fakeMsgDest{}
		nums := &fakeMsgNumbers{}

		res, err := migrateMessaging(context.Background(), src, dst, &fakeMsgPager{}, nums, Options{DryRun: true})
		if err != nil {
			t.Fatalf("migrate: %v", err)
		}
		if len(res.Items) != 1 || res.Items[0].Status != StatusPlanned {
			t.Errorf("result=%+v", res)
		}
		if nums.calls != 0 {
			t.Errorf("nums.calls=%d want 0", nums.calls)
		}
		assertNoMsgWrites(t, dst)
	})

	t.Run("destination list and write methods never called", func(t *testing.T) {
		src := fakeMsgSource{
			services:     []twmsg.MessagingV1Service{{Sid: strp("MGtwNew"), FriendlyName: strp("NewSvc")}},
			phoneNumbers: map[string][]twmsg.MessagingV1PhoneNumber{"MGtwNew": {{PhoneNumber: strp("+12025550100")}}},
		}
		dst := &fakeMsgDest{
			createErr:     errors.New("must not create service"),
			poolListErr:   errors.New("must not list pool"),
			poolCreateErr: errors.New("must not create pool entry"),
		}
		nums := &fakeMsgNumbers{nums: []voiceml.IncomingPhoneNumber{
			{Sid: strp("PN1"), PhoneNumber: strp("+12025550100")},
		}}

		res, err := migrateMessaging(context.Background(), src, dst, &fakeMsgPager{}, nums, Options{DryRun: true})
		if err != nil {
			t.Fatalf("dry run hit destination list/write methods: %v", err)
		}
		if res.Count(StatusPlanned) != 2 {
			t.Errorf("result=%+v", res)
		}
		assertNoMsgWrites(t, dst)
	})

	t.Run("source pool list error", func(t *testing.T) {
		src := fakeMsgSource{
			services: []twmsg.MessagingV1Service{{Sid: strp("MGtwNew"), FriendlyName: strp("NewSvc")}},
			poolErr:  errors.New("pool down"),
		}
		dst := &fakeMsgDest{}
		nums := &fakeMsgNumbers{}

		res, err := migrateMessaging(context.Background(), src, dst, &fakeMsgPager{}, nums, Options{DryRun: true})
		if err == nil || !strings.Contains(err.Error(), "list Twilio sender pool for NewSvc: pool down") {
			t.Fatalf("err=%v want wrapped source pool error", err)
		}
		if len(res.Items) != 1 || res.Items[0].Status != StatusPlanned {
			t.Errorf("res=%+v", res)
		}
		if nums.calls != 0 {
			t.Errorf("nums.calls=%d want 0", nums.calls)
		}
		assertNoMsgWrites(t, dst)
	})

	t.Run("VoiceML numbers load error", func(t *testing.T) {
		src := fakeMsgSource{
			services:     []twmsg.MessagingV1Service{{Sid: strp("MGtwNew"), FriendlyName: strp("NewSvc")}},
			phoneNumbers: map[string][]twmsg.MessagingV1PhoneNumber{"MGtwNew": {{PhoneNumber: strp("+12025550100")}}},
		}
		dst := &fakeMsgDest{}
		nums := &fakeMsgNumbers{err: errors.New("nums down")}

		_, err := migrateMessaging(context.Background(), src, dst, &fakeMsgPager{}, nums, Options{DryRun: true})
		if err == nil || !strings.Contains(err.Error(), "list VoiceML phone numbers: nums down") {
			t.Fatalf("err=%v want wrapped numbers error", err)
		}
		if nums.calls != 1 {
			t.Errorf("nums.calls=%d want 1", nums.calls)
		}
		assertNoMsgWrites(t, dst)
	})

	t.Run("live run create failure still skips pool", func(t *testing.T) {
		src := fakeMsgSource{
			services:     []twmsg.MessagingV1Service{{Sid: strp("MGtwNew"), FriendlyName: strp("NewSvc")}},
			phoneNumbers: map[string][]twmsg.MessagingV1PhoneNumber{"MGtwNew": {{PhoneNumber: strp("+12025550100")}}},
		}
		dst := &fakeMsgDest{createErr: errors.New("create failed")}
		nums := &fakeMsgNumbers{}

		res, err := migrateMessaging(context.Background(), src, dst, &fakeMsgPager{}, nums, Options{})
		if err != nil {
			t.Fatalf("migrate: %v", err)
		}
		if len(res.Items) != 1 || res.Items[0].Status != StatusFailed || nums.calls != 0 || len(dst.poolListSIDs) != 0 {
			t.Errorf("res=%+v nums.calls=%d poolListSIDs=%v", res, nums.calls, dst.poolListSIDs)
		}
		if dst.poolCreateCalls != 0 {
			t.Errorf("poolCreateCalls=%d", dst.poolCreateCalls)
		}
	})
}

func assertNoMsgWrites(t *testing.T, dst *fakeMsgDest) {
	t.Helper()
	if len(dst.created) != 0 || len(dst.createdPool) != 0 || dst.poolCreateCalls != 0 {
		t.Errorf("dry run performed writes: created=%+v createdPool=%+v poolCreateCalls=%d", dst.created, dst.createdPool, dst.poolCreateCalls)
	}
	if len(dst.poolListSIDs) != 0 {
		t.Errorf("dry run listed destination pools (SIDs %v); planned service has no VoiceML SID", dst.poolListSIDs)
	}
}

func TestMigrateMessaging_PoolLoadsNumbersOnce(t *testing.T) {
	src := fakeMsgSource{
		services: []twmsg.MessagingV1Service{
			{Sid: strp("MGtw1"), FriendlyName: strp("S1")},
			{Sid: strp("MGtw2"), FriendlyName: strp("S2")},
		},
		phoneNumbers: map[string][]twmsg.MessagingV1PhoneNumber{
			"MGtw1": {{PhoneNumber: strp("+12025550100")}},
			"MGtw2": {{PhoneNumber: strp("+12025550101")}},
		},
	}
	dst := &fakeMsgDest{existing: []voiceml.MessagingService{
		{Sid: strp("MGvm1"), FriendlyName: strp("S1")},
		{Sid: strp("MGvm2"), FriendlyName: strp("S2")},
	}}
	nums := &fakeMsgNumbers{nums: []voiceml.IncomingPhoneNumber{
		{Sid: strp("PN1"), PhoneNumber: strp("+12025550100")},
		{Sid: strp("PN2"), PhoneNumber: strp("+12025550101")},
	}}

	res, err := migrateMessaging(context.Background(), src, dst, &fakeMsgPager{}, nums, Options{})
	if err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if nums.calls != 1 {
		t.Errorf("numbers listed %d times want 1", nums.calls)
	}
	if res.Count(StatusCreated) != 2 {
		t.Errorf("result=%+v", res)
	}
}

func TestMigrateMessaging_PoolEmptyEntry(t *testing.T) {
	src := fakeMsgSource{
		services: []twmsg.MessagingV1Service{{Sid: strp("MGtw1"), FriendlyName: strp("Svc")}},
		phoneNumbers: map[string][]twmsg.MessagingV1PhoneNumber{"MGtw1": {
			{PhoneNumber: nil},
		}},
	}
	dst := &fakeMsgDest{existing: []voiceml.MessagingService{{Sid: strp("MGvm1"), FriendlyName: strp("Svc")}}}
	res, err := migrateMessaging(context.Background(), src, dst, &fakeMsgPager{}, &fakeMsgNumbers{}, Options{})
	if err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if res.Count(StatusFailed) != 1 {
		t.Errorf("result=%+v", res)
	}
}

func TestMigrateMessaging_PoolAndNumberListErrors(t *testing.T) {
	baseSrc := func() fakeMsgSource {
		return fakeMsgSource{
			services: []twmsg.MessagingV1Service{{Sid: strp("MGtw1"), FriendlyName: strp("Svc")}},
			phoneNumbers: map[string][]twmsg.MessagingV1PhoneNumber{"MGtw1": {
				{PhoneNumber: strp("+12025550100")},
			}},
		}
	}
	dst := &fakeMsgDest{existing: []voiceml.MessagingService{{Sid: strp("MGvm1"), FriendlyName: strp("Svc")}}}

	t.Run("source pool list", func(t *testing.T) {
		src := baseSrc()
		src.poolErr = errors.New("pool down")
		if _, err := migrateMessaging(context.Background(), src, dst, &fakeMsgPager{}, &fakeMsgNumbers{}, Options{}); err == nil {
			t.Error("expected source pool error")
		}
	})
	t.Run("VoiceML numbers list", func(t *testing.T) {
		if _, err := migrateMessaging(context.Background(), baseSrc(), dst, &fakeMsgPager{}, &fakeMsgNumbers{err: errors.New("nums down")}, Options{}); err == nil {
			t.Error("expected numbers error")
		}
	})
	t.Run("VoiceML pool list", func(t *testing.T) {
		d := &fakeMsgDest{existing: dst.existing, poolListErr: errors.New("pool down")}
		if _, err := migrateMessaging(context.Background(), baseSrc(), d, &fakeMsgPager{}, &fakeMsgNumbers{}, Options{}); err == nil {
			t.Error("expected pool list error")
		}
	})
}

func TestMigrateMessaging_SkipsItemsOnPageTwo(t *testing.T) {
	src := fakeMsgSource{
		services: []twmsg.MessagingV1Service{
			{FriendlyName: strp("One")},
			{FriendlyName: strp("Two")},
			{FriendlyName: strp("Three")},
		},
	}
	dst := &fakeMsgDest{
		existing:    []voiceml.MessagingService{{Sid: strp("MG1"), FriendlyName: strp("One")}},
		serviceMeta: voiceml.VoiceV1Meta{NextPageURL: strp("https://voiceml.test/v1/Services?PageToken=p2")},
	}
	pager := &fakeMsgPager{serviceNext: map[string]*voiceml.MessagingServiceList{
		"https://voiceml.test/v1/Services?PageToken=p2": {
			Services: []voiceml.MessagingService{{Sid: strp("MG2"), FriendlyName: strp("Two")}},
		},
	}}
	res, err := migrateMessaging(context.Background(), src, dst, pager, &fakeMsgNumbers{}, Options{})
	if err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if res.Count(StatusSkipped) != 2 || res.Count(StatusCreated) != 1 {
		t.Errorf("result=%+v", res)
	}
}

func TestMigrateMessaging_SkipsPoolItemOnPageTwo(t *testing.T) {
	src := fakeMsgSource{
		services: []twmsg.MessagingV1Service{{Sid: strp("MGtw1"), FriendlyName: strp("Svc")}},
		phoneNumbers: map[string][]twmsg.MessagingV1PhoneNumber{"MGtw1": {
			{PhoneNumber: strp("+12025550100")},
			{PhoneNumber: strp("+12025550101")},
			{PhoneNumber: strp("+12025550102")},
		}},
	}
	dst := &fakeMsgDest{
		existing: []voiceml.MessagingService{{Sid: strp("MGvm1"), FriendlyName: strp("Svc")}},
		existingPool: map[string][]voiceml.MessagingServicePhoneNumber{
			"MGvm1": {{Sid: "PN1"}},
		},
		poolMeta: voiceml.VoiceV1Meta{NextPageURL: strp("https://voiceml.test/v1/Services/MGvm1/PhoneNumbers?PageToken=p2")},
	}
	pager := &fakeMsgPager{poolNext: map[string]*voiceml.MessagingServicePhoneNumberList{
		"https://voiceml.test/v1/Services/MGvm1/PhoneNumbers?PageToken=p2": {
			PhoneNumbers: []voiceml.MessagingServicePhoneNumber{{Sid: "PN2"}},
		},
	}}
	nums := &fakeMsgNumbers{nums: []voiceml.IncomingPhoneNumber{
		{Sid: strp("PN1"), PhoneNumber: strp("+12025550100")},
		{Sid: strp("PN2"), PhoneNumber: strp("+12025550101")},
		{Sid: strp("PN3"), PhoneNumber: strp("+12025550102")},
	}}
	res, err := migrateMessaging(context.Background(), src, dst, pager, nums, Options{})
	if err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if res.Count(StatusSkipped) != 3 || res.Count(StatusCreated) != 1 {
		t.Errorf("result=%+v", res)
	}
	if len(dst.createdPool["MGvm1"]) != 1 || dst.createdPool["MGvm1"][0].PhoneNumberSid != "PN3" {
		t.Errorf("createdPool=%+v", dst.createdPool)
	}
}

func TestMigrateMessaging_PagerErrors(t *testing.T) {
	src := fakeMsgSource{
		services: []twmsg.MessagingV1Service{{Sid: strp("MGtw1"), FriendlyName: strp("Svc")}},
		phoneNumbers: map[string][]twmsg.MessagingV1PhoneNumber{"MGtw1": {
			{PhoneNumber: strp("+12025550100")},
		}},
	}
	dst := &fakeMsgDest{
		existing:    []voiceml.MessagingService{{Sid: strp("MGvm1"), FriendlyName: strp("Svc")}},
		serviceMeta: voiceml.VoiceV1Meta{NextPageURL: strp("next")},
		poolMeta:    voiceml.VoiceV1Meta{NextPageURL: strp("next")},
	}
	if _, err := migrateMessaging(context.Background(), src, dst, &fakeMsgPager{err: errors.New("page down")}, &fakeMsgNumbers{}, Options{}); err == nil {
		t.Error("expected service pager error")
	}
	dst2 := *dst
	dst2.serviceMeta = voiceml.VoiceV1Meta{}
	if _, err := migrateMessaging(context.Background(), src, &dst2, &fakeMsgPager{err: errors.New("page down")}, &fakeMsgNumbers{}, Options{}); err == nil {
		t.Error("expected pool pager error")
	}
}

func TestMessagingNumbersAdapter(t *testing.T) {
	t.Run("success", func(t *testing.T) {
		rt := appRoundTripFunc(func(req *http.Request) (*http.Response, error) {
			return appJSONResponse(req, http.StatusOK, `{"incoming_phone_numbers":[{"sid":"PN1","phone_number":"+12025550100"}]}`), nil
		})
		svc := newPhoneTestService(t, rt)
		nums, err := messagingNumbersAdapter{svc}.All(context.Background())
		if err != nil {
			t.Fatalf("All: %v", err)
		}
		if len(nums) != 1 || deref(nums[0].Sid) != "PN1" {
			t.Errorf("nums=%+v", nums)
		}
	})
	t.Run("error", func(t *testing.T) {
		rt := appRoundTripFunc(func(req *http.Request) (*http.Response, error) {
			return appJSONResponse(req, http.StatusInternalServerError, `{"code":20004,"message":"boom","status":500}`), nil
		})
		svc := newPhoneTestService(t, rt)
		if _, err := (messagingNumbersAdapter{svc}).All(context.Background()); err == nil {
			t.Error("expected Iterate error")
		}
	})
}
