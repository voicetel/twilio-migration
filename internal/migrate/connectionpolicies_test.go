package migrate

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	twvoice "github.com/twilio/twilio-go/rest/voice/v1"
	voiceml "github.com/voicetel/voiceml-go-sdk"
)

type fakeConnPolicySource struct {
	policies        []twvoice.VoiceV1ConnectionPolicy
	targets         map[string][]twvoice.VoiceV1ConnectionPolicyTarget // keyed by policy sid
	policyErr       error
	targetErr       error
	listedTargetIDs []string
}

func (f *fakeConnPolicySource) ListConnectionPolicy(*twvoice.ListConnectionPolicyParams) ([]twvoice.VoiceV1ConnectionPolicy, error) {
	if f.policyErr != nil {
		return nil, f.policyErr
	}
	return f.policies, nil
}

func (f *fakeConnPolicySource) ListConnectionPolicyTarget(sid string, _ *twvoice.ListConnectionPolicyTargetParams) ([]twvoice.VoiceV1ConnectionPolicyTarget, error) {
	f.listedTargetIDs = append(f.listedTargetIDs, sid)
	if f.targetErr != nil {
		return nil, f.targetErr
	}
	return f.targets[sid], nil
}

type fakeConnPolicyDest struct {
	existing    []voiceml.VoiceV1ConnectionPolicy
	policyPages map[string]v1FakePage[voiceml.VoiceV1ConnectionPolicy]
	policyCtx   *v1PageScript[voiceml.VoiceV1ConnectionPolicy]
	targetPages map[string]map[string]v1FakePage[voiceml.VoiceV1ConnectionPolicyTarget]
	targetCtx   *v1PageScript[voiceml.VoiceV1ConnectionPolicyTarget]

	existingTargets         []voiceml.VoiceV1ConnectionPolicyTarget
	created                 []string
	createdTargets          []voiceml.CreateVoiceV1ConnectionPolicyTargetParams
	createdTargetPolicySIDs []string
	listTargetSIDs          []string
	emptySidOnCreate        bool
	createReturnsNoSid      bool
	targetCreateCalls       int
	failTargetCreateAt      int

	listErr, createErr, listTargetErr, createTargetErr error
}

func (f *fakeConnPolicyDest) ListConnectionPolicies(_ context.Context, params voiceml.V1PageParams) (*voiceml.VoiceV1ConnectionPolicyList, error) {
	if f.policyPages != nil || f.policyCtx != nil {
		if f.policyCtx == nil {
			f.policyCtx = &v1PageScript[voiceml.VoiceV1ConnectionPolicy]{pages: f.policyPages}
		}
		pg, err := f.policyCtx.next(params)
		if err != nil {
			return nil, err
		}
		return &voiceml.VoiceV1ConnectionPolicyList{ConnectionPolicies: pg.items, Meta: voiceml.VoiceV1Meta{NextPageURL: pg.nextURL}}, nil
	}
	if f.listErr != nil {
		return nil, f.listErr
	}
	return &voiceml.VoiceV1ConnectionPolicyList{ConnectionPolicies: f.existing}, nil
}

func (f *fakeConnPolicyDest) CreateConnectionPolicy(_ context.Context, p voiceml.CreateVoiceV1ConnectionPolicyParams) (*voiceml.VoiceV1ConnectionPolicy, error) {
	if f.createErr != nil {
		return nil, f.createErr
	}
	name := deref(p.FriendlyName)
	f.created = append(f.created, name)
	sid := "NYnew-" + name
	if f.emptySidOnCreate {
		sid = ""
	}
	if f.createReturnsNoSid {
		return &voiceml.VoiceV1ConnectionPolicy{FriendlyName: p.FriendlyName}, nil
	}
	return &voiceml.VoiceV1ConnectionPolicy{Sid: strp(sid), FriendlyName: p.FriendlyName}, nil
}

func (f *fakeConnPolicyDest) ListConnectionPolicyTargets(_ context.Context, sid string, params voiceml.V1PageParams) (*voiceml.VoiceV1ConnectionPolicyTargetList, error) {
	f.listTargetSIDs = append(f.listTargetSIDs, sid)
	if f.targetCtx != nil {
		pg, err := f.targetCtx.next(params)
		if err != nil {
			return nil, err
		}
		return &voiceml.VoiceV1ConnectionPolicyTargetList{Targets: pg.items, Meta: voiceml.VoiceV1Meta{NextPageURL: pg.nextURL}}, nil
	}
	if byCursor, ok := f.targetPages[sid]; ok {
		pg, exists := byCursor[v1CursorKey(params)]
		if !exists {
			return nil, fmt.Errorf("no scripted target page for sid=%s cursor=%s", sid, v1CursorKey(params))
		}
		if pg.err != nil {
			return nil, pg.err
		}
		return &voiceml.VoiceV1ConnectionPolicyTargetList{Targets: pg.items, Meta: voiceml.VoiceV1Meta{NextPageURL: pg.nextURL}}, nil
	}
	if f.listTargetErr != nil {
		return nil, f.listTargetErr
	}
	return &voiceml.VoiceV1ConnectionPolicyTargetList{Targets: f.existingTargets}, nil
}

func (f *fakeConnPolicyDest) CreateConnectionPolicyTarget(_ context.Context, sid string, p voiceml.CreateVoiceV1ConnectionPolicyTargetParams) (*voiceml.VoiceV1ConnectionPolicyTarget, error) {
	f.targetCreateCalls++
	if f.failTargetCreateAt > 0 && f.targetCreateCalls == f.failTargetCreateAt {
		return nil, errors.New("scripted target create failure")
	}
	if f.createTargetErr != nil {
		return nil, f.createTargetErr
	}
	f.createdTargetPolicySIDs = append(f.createdTargetPolicySIDs, sid)
	f.createdTargets = append(f.createdTargets, p)
	f.existingTargets = append(f.existingTargets, voiceml.VoiceV1ConnectionPolicyTarget{Target: &p.Target})
	return &voiceml.VoiceV1ConnectionPolicyTarget{Target: &p.Target}, nil
}

func TestAllConnectionPolicies_PaginationScenarios(t *testing.T) {
	assertV1PaginationScenarios(t, func(script *v1PageScript[voiceml.VoiceV1ConnectionPolicy]) ([]voiceml.VoiceV1ConnectionPolicy, error) {
		return allConnectionPolicies(context.Background(), &fakeConnPolicyDest{policyCtx: script})
	})
}

func TestAllConnectionPolicyTargets_PaginationScenarios(t *testing.T) {
	assertV1PaginationScenarios(t, func(script *v1PageScript[voiceml.VoiceV1ConnectionPolicyTarget]) ([]voiceml.VoiceV1ConnectionPolicyTarget, error) {
		return allConnectionPolicyTargets(context.Background(), &fakeConnPolicyDest{targetCtx: script}, "NY1")
	})
}

func TestMigrateConnectionPolicies_FullGraph(t *testing.T) {
	src := &fakeConnPolicySource{
		policies: []twvoice.VoiceV1ConnectionPolicy{{Sid: strp("NYold"), FriendlyName: strp("Primary")}},
		targets: map[string][]twvoice.VoiceV1ConnectionPolicyTarget{
			"NYold": {
				{Target: strp("sip:a@example.com"), FriendlyName: strp("a"), Priority: 5, Weight: 10, Enabled: boolp(true)},
				{Target: strp("sip:b@example.com"), FriendlyName: strp("b"), Priority: 0, Weight: 1, Enabled: boolp(false)},
			},
		},
	}
	dst := &fakeConnPolicyDest{}

	res, err := migrateConnectionPolicies(context.Background(), src, dst, Options{})
	if err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if res.Resource != "connection-policies" || len(dst.created) != 1 || dst.created[0] != "Primary" {
		t.Errorf("policy not created: %+v", dst.created)
	}
	if len(dst.createdTargets) != 2 || dst.createdTargets[0].Target != "sip:a@example.com" {
		t.Fatalf("targets not created: %+v", dst.createdTargets)
	}
	if dst.createdTargets[0].Priority == nil || *dst.createdTargets[0].Priority != 5 {
		t.Errorf("priority not mapped: %+v", dst.createdTargets[0])
	}
	if dst.createdTargets[0].Weight == nil || *dst.createdTargets[0].Weight != 10 {
		t.Errorf("weight not mapped: %+v", dst.createdTargets[0])
	}
	if dst.createdTargets[0].Enabled == nil || !*dst.createdTargets[0].Enabled {
		t.Errorf("enabled not mapped: %+v", dst.createdTargets[0])
	}
	if dst.createdTargets[1].Priority == nil || *dst.createdTargets[1].Priority != 0 {
		t.Errorf("explicit Priority 0 must be sent non-nil, got %+v", dst.createdTargets[1])
	}
	if dst.createdTargets[1].Weight == nil || *dst.createdTargets[1].Weight != 1 {
		t.Errorf("Weight 1 must be sent non-nil, got %+v", dst.createdTargets[1])
	}
	if dst.createdTargets[1].Enabled == nil || *dst.createdTargets[1].Enabled {
		t.Errorf("Enabled false must be preserved, got %+v", dst.createdTargets[1])
	}
	for _, sid := range dst.createdTargetPolicySIDs {
		if sid != "NYnew-Primary" {
			t.Errorf("target created under policy SID %q, want NYnew-Primary", sid)
		}
	}
	if res.Count(StatusCreated) != 3 {
		t.Errorf("expected 3 created items (policy + 2 targets), got %+v", res)
	}
}

func TestMigrateConnectionPolicies_PriorityZeroIsNotDropped(t *testing.T) {
	src := &fakeConnPolicySource{
		targets: map[string][]twvoice.VoiceV1ConnectionPolicyTarget{
			"NY1": {{Target: strp("sip:zero@example.com"), Priority: 0, Weight: 1}},
		},
	}
	dst := &fakeConnPolicyDest{}
	res := &Result{}

	if err := migrateConnectionPolicyTargets(context.Background(), src, dst, "NY1", "Primary", "NYdest", Options{}, res); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if len(dst.createdTargets) != 1 {
		t.Fatalf("expected 1 target create, got %+v", dst.createdTargets)
	}
	p := dst.createdTargets[0].Priority
	if p == nil || *p != 0 {
		t.Fatalf("Priority must be non-nil pointer to 0, got %v", p)
	}
	if w := dst.createdTargets[0].Weight; w == nil || *w != 1 {
		t.Fatalf("Weight must be non-nil pointer to 1, got %v", w)
	}
}

func TestMigrateConnectionPolicies_DryRunPlansTargetsOfNewAndExistingPolicies(t *testing.T) {
	src := &fakeConnPolicySource{
		policies: []twvoice.VoiceV1ConnectionPolicy{
			{Sid: strp("NYnew-src"), FriendlyName: strp("BrandNew")},
			{Sid: strp("NYexist-src"), FriendlyName: strp("AlreadyThere")},
			{Sid: strp("NYempty-src"), FriendlyName: strp("EmptyNew")},
		},
		targets: map[string][]twvoice.VoiceV1ConnectionPolicyTarget{
			"NYnew-src": {
				{Target: strp("sip:one@example.com")},
				{Target: strp("sip:two@example.com")},
			},
			"NYexist-src": {
				{Target: strp("sip:have@example.com")},
				{Target: strp("sip:missing@example.com")},
			},
		},
	}
	dst := &fakeConnPolicyDest{
		existing: []voiceml.VoiceV1ConnectionPolicy{{Sid: strp("NYdest-exist"), FriendlyName: strp("AlreadyThere")}},
		targetPages: map[string]map[string]v1FakePage[voiceml.VoiceV1ConnectionPolicyTarget]{
			"NYdest-exist": {
				"first": {items: []voiceml.VoiceV1ConnectionPolicyTarget{{Target: strp("sip:have@example.com")}}},
			},
		},
	}

	res, err := migrateConnectionPolicies(context.Background(), src, dst, Options{DryRun: true})
	if err != nil {
		t.Fatalf("dry run: %v", err)
	}

	wantItems := []ItemResult{
		{ID: "BrandNew", Status: StatusPlanned, Detail: ""},
		{ID: "target sip:one@example.com (BrandNew)", Status: StatusPlanned, Detail: ""},
		{ID: "target sip:two@example.com (BrandNew)", Status: StatusPlanned, Detail: ""},
		{ID: "AlreadyThere", Status: StatusSkipped, Detail: "already present on VoiceML"},
		{ID: "target sip:have@example.com (AlreadyThere)", Status: StatusSkipped, Detail: "already present on VoiceML"},
		{ID: "target sip:missing@example.com (AlreadyThere)", Status: StatusPlanned, Detail: ""},
		{ID: "EmptyNew", Status: StatusPlanned, Detail: ""},
	}
	if len(res.Items) != len(wantItems) {
		t.Fatalf("got %d items, want %d: %+v", len(res.Items), len(wantItems), res.Items)
	}
	for i, want := range wantItems {
		if res.Items[i] != want {
			t.Errorf("item[%d] = %+v, want %+v", i, res.Items[i], want)
		}
	}

	if len(dst.created) != 0 || len(dst.createdTargets) != 0 {
		t.Errorf("dry run must never write to destination: policies=%v targets=%+v", dst.created, dst.createdTargets)
	}
	if len(dst.listTargetSIDs) != 1 || dst.listTargetSIDs[0] != "NYdest-exist" {
		t.Errorf("expected only existing policy's targets listed on dry-run, got %v", dst.listTargetSIDs)
	}
}

func TestMigrateConnectionPolicies_DryRunNewPolicyTargetErrorsAndInvalidURI(t *testing.T) {
	t.Run("empty target URI fails consistently with non-dry-run", func(t *testing.T) {
		src := &fakeConnPolicySource{
			policies: []twvoice.VoiceV1ConnectionPolicy{{Sid: strp("NY1"), FriendlyName: strp("P")}},
			targets:  map[string][]twvoice.VoiceV1ConnectionPolicyTarget{"NY1": {{Target: nil}}},
		}
		dst := &fakeConnPolicyDest{}
		res, err := migrateConnectionPolicies(context.Background(), src, dst, Options{DryRun: true})
		if err != nil {
			t.Fatalf("dry run: %v", err)
		}
		if res.Count(StatusPlanned) != 1 || res.Count(StatusFailed) != 1 {
			t.Fatalf("expected 1 planned policy and 1 failed target, got %+v", res.Items)
		}
		if res.Items[1].ID != "target  (P)" || res.Items[1].Detail != "source target has no target URI" {
			t.Errorf("unexpected failed target item: %+v", res.Items[1])
		}
	})

	t.Run("Twilio target list error on new policy dry-run propagates without dest target list", func(t *testing.T) {
		src := &fakeConnPolicySource{
			policies:  []twvoice.VoiceV1ConnectionPolicy{{Sid: strp("NY1"), FriendlyName: strp("P")}},
			targetErr: errors.New("twilio targets down"),
		}
		dst := &fakeConnPolicyDest{}
		_, err := migrateConnectionPolicies(context.Background(), src, dst, Options{DryRun: true})
		if err == nil || !strings.Contains(err.Error(), "list Twilio connection policy targets for P") || !strings.Contains(err.Error(), "twilio targets down") {
			t.Fatalf("expected wrapped Twilio target list error, got %v", err)
		}
		if len(dst.listTargetSIDs) != 0 {
			t.Errorf("destination targets must not be listed for an uncreated policy on dry-run, got %v", dst.listTargetSIDs)
		}
	})
}

func TestMigrateConnectionPolicies_SkipsExistingPolicyCreatesTarget(t *testing.T) {
	src := &fakeConnPolicySource{
		policies: []twvoice.VoiceV1ConnectionPolicy{{Sid: strp("NYold"), FriendlyName: strp("Primary")}},
		targets: map[string][]twvoice.VoiceV1ConnectionPolicyTarget{
			"NYold": {{Target: strp("sip:a@example.com")}},
		},
	}
	dst := &fakeConnPolicyDest{
		existing: []voiceml.VoiceV1ConnectionPolicy{{Sid: strp("NYx"), FriendlyName: strp("Primary")}},
	}

	res, err := migrateConnectionPolicies(context.Background(), src, dst, Options{})
	if err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if res.Count(StatusSkipped) != 1 {
		t.Errorf("expected policy skipped, got %+v", res)
	}
	if len(dst.createdTargets) != 1 {
		t.Errorf("expected target created against the existing policy, got %+v", dst.createdTargets)
	}
}

func TestMigrateConnectionPolicies_MultiPagePoliciesAndTargets(t *testing.T) {
	src := &fakeConnPolicySource{
		policies: []twvoice.VoiceV1ConnectionPolicy{
			{Sid: strp("NYp1"), FriendlyName: strp("PageOnePolicy")},
			{Sid: strp("NYp2"), FriendlyName: strp("PageTwoPolicy")},
			{Sid: strp("NYp3"), FriendlyName: strp("PageThreeNew")},
		},
		targets: map[string][]twvoice.VoiceV1ConnectionPolicyTarget{
			"NYp1": {
				{Target: strp("sip:t1-existing@example.com"), Priority: 0, Weight: 5},
				{Target: strp("sip:t2-p2-existing@example.com"), Priority: 2},
				{Target: strp("sip:t3-new@example.com"), Priority: 1},
			},
			"NYp2": {{Target: strp("sip:p2-target@example.com")}},
			"NYp3": {{Target: strp("sip:p3-target@example.com")}},
		},
	}
	dst := &fakeConnPolicyDest{
		policyPages: map[string]v1FakePage[voiceml.VoiceV1ConnectionPolicy]{
			"first": {
				items:   []voiceml.VoiceV1ConnectionPolicy{{Sid: strp("NYd1"), FriendlyName: strp("PageOnePolicy")}},
				nextURL: strp("https://voiceml.test/v1/ConnectionPolicies?PageToken=pol-p2&Page=1"),
			},
			"token:pol-p2": {
				items: []voiceml.VoiceV1ConnectionPolicy{{Sid: strp("NYd2"), FriendlyName: strp("PageTwoPolicy")}},
			},
		},
		targetPages: map[string]map[string]v1FakePage[voiceml.VoiceV1ConnectionPolicyTarget]{
			"NYd1": {
				"first": {
					items:   []voiceml.VoiceV1ConnectionPolicyTarget{{Target: strp("sip:t1-existing@example.com")}},
					nextURL: strp("https://voiceml.test/v1/ConnectionPolicies/NYd1/Targets?PageToken=t-p2"),
				},
				"token:t-p2": {
					items: []voiceml.VoiceV1ConnectionPolicyTarget{{Target: strp("sip:t2-p2-existing@example.com")}},
				},
			},
			"NYd2": {
				"first": {items: nil}, // no targets yet on existing policy NYd2
			},
		},
	}

	res, err := migrateConnectionPolicies(context.Background(), src, dst, Options{})
	if err != nil {
		t.Fatalf("migrate: %v", err)
	}

	// PageOnePolicy skipped (2 targets skipped, 1 created), PageTwoPolicy skipped
	// (1 target created under NYd2), PageThreeNew created (1 target created under its new SID).
	if res.Count(StatusSkipped) != 4 || res.Count(StatusCreated) != 4 || res.HasFailures() {
		t.Fatalf("unexpected result: %+v", res.Items)
	}
	if len(dst.created) != 1 || dst.created[0] != "PageThreeNew" {
		t.Errorf("created policies=%v, want [PageThreeNew]", dst.created)
	}
	gotTargetPolicySIDs := strings.Join(dst.createdTargetPolicySIDs, ",")
	if gotTargetPolicySIDs != "NYd1,NYd2,NYnew-PageThreeNew" {
		t.Errorf("target destination policy SIDs = %q, want NYd1,NYd2,NYnew-PageThreeNew", gotTargetPolicySIDs)
	}
	if dst.createdTargets[0].Priority == nil || *dst.createdTargets[0].Priority != 1 {
		t.Errorf("expected target priority 1 on created target, got %+v", dst.createdTargets[0])
	}
}

func TestMigrateConnectionPolicies_MultiPageErrors(t *testing.T) {
	t.Run("policy page two error wrapped", func(t *testing.T) {
		dst := &fakeConnPolicyDest{
			policyPages: map[string]v1FakePage[voiceml.VoiceV1ConnectionPolicy]{
				"first": {
					items:   []voiceml.VoiceV1ConnectionPolicy{{Sid: strp("NYd1"), FriendlyName: strp("P1")}},
					nextURL: strp("https://voiceml.test/v1/ConnectionPolicies?PageToken=pol-p2"),
				},
				"token:pol-p2": {err: errors.New("policies page 2 boom")},
			},
		}
		_, err := migrateConnectionPolicies(context.Background(), &fakeConnPolicySource{}, dst, Options{})
		if err == nil || !strings.Contains(err.Error(), "list VoiceML connection policies") || !strings.Contains(err.Error(), "policies page 2 boom") {
			t.Fatalf("expected wrapped page-2 policy list error, got %v", err)
		}
	})

	t.Run("target page two error wrapped with policy label", func(t *testing.T) {
		src := &fakeConnPolicySource{
			policies: []twvoice.VoiceV1ConnectionPolicy{{Sid: strp("NY1"), FriendlyName: strp("Primary")}},
		}
		dst := &fakeConnPolicyDest{
			existing: []voiceml.VoiceV1ConnectionPolicy{{Sid: strp("NYd1"), FriendlyName: strp("Primary")}},
			targetPages: map[string]map[string]v1FakePage[voiceml.VoiceV1ConnectionPolicyTarget]{
				"NYd1": {
					"first": {nextURL: strp("https://voiceml.test/v1/ConnectionPolicies/NYd1/Targets?PageToken=t-p2")},
					"token:t-p2": {
						err: errors.New("targets page 2 boom"),
					},
				},
			},
		}
		_, err := migrateConnectionPolicies(context.Background(), src, dst, Options{})
		if err == nil || !strings.Contains(err.Error(), "list VoiceML connection policy targets for Primary") || !strings.Contains(err.Error(), "targets page 2 boom") {
			t.Fatalf("expected wrapped page-2 target list error, got %v", err)
		}
		if len(dst.createdTargets) != 0 {
			t.Errorf("no targets should be created when destination enumeration fails: %+v", dst.createdTargets)
		}
	})
}

func TestMigrateConnectionPolicies_RealSDKMultiPageAndDryRun(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/ConnectionPolicies":
			if r.URL.Query().Get("PageToken") == "cp2" {
				_, _ = w.Write([]byte(`{"connection_policies":[{"sid":"NYd2","friendly_name":"ExistingTwo"}],"meta":{"next_page_url":null}}`))
				return
			}
			_, _ = fmt.Fprintf(w, `{"connection_policies":[{"sid":"NYd1","friendly_name":"ExistingOne"}],"meta":{"next_page_url":%q}}`, "http://"+r.Host+"/v1/ConnectionPolicies?PageSize=1&Page=1&PageToken=cp2")
		case r.Method == http.MethodGet && r.URL.Path == "/v1/ConnectionPolicies/NYd2/Targets":
			_, _ = w.Write([]byte(`{"targets":[{"target":"sip:existing2@example.com"}],"meta":{"next_page_url":null}}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/ConnectionPolicies/NYd1/Targets":
			_, _ = w.Write([]byte(`{"targets":[],"meta":{"next_page_url":null}}`))
		case r.Method == http.MethodPost:
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"code":20004,"message":"dry-run must not POST","status":500}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	zero := 0
	c, err := voiceml.NewClient(voiceml.ClientOptions{
		AccountSid: "AC00000000000000000000000000abcd",
		AuthToken:  "voicemltoken000000000000000000",
		BaseURL:    srv.URL,
		MaxRetries: &zero,
	})
	if err != nil {
		t.Fatalf("voiceml.NewClient: %v", err)
	}

	src := &fakeConnPolicySource{
		policies: []twvoice.VoiceV1ConnectionPolicy{
			{Sid: strp("NYs1"), FriendlyName: strp("ExistingOne")},
			{Sid: strp("NYs2"), FriendlyName: strp("ExistingTwo")}, // policy on destination page 2
			{Sid: strp("NYs3"), FriendlyName: strp("NewThree")},
		},
		targets: map[string][]twvoice.VoiceV1ConnectionPolicyTarget{
			"NYs1": {},
			"NYs2": {{Target: strp("sip:existing2@example.com")}, {Target: strp("sip:newfor2@example.com")}},
			"NYs3": {{Target: strp("sip:plannew@example.com")}},
		},
	}

	res, err := migrateConnectionPolicies(context.Background(), src, c.VoiceV1, Options{DryRun: true})
	if err != nil {
		t.Fatalf("dry-run migrate: %v", err)
	}
	// ExistingOne skipped; ExistingTwo skipped (found on page 2) + target existing2 skipped + newfor2 planned;
	// NewThree planned + plannew planned.
	if res.Count(StatusSkipped) != 3 || res.Count(StatusPlanned) != 3 || res.HasFailures() {
		t.Errorf("unexpected dry-run result: %+v", res.Items)
	}
}

func TestConnectionPolicies_TargetsOnPageTwoViaRealSDKNotDuplicated(t *testing.T) {
	var targetPosts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/ConnectionPolicies":
			_, _ = w.Write([]byte(`{"connection_policies":[{"sid":"NYd1","friendly_name":"Primary"}],"meta":{}}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/ConnectionPolicies/NYd1/Targets":
			if r.URL.Query().Get("PageToken") == "t2" {
				_, _ = w.Write([]byte(`{"targets":[{"target":"sip:page2@example.com"}],"meta":{"next_page_url":null}}`))
				return
			}
			_, _ = fmt.Fprintf(w, `{"targets":[{"target":"sip:page1@example.com"}],"meta":{"next_page_url":%q}}`, "http://"+r.Host+"/v1/ConnectionPolicies/NYd1/Targets?PageToken=t2")
		case r.Method == http.MethodPost && r.URL.Path == "/v1/ConnectionPolicies/NYd1/Targets":
			targetPosts.Add(1)
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"sid":"NEnew","target":"sip:new@example.com"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	zero := 0
	c, err := voiceml.NewClient(voiceml.ClientOptions{
		AccountSid: "AC00000000000000000000000000abcd",
		AuthToken:  "voicemltoken000000000000000000",
		BaseURL:    srv.URL,
		MaxRetries: &zero,
	})
	if err != nil {
		t.Fatalf("voiceml.NewClient: %v", err)
	}

	src := &fakeConnPolicySource{
		policies: []twvoice.VoiceV1ConnectionPolicy{{Sid: strp("NYs1"), FriendlyName: strp("Primary")}},
		targets: map[string][]twvoice.VoiceV1ConnectionPolicyTarget{
			"NYs1": {
				{Target: strp("sip:page1@example.com"), Priority: 0},
				{Target: strp("sip:page2@example.com"), Priority: 1}, // on destination targets page 2
				{Target: strp("sip:new@example.com"), Priority: 0, Weight: 1},
			},
		},
	}

	res, err := migrateConnectionPolicies(context.Background(), src, c.VoiceV1, Options{})
	if err != nil {
		t.Fatalf("migrate: %v", err)
	}
	// Policy skipped + 2 targets skipped + 1 target created = 3 skipped, 1 created.
	if res.Count(StatusSkipped) != 3 || res.Count(StatusCreated) != 1 || res.HasFailures() {
		t.Errorf("unexpected result: %+v", res.Items)
	}
	if targetPosts.Load() != 1 {
		t.Errorf("expected 1 target POST, got %d", targetPosts.Load())
	}
}

func TestMigrateConnectionPolicies_EmptyName(t *testing.T) {
	src := &fakeConnPolicySource{policies: []twvoice.VoiceV1ConnectionPolicy{{Sid: strp("NY1")}}}
	res, err := migrateConnectionPolicies(context.Background(), src, &fakeConnPolicyDest{}, Options{})
	if err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if res.Count(StatusFailed) != 1 || res.Items[0].Detail != "source connection policy has no friendly_name" {
		t.Errorf("expected 1 failed item, got %+v", res)
	}
}

func TestMigrateConnectionPolicies_SharedNames(t *testing.T) {
	src := &fakeConnPolicySource{
		policies: []twvoice.VoiceV1ConnectionPolicy{
			{Sid: strp("NY1"), FriendlyName: strp("Twin")}, {Sid: strp("NY2"), FriendlyName: strp("Twin")}, {Sid: strp("NY3"), FriendlyName: strp("Copied")},
		},
		targets: map[string][]twvoice.VoiceV1ConnectionPolicyTarget{
			"NY1": {{Target: strp("sip:one")}}, "NY2": {{Target: strp("sip:two")}}, "NY3": {{Target: strp("sip:three")}},
		},
	}
	dst := &fakeConnPolicyDest{existing: []voiceml.VoiceV1ConnectionPolicy{
		{Sid: strp("NYa"), FriendlyName: strp("Copied")}, {Sid: strp("NYb"), FriendlyName: strp("Copied")},
	}}

	res, err := migrateConnectionPolicies(context.Background(), src, dst, Options{})
	if err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if res.Count(StatusFailed) != 3 || len(res.Items) != 3 {
		t.Errorf("every policy should fail, without targets: %+v", res.Items)
	}
	if res.Items[0].Detail != sharedNameDetail || res.Items[1].Detail != sharedNameDetail {
		t.Errorf("details: %+v", res.Items)
	}
	wantItem(t, res, "Copied", StatusFailed, sharedOnVoiceMLDetail)
	if len(dst.created) != 0 || len(dst.createdTargets) != 0 {
		t.Errorf("created=%v targets=%+v", dst.created, dst.createdTargets)
	}
}

func TestMigrateConnectionPolicies_CreateError(t *testing.T) {
	src := &fakeConnPolicySource{
		policies: []twvoice.VoiceV1ConnectionPolicy{{Sid: strp("NY1"), FriendlyName: strp("Primary")}},
		targets:  map[string][]twvoice.VoiceV1ConnectionPolicyTarget{"NY1": {{Target: strp("sip:a@example.com")}}},
	}
	dst := &fakeConnPolicyDest{createErr: errors.New("boom")}
	res, err := migrateConnectionPolicies(context.Background(), src, dst, Options{})
	if err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if res.Count(StatusFailed) != 1 || res.Items[0].Detail != "boom" {
		t.Errorf("expected 1 failed item, got %+v", res)
	}
	if len(dst.createdTargets) != 0 || len(src.listedTargetIDs) != 0 {
		t.Errorf("targets must not be attempted when policy creation fails: %+v", dst.createdTargets)
	}
}

func TestMigrateConnectionPolicies_CreateReturnsEmptySIDSkipsTargets(t *testing.T) {
	for _, tc := range []struct {
		name              string
		emptySID, omitSid bool
	}{
		{name: "empty SID string", emptySID: true},
		{name: "nil SID pointer", omitSid: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := &fakeConnPolicySource{
				policies: []twvoice.VoiceV1ConnectionPolicy{{Sid: strp("NY1"), FriendlyName: strp("Primary")}},
			}
			dst := &fakeConnPolicyDest{emptySidOnCreate: tc.emptySID, createReturnsNoSid: tc.omitSid}
			res, err := migrateConnectionPolicies(context.Background(), src, dst, Options{})
			if err != nil {
				t.Fatalf("migrate: %v", err)
			}
			if res.Count(StatusCreated) != 1 || len(dst.listTargetSIDs) != 0 {
				t.Errorf("expected policy created and no target listing under empty SID, got %+v", res.Items)
			}
		})
	}
}

func TestMigrateConnectionPolicies_ListErrors(t *testing.T) {
	src := &fakeConnPolicySource{policyErr: errors.New("boom")}
	if _, err := migrateConnectionPolicies(context.Background(), src, &fakeConnPolicyDest{}, Options{}); err == nil {
		t.Error("want Twilio list error")
	}
	if _, err := migrateConnectionPolicies(context.Background(), &fakeConnPolicySource{}, &fakeConnPolicyDest{listErr: errors.New("boom")}, Options{}); err == nil {
		t.Error("want VoiceML list error")
	}
}

func TestMigrateConnectionPolicies_PropagatesTargetError(t *testing.T) {
	src := &fakeConnPolicySource{
		policies:  []twvoice.VoiceV1ConnectionPolicy{{Sid: strp("NY1"), FriendlyName: strp("Primary")}},
		targetErr: errors.New("boom"),
	}
	if _, err := migrateConnectionPolicies(context.Background(), src, &fakeConnPolicyDest{}, Options{}); err == nil {
		t.Error("want target list error to propagate")
	}
}

func TestConnectionPoliciesMigrateAdapter(t *testing.T) {
	clients, cleanup := newWiringTestClients(t)
	defer cleanup()
	for _, opts := range []Options{{}, {DryRun: true}} {
		res, err := (ConnectionPolicies{}).Migrate(context.Background(), clients, opts)
		if err != nil || len(res.Items) != 0 || res.Resource != "connection-policies" {
			t.Errorf("adapter (opts=%+v): res=%+v err=%v", opts, res, err)
		}
	}
}

// --- migrateConnectionPolicyTargets branch coverage ---

func TestMigrateConnectionPolicyTargets_TwilioListError(t *testing.T) {
	src := &fakeConnPolicySource{targetErr: errors.New("boom")}
	res := &Result{}
	err := migrateConnectionPolicyTargets(context.Background(), src, &fakeConnPolicyDest{}, "NY1", "Primary", "NYnew", Options{}, res)
	if err == nil {
		t.Fatal("want error")
	}
}

func TestMigrateConnectionPolicyTargets_VoiceMLListError(t *testing.T) {
	src := &fakeConnPolicySource{}
	dst := &fakeConnPolicyDest{listTargetErr: errors.New("boom")}
	res := &Result{}
	err := migrateConnectionPolicyTargets(context.Background(), src, dst, "NY1", "Primary", "NYnew", Options{}, res)
	if err == nil {
		t.Fatal("want error")
	}
}

func TestMigrateConnectionPolicyTargets_EmptyDestSID(t *testing.T) {
	t.Run("not dry run does nothing", func(t *testing.T) {
		src := &fakeConnPolicySource{targets: map[string][]twvoice.VoiceV1ConnectionPolicyTarget{"NY1": {{Target: strp("sip:a@example.com")}}}}
		dst := &fakeConnPolicyDest{}
		res := &Result{}
		if err := migrateConnectionPolicyTargets(context.Background(), src, dst, "NY1", "Primary", "", Options{}, res); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(res.Items) != 0 || len(dst.listTargetSIDs) != 0 || len(dst.createdTargets) != 0 {
			t.Errorf("expected no-op without dest SID, got items=%+v listed=%v created=%+v", res.Items, dst.listTargetSIDs, dst.createdTargets)
		}
	})

	t.Run("dry run plans targets without listing destination", func(t *testing.T) {
		src := &fakeConnPolicySource{targets: map[string][]twvoice.VoiceV1ConnectionPolicyTarget{"NY1": {{Target: strp("sip:a@example.com")}}}}
		dst := &fakeConnPolicyDest{listTargetErr: errors.New("must not be called")}
		res := &Result{}
		if err := migrateConnectionPolicyTargets(context.Background(), src, dst, "NY1", "Primary", "", Options{DryRun: true}, res); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		want := ItemResult{ID: "target sip:a@example.com (Primary)", Status: StatusPlanned}
		if len(res.Items) != 1 || res.Items[0] != want || len(dst.listTargetSIDs) != 0 || len(dst.createdTargets) != 0 {
			t.Errorf("unexpected result: items=%+v listed=%v created=%+v", res.Items, dst.listTargetSIDs, dst.createdTargets)
		}
	})
}

func TestMigrateConnectionPolicyTargets_AlreadyMapped(t *testing.T) {
	src := &fakeConnPolicySource{targets: map[string][]twvoice.VoiceV1ConnectionPolicyTarget{"NY1": {{Target: strp("sip:a@example.com")}}}}
	dst := &fakeConnPolicyDest{targetPages: map[string]map[string]v1FakePage[voiceml.VoiceV1ConnectionPolicyTarget]{
		"NYnew": {"first": {items: []voiceml.VoiceV1ConnectionPolicyTarget{{Target: strp("sip:a@example.com")}}}},
	}}
	res := &Result{}
	if err := migrateConnectionPolicyTargets(context.Background(), src, dst, "NY1", "Primary", "NYnew", Options{}, res); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if res.Count(StatusSkipped) != 1 {
		t.Errorf("expected 1 skipped item, got %+v", res)
	}
}

func TestMigrateConnectionPolicyTargets_DryRunPlanned(t *testing.T) {
	src := &fakeConnPolicySource{targets: map[string][]twvoice.VoiceV1ConnectionPolicyTarget{"NY1": {{Target: strp("sip:a@example.com")}}}}
	dst := &fakeConnPolicyDest{}
	res := &Result{}
	if err := migrateConnectionPolicyTargets(context.Background(), src, dst, "NY1", "Primary", "NYnew", Options{DryRun: true}, res); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if res.Count(StatusPlanned) != 1 || len(dst.createdTargets) != 0 {
		t.Errorf("expected 1 planned item and no creates, got %+v", res)
	}
}

func TestMigrateConnectionPolicyTargets_EmptyURI(t *testing.T) {
	src := &fakeConnPolicySource{targets: map[string][]twvoice.VoiceV1ConnectionPolicyTarget{"NY1": {{}}}}
	res := &Result{}
	if err := migrateConnectionPolicyTargets(context.Background(), src, &fakeConnPolicyDest{}, "NY1", "Primary", "NYnew", Options{}, res); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if res.Count(StatusFailed) != 1 {
		t.Errorf("expected 1 failed item, got %+v", res)
	}
}

func TestMigrateConnectionPolicyTargets_CreateError(t *testing.T) {
	src := &fakeConnPolicySource{targets: map[string][]twvoice.VoiceV1ConnectionPolicyTarget{"NY1": {{Target: strp("sip:a@example.com")}}}}
	dst := &fakeConnPolicyDest{createTargetErr: errors.New("boom")}
	res := &Result{}
	if err := migrateConnectionPolicyTargets(context.Background(), src, dst, "NY1", "Primary", "NYnew", Options{}, res); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if res.Count(StatusFailed) != 1 || res.Items[0].Detail != "boom" {
		t.Errorf("expected 1 failed item, got %+v", res)
	}
}

func TestMigrateConnectionPolicyTargets_AlwaysSendsPriorityAndWeight(t *testing.T) {
	src := &fakeConnPolicySource{targets: map[string][]twvoice.VoiceV1ConnectionPolicyTarget{"NY1": {
		{Target: strp("sip:a@example.com")}, // zero values: Priority 0, Weight 0
		{Target: strp("sip:b@example.com"), Priority: 0, Weight: 1},
	}}}
	dst := &fakeConnPolicyDest{}
	res := &Result{}
	if err := migrateConnectionPolicyTargets(context.Background(), src, dst, "NY1", "Primary", "NYnew", Options{}, res); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if len(dst.createdTargets) != 2 {
		t.Fatalf("expected 2 created targets, got %+v", dst.createdTargets)
	}
	for i, p := range dst.createdTargets {
		if p.Priority == nil || p.Weight == nil {
			t.Errorf("target %d: Priority and Weight pointers must be non-nil: %+v", i, p)
		}
	}
	if *dst.createdTargets[0].Priority != 0 || *dst.createdTargets[0].Weight != 0 {
		t.Errorf("target 0 values: %+v", dst.createdTargets[0])
	}
	if *dst.createdTargets[1].Priority != 0 || *dst.createdTargets[1].Weight != 1 {
		t.Errorf("target 1 values: %+v", dst.createdTargets[1])
	}
	// Pointers must not alias a single reused variable across iterations.
	if dst.createdTargets[0].Priority == dst.createdTargets[1].Priority {
		t.Errorf("targets share the same Priority pointer")
	}
}

func TestMigrateConnectionPolicyTargets_TargetURICount(t *testing.T) {
	const uri = "sip:shared@example.com"
	twoTargets := []twvoice.VoiceV1ConnectionPolicyTarget{
		{Target: strp(uri), FriendlyName: strp("first"), Priority: 1, Weight: 9, Enabled: boolp(true)},
		{Target: strp(uri), FriendlyName: strp("second"), Priority: 7, Weight: 3, Enabled: boolp(false)},
	}
	existingOne := map[string]map[string]v1FakePage[voiceml.VoiceV1ConnectionPolicyTarget]{
		"NYnew": {"first": {items: []voiceml.VoiceV1ConnectionPolicyTarget{{Target: strp(uri)}}}},
	}

	t.Run("one on destination and two in source skips one and creates excess with second target fields", func(t *testing.T) {
		src := &fakeConnPolicySource{targets: map[string][]twvoice.VoiceV1ConnectionPolicyTarget{"NY1": twoTargets}}
		dst := &fakeConnPolicyDest{targetPages: existingOne}
		res := &Result{}

		if err := migrateConnectionPolicyTargets(context.Background(), src, dst, "NY1", "Primary", "NYnew", Options{}, res); err != nil {
			t.Fatalf("migrate: %v", err)
		}
		wantSkip := ItemResult{ID: "target " + uri + " (Primary)", Status: StatusSkipped, Detail: "already present on VoiceML"}
		if len(res.Items) != 2 || res.Items[0] != wantSkip || res.Items[1].Status != StatusCreated {
			t.Fatalf("expected 1 skipped and 1 created, got %+v", res.Items)
		}
		if len(dst.createdTargets) != 1 {
			t.Fatalf("expected 1 target create, got %+v", dst.createdTargets)
		}
		p := dst.createdTargets[0]
		if p.Target != uri || p.FriendlyName == nil || *p.FriendlyName != "second" ||
			p.Priority == nil || *p.Priority != 7 || p.Weight == nil || *p.Weight != 3 ||
			p.Enabled == nil || *p.Enabled {
			t.Errorf("created params must come from second source target, got %+v", p)
		}
	})

	t.Run("dry run of same skips one and plans one without creating", func(t *testing.T) {
		src := &fakeConnPolicySource{targets: map[string][]twvoice.VoiceV1ConnectionPolicyTarget{"NY1": twoTargets}}
		dst := &fakeConnPolicyDest{targetPages: existingOne}
		res := &Result{}

		if err := migrateConnectionPolicyTargets(context.Background(), src, dst, "NY1", "Primary", "NYnew", Options{DryRun: true}, res); err != nil {
			t.Fatalf("dry-run migrate: %v", err)
		}
		if res.Count(StatusSkipped) != 1 || res.Count(StatusPlanned) != 1 || res.Count(StatusCreated) != 0 || len(dst.createdTargets) != 0 {
			t.Errorf("expected 1 skipped and 1 planned with no creates, got %+v", res.Items)
		}
	})

	t.Run("dry run plans every excess copy without consuming counts for excess", func(t *testing.T) {
		src := &fakeConnPolicySource{targets: map[string][]twvoice.VoiceV1ConnectionPolicyTarget{"NY1": append(append([]twvoice.VoiceV1ConnectionPolicyTarget{}, twoTargets...), twoTargets[0])}}
		dst := &fakeConnPolicyDest{targetPages: existingOne}
		res := &Result{}

		if err := migrateConnectionPolicyTargets(context.Background(), src, dst, "NY1", "Primary", "NYnew", Options{DryRun: true}, res); err != nil {
			t.Fatalf("dry-run migrate: %v", err)
		}
		if res.Count(StatusSkipped) != 1 || res.Count(StatusPlanned) != 2 || len(dst.createdTargets) != 0 {
			t.Errorf("expected 1 skipped and 2 planned with no creates, got %+v", res.Items)
		}
	})

	t.Run("none on destination and two in source creates both", func(t *testing.T) {
		src := &fakeConnPolicySource{targets: map[string][]twvoice.VoiceV1ConnectionPolicyTarget{"NY1": twoTargets}}
		dst := &fakeConnPolicyDest{}
		res := &Result{}

		if err := migrateConnectionPolicyTargets(context.Background(), src, dst, "NY1", "Primary", "NYnew", Options{}, res); err != nil {
			t.Fatalf("migrate: %v", err)
		}
		if res.Count(StatusCreated) != 2 || len(dst.createdTargets) != 2 || res.HasFailures() {
			t.Errorf("expected both created, got %+v", res.Items)
		}
	})
}

func TestMigrateConnectionPolicyTargets_PartialFailureConvergesOnNextRun(t *testing.T) {
	const uri = "sip:retry@example.com"
	src := &fakeConnPolicySource{targets: map[string][]twvoice.VoiceV1ConnectionPolicyTarget{"NY1": {
		{Target: strp(uri), Priority: 1, Weight: 10},
		{Target: strp(uri), Priority: 2, Weight: 20},
	}}}

	for _, failAt := range []int{1, 2} {
		t.Run(fmt.Sprintf("create call %d fails once", failAt), func(t *testing.T) {
			dst := &fakeConnPolicyDest{failTargetCreateAt: failAt}

			first := &Result{}
			if err := migrateConnectionPolicyTargets(context.Background(), src, dst, "NY1", "Primary", "NYnew", Options{}, first); err != nil {
				t.Fatalf("first run: %v", err)
			}
			if first.Count(StatusCreated) != 1 || first.Count(StatusFailed) != 1 || len(dst.existingTargets) != 1 {
				t.Fatalf("first run expected 1 created and 1 failed with 1 persisted target, got %+v", first.Items)
			}

			dst.failTargetCreateAt = 0
			second := &Result{}
			if err := migrateConnectionPolicyTargets(context.Background(), src, dst, "NY1", "Primary", "NYnew", Options{}, second); err != nil {
				t.Fatalf("second run: %v", err)
			}
			if second.Count(StatusSkipped) != 1 || second.Count(StatusCreated) != 1 || second.HasFailures() || len(dst.existingTargets) != 2 {
				t.Fatalf("second run expected only missing target created, got %+v", second.Items)
			}

			third := &Result{}
			if err := migrateConnectionPolicyTargets(context.Background(), src, dst, "NY1", "Primary", "NYnew", Options{}, third); err != nil {
				t.Fatalf("third run: %v", err)
			}
			if third.Count(StatusSkipped) != 2 || len(dst.existingTargets) != 2 {
				t.Errorf("third run should skip everything, got %+v", third.Items)
			}
		})
	}
}

func TestMigrateConnectionPolicyTargets_EmptyURILeavesCountsUntouched(t *testing.T) {
	const uri = "sip:counted@example.com"
	src := &fakeConnPolicySource{targets: map[string][]twvoice.VoiceV1ConnectionPolicyTarget{"NY1": {
		{Target: strp(uri), Priority: 1},
		{Target: nil},
		{Target: strp(""), Priority: 5},
		{Target: strp(uri), Priority: 2},
	}}}
	dst := &fakeConnPolicyDest{existingTargets: []voiceml.VoiceV1ConnectionPolicyTarget{
		{Target: nil},
		{Target: strp(uri)},
	}}
	res := &Result{}

	if err := migrateConnectionPolicyTargets(context.Background(), src, dst, "NY1", "Primary", "NYnew", Options{}, res); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if res.Count(StatusSkipped) != 1 || res.Count(StatusFailed) != 2 || res.Count(StatusCreated) != 1 {
		t.Fatalf("unexpected statuses: %+v", res.Items)
	}
	for _, i := range []int{1, 2} {
		if res.Items[i].Status != StatusFailed || res.Items[i].Detail != "source target has no target URI" {
			t.Errorf("item[%d] = %+v, want empty-URI failure", i, res.Items[i])
		}
	}
	if len(dst.createdTargets) != 1 || dst.createdTargets[0].Priority == nil || *dst.createdTargets[0].Priority != 2 {
		t.Errorf("expected only the second valid target created, got %+v", dst.createdTargets)
	}
}
