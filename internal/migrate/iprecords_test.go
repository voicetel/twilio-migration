package migrate

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	twvoice "github.com/twilio/twilio-go/rest/voice/v1"
	voiceml "github.com/voicetel/voiceml-go-sdk"
)

type fakeIPRecordSource struct {
	records []twvoice.VoiceV1IpRecord
	err     error
}

func (f fakeIPRecordSource) ListIpRecord(*twvoice.ListIpRecordParams) ([]twvoice.VoiceV1IpRecord, error) {
	return f.records, f.err
}

type v1FakePage[T any] struct {
	items   []T
	nextURL *string
	err     error
}

// v1PageScript serves scripted pages keyed by the request cursor: "first" for
// the initial empty params, "token:<PageToken>" or "page:<Page>" afterwards.
type v1PageScript[T any] struct {
	pages    map[string]v1FakePage[T]
	requests []voiceml.V1PageParams
}

func (s *v1PageScript[T]) next(params voiceml.V1PageParams) (v1FakePage[T], error) {
	s.requests = append(s.requests, params)
	pg, ok := s.pages[v1CursorKey(params)]
	if !ok {
		return v1FakePage[T]{}, fmt.Errorf("unexpected page request: %+v", params)
	}
	return pg, pg.err
}

func v1CursorKey(params voiceml.V1PageParams) string {
	if params.PageToken != nil {
		return "token:" + *params.PageToken
	}
	if params.Page != nil {
		return fmt.Sprintf("page:%d", *params.Page)
	}
	return "first"
}

type fakeIPRecordDest struct {
	existing  []voiceml.VoiceV1IpRecord
	pages     map[string]v1FakePage[voiceml.VoiceV1IpRecord]
	script    *v1PageScript[voiceml.VoiceV1IpRecord]
	listErr   error
	createErr error
	created   []voiceml.CreateVoiceV1IpRecordParams
}

func (f *fakeIPRecordDest) ListIpRecords(_ context.Context, params voiceml.V1PageParams) (*voiceml.VoiceV1IpRecordList, error) {
	if f.pages != nil || f.script != nil {
		if f.script == nil {
			f.script = &v1PageScript[voiceml.VoiceV1IpRecord]{pages: f.pages}
		}
		pg, err := f.script.next(params)
		if err != nil {
			return nil, err
		}
		return &voiceml.VoiceV1IpRecordList{IpRecords: pg.items, Meta: voiceml.VoiceV1Meta{NextPageURL: pg.nextURL}}, nil
	}
	if f.listErr != nil {
		return nil, f.listErr
	}
	return &voiceml.VoiceV1IpRecordList{IpRecords: f.existing}, nil
}

func (f *fakeIPRecordDest) CreateIpRecord(_ context.Context, p voiceml.CreateVoiceV1IpRecordParams) (*voiceml.VoiceV1IpRecord, error) {
	if f.createErr != nil {
		return nil, f.createErr
	}
	f.created = append(f.created, p)
	return &voiceml.VoiceV1IpRecord{IpAddress: strp(p.IpAddress)}, nil
}

// assertV1PaginationScenarios runs the shared Voice v1 cursor-pagination edge
// cases against one listAllVoiceV1 instantiation so every loop branch is
// exercised for each concrete list type.
func assertV1PaginationScenarios[T any](t *testing.T, run func(*v1PageScript[T]) ([]T, error)) {
	t.Helper()
	item := func() []T { return make([]T, 1) }

	t.Run("two pages with token and page cursor", func(t *testing.T) {
		script := &v1PageScript[T]{pages: map[string]v1FakePage[T]{
			"first":      {items: item(), nextURL: strp("https://voiceml.test/v1/Things?PageSize=1&Page=1&PageToken=tok2")},
			"token:tok2": {items: item()},
		}}
		out, err := run(script)
		if err != nil || len(out) != 2 || len(script.requests) != 2 {
			t.Fatalf("out=%d err=%v requests=%d", len(out), err, len(script.requests))
		}
		second := script.requests[1]
		if second.PageToken == nil || *second.PageToken != "tok2" || second.Page == nil || *second.Page != 1 {
			t.Errorf("second request cursor=%+v, want PageToken=tok2 Page=1", second)
		}
	})

	t.Run("page number only cursor", func(t *testing.T) {
		script := &v1PageScript[T]{pages: map[string]v1FakePage[T]{
			"first":  {items: item(), nextURL: strp("https://voiceml.test/v1/Things?Page=3")},
			"page:3": {items: item()},
		}}
		out, err := run(script)
		if err != nil || len(out) != 2 || len(script.requests) != 2 {
			t.Fatalf("out=%d err=%v requests=%d", len(out), err, len(script.requests))
		}
		second := script.requests[1]
		if second.Page == nil || *second.Page != 3 || second.PageToken != nil {
			t.Errorf("second request cursor=%+v, want Page=3 and nil PageToken", second)
		}
	})

	t.Run("first page fetch error", func(t *testing.T) {
		boom := errors.New("page one boom")
		script := &v1PageScript[T]{pages: map[string]v1FakePage[T]{
			"first": {err: boom},
		}}
		out, err := run(script)
		if !errors.Is(err, boom) || out != nil {
			t.Errorf("out=%v err=%v, want wrapped/returned boom", out, err)
		}
	})

	t.Run("page two fetch error", func(t *testing.T) {
		boom := errors.New("page two boom")
		script := &v1PageScript[T]{pages: map[string]v1FakePage[T]{
			"first":      {items: item(), nextURL: strp("https://voiceml.test/v1/Things?PageToken=tok2")},
			"token:tok2": {err: boom},
		}}
		out, err := run(script)
		if !errors.Is(err, boom) || out != nil || len(script.requests) != 2 {
			t.Errorf("out=%v err=%v requests=%d, want page-2 boom after 2 requests", out, err, len(script.requests))
		}
	})

	t.Run("unparseable next page URL", func(t *testing.T) {
		script := &v1PageScript[T]{pages: map[string]v1FakePage[T]{
			"first": {items: item(), nextURL: strp("://missing")},
		}}
		out, err := run(script)
		if err == nil || !strings.Contains(err.Error(), "parse next page URL") || out != nil || len(script.requests) != 1 {
			t.Errorf("out=%v err=%v, want parse next page URL error after page 1", out, err)
		}
	})

	t.Run("non-integer Page in next page URL", func(t *testing.T) {
		script := &v1PageScript[T]{pages: map[string]v1FakePage[T]{
			"first": {items: item(), nextURL: strp("https://voiceml.test/v1/Things?Page=abc&PageToken=tok2")},
		}}
		out, err := run(script)
		if err == nil || !strings.Contains(err.Error(), "parse next page number") || out != nil || len(script.requests) != 1 {
			t.Errorf("out=%v err=%v, want parse next page number error after page 1", out, err)
		}
	})

	t.Run("next page URL without cursor", func(t *testing.T) {
		script := &v1PageScript[T]{pages: map[string]v1FakePage[T]{
			"first": {items: item(), nextURL: strp("https://voiceml.test/v1/Things?PageSize=10")},
		}}
		out, err := run(script)
		if err == nil || !strings.Contains(err.Error(), "carries no page cursor") || out != nil || len(script.requests) != 1 {
			t.Errorf("out=%v err=%v, want no-cursor error after page 1", out, err)
		}
	})

	t.Run("repeated next page URL stops without infinite loop", func(t *testing.T) {
		u := strp("https://voiceml.test/v1/Things?PageToken=tok2")
		script := &v1PageScript[T]{pages: map[string]v1FakePage[T]{
			"first":      {items: item(), nextURL: u},
			"token:tok2": {items: item(), nextURL: u},
		}}
		out, err := run(script)
		if err == nil || !strings.Contains(err.Error(), "repeats cursor") || out != nil || len(script.requests) != 2 {
			t.Errorf("out=%v err=%v requests=%d, want repeated-cursor error after 2 requests", out, err, len(script.requests))
		}
	})
}

func TestAllIPRecords_PaginationScenarios(t *testing.T) {
	assertV1PaginationScenarios(t, func(script *v1PageScript[voiceml.VoiceV1IpRecord]) ([]voiceml.VoiceV1IpRecord, error) {
		return allIPRecords(context.Background(), &fakeIPRecordDest{script: script})
	})
}

func TestMigrateIPRecords(t *testing.T) {
	src := fakeIPRecordSource{records: []twvoice.VoiceV1IpRecord{
		{IpAddress: strp("203.0.113.4"), FriendlyName: strp("hq"), CidrPrefixLength: 32},
		{IpAddress: strp("203.0.113.5")}, // exists → skip
		{IpAddress: nil},                 // no address → fail
	}}
	dst := &fakeIPRecordDest{existing: []voiceml.VoiceV1IpRecord{{IpAddress: strp("203.0.113.5")}}}

	res, err := migrateIPRecords(context.Background(), src, dst, Options{})
	if err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if res.Resource != "ip-records" || res.Count(StatusCreated) != 1 || res.Count(StatusSkipped) != 1 || res.Count(StatusFailed) != 1 {
		t.Errorf("counts: %+v", res)
	}
	if len(dst.created) != 1 || dst.created[0].CidrPrefixLength == nil || *dst.created[0].CidrPrefixLength != 32 {
		t.Errorf("CIDR not mapped: %+v", dst.created)
	}
	if dst.created[0].FriendlyName == nil || *dst.created[0].FriendlyName != "hq" {
		t.Errorf("friendly name not mapped: %+v", dst.created)
	}
}

func TestMigrateIPRecords_NoCidr(t *testing.T) {
	src := fakeIPRecordSource{records: []twvoice.VoiceV1IpRecord{{IpAddress: strp("203.0.113.6"), CidrPrefixLength: 0}}}
	dst := &fakeIPRecordDest{}

	if _, err := migrateIPRecords(context.Background(), src, dst, Options{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if len(dst.created) != 1 || dst.created[0].CidrPrefixLength != nil {
		t.Errorf("expected no CIDR set, got %+v", dst.created)
	}
}

func TestMigrateIPRecords_SkipsRecordOnDestinationPageTwo(t *testing.T) {
	src := fakeIPRecordSource{records: []twvoice.VoiceV1IpRecord{
		{IpAddress: strp("203.0.113.1"), FriendlyName: strp("p1-exists"), CidrPrefixLength: 32},
		{IpAddress: strp("203.0.113.2"), FriendlyName: strp("p2-exists"), CidrPrefixLength: 24},
		{IpAddress: strp("203.0.113.3"), FriendlyName: strp("new"), CidrPrefixLength: 32},
	}}
	dst := &fakeIPRecordDest{
		pages: map[string]v1FakePage[voiceml.VoiceV1IpRecord]{
			"first": {
				items:   []voiceml.VoiceV1IpRecord{{IpAddress: strp("203.0.113.1")}},
				nextURL: strp("https://voiceml.test/v1/IpRecords?PageSize=1&Page=1&PageToken=ip2"),
			},
			"token:ip2": {
				items: []voiceml.VoiceV1IpRecord{{IpAddress: strp("203.0.113.2"), CidrPrefixLength: 24}},
			},
		},
	}

	res, err := migrateIPRecords(context.Background(), src, dst, Options{})
	if err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if res.Count(StatusSkipped) != 2 || res.Count(StatusCreated) != 1 || res.HasFailures() {
		t.Errorf("unexpected items: %+v", res.Items)
	}
	if len(dst.created) != 1 || dst.created[0].IpAddress != "203.0.113.3" {
		t.Errorf("expected only 203.0.113.3 created, got %+v", dst.created)
	}
}

func TestMigrateIPRecords_RealSDKMultiPageAndPageTwoError(t *testing.T) {
	const acct = "AC00000000000000000000000000abcd"
	newClient := func(t *testing.T, handler http.Handler) *voiceml.VoiceV1Service {
		t.Helper()
		srv := httptest.NewServer(handler)
		t.Cleanup(srv.Close)
		zero := 0
		c, err := voiceml.NewClient(voiceml.ClientOptions{
			AccountSid: acct,
			AuthToken:  "voicemltoken000000000000000000",
			BaseURL:    srv.URL,
			MaxRetries: &zero,
		})
		if err != nil {
			t.Fatalf("voiceml.NewClient: %v", err)
		}
		return c.VoiceV1
	}

	t.Run("page two record skipped and PageToken plus Page forwarded", func(t *testing.T) {
		var sawPage2 atomic.Bool
		var posts atomic.Int32
		v1 := newClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if r.Method == http.MethodPost {
				posts.Add(1)
				w.WriteHeader(http.StatusCreated)
				_, _ = w.Write([]byte(`{"sid":"ILnew","ip_address":"203.0.113.99"}`))
				return
			}
			if r.URL.Path != "/v1/IpRecords" {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			switch r.URL.Query().Get("PageToken") {
			case "":
				_, _ = fmt.Fprintf(w, `{"ip_records":[{"sid":"IL1","ip_address":"203.0.113.10"}],"meta":{"page":0,"page_size":1,"next_page_url":%q}}`, "http://"+r.Host+"/v1/IpRecords?PageSize=1&Page=1&PageToken=ip-page-2")
			case "ip-page-2":
				sawPage2.Store(true)
				_, _ = w.Write([]byte(`{"ip_records":[{"sid":"IL2","ip_address":"203.0.113.11"}],"meta":{"page":1,"page_size":1,"next_page_url":null}}`))
			default:
				w.WriteHeader(http.StatusBadRequest)
			}
		}))

		src := fakeIPRecordSource{records: []twvoice.VoiceV1IpRecord{
			{IpAddress: strp("203.0.113.10")},
			{IpAddress: strp("203.0.113.11")},
			{IpAddress: strp("203.0.113.99")},
		}}
		res, err := migrateIPRecords(context.Background(), src, v1, Options{})
		if err != nil {
			t.Fatalf("migrate: %v", err)
		}
		if !sawPage2.Load() {
			t.Error("destination page 2 was never requested")
		}
		if res.Count(StatusSkipped) != 2 || res.Count(StatusCreated) != 1 || posts.Load() != 1 {
			t.Errorf("unexpected result: %+v", res.Items)
		}
	})

	t.Run("page two server error is wrapped", func(t *testing.T) {
		v1 := newClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if r.URL.Query().Get("PageToken") == "ip-page-2" {
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte(`{"code":20004,"message":"ip page two failed","status":500}`))
				return
			}
			_, _ = fmt.Fprintf(w, `{"ip_records":[{"ip_address":"203.0.113.10"}],"meta":{"next_page_url":%q}}`, "http://"+r.Host+"/v1/IpRecords?PageToken=ip-page-2")
		}))
		_, err := migrateIPRecords(context.Background(), fakeIPRecordSource{}, v1, Options{})
		if err == nil || !strings.Contains(err.Error(), "list VoiceML IP records") || !strings.Contains(err.Error(), "ip page two failed") {
			t.Fatalf("expected wrapped page-2 error, got %v", err)
		}
	})
}

func TestMigrateIPRecordsDryRunAndErrors(t *testing.T) {
	src := fakeIPRecordSource{records: []twvoice.VoiceV1IpRecord{{IpAddress: strp("203.0.113.7")}}}

	dst := &fakeIPRecordDest{}
	res, err := migrateIPRecords(context.Background(), src, dst, Options{DryRun: true})
	if err != nil || res.Count(StatusPlanned) != 1 {
		t.Fatalf("dry run: err=%v res=%+v", err, res)
	}
	if len(dst.created) != 0 {
		t.Errorf("dry run must not create IP records: %+v", dst.created)
	}

	res, _ = migrateIPRecords(context.Background(), src, &fakeIPRecordDest{createErr: errors.New("x")}, Options{})
	if res.Count(StatusFailed) != 1 || res.Items[0].Detail != "x" {
		t.Errorf("create error: %+v", res)
	}

	srcErr := errors.New("d")
	if _, err := migrateIPRecords(context.Background(), fakeIPRecordSource{err: srcErr}, &fakeIPRecordDest{}, Options{}); !errors.Is(err, srcErr) || !strings.Contains(err.Error(), "list Twilio IP records") {
		t.Errorf("want wrapped source error, got %v", err)
	}
	listErr := errors.New("d")
	if _, err := migrateIPRecords(context.Background(), src, &fakeIPRecordDest{listErr: listErr}, Options{}); !errors.Is(err, listErr) || !strings.Contains(err.Error(), "list VoiceML IP records") {
		t.Errorf("want wrapped dest list error, got %v", err)
	}
}

func TestIPRecordsMigrateAdapter(t *testing.T) {
	clients, cleanup := newWiringTestClients(t)
	defer cleanup()
	for _, opts := range []Options{{}, {DryRun: true}} {
		res, err := (IPRecords{}).Migrate(context.Background(), clients, opts)
		if err != nil || len(res.Items) != 0 || res.Resource != "ip-records" {
			t.Errorf("adapter (opts=%+v): res=%+v err=%v", opts, res, err)
		}
	}
}

func TestIPRecordsName(t *testing.T) {
	if (IPRecords{}).Name() != "ip-records" {
		t.Errorf("name=%q", (IPRecords{}).Name())
	}
}

func TestIPRange(t *testing.T) {
	for _, tc := range []struct {
		addr   string
		prefix int
		want   string
	}{
		{"203.0.113.0", 0, "203.0.113.0"},
		{"203.0.113.0", 32, "203.0.113.0"},
		{"203.0.113.0", 24, "203.0.113.0/24"},
		{"", 24, ""},
	} {
		if got := ipRange(tc.addr, tc.prefix); got != tc.want {
			t.Errorf("ipRange(%q, %d)=%q want %q", tc.addr, tc.prefix, got, tc.want)
		}
	}
}

// The same address with another prefix length covers other hosts.
func TestMigrateIPRecords_PrefixLengthTellsRecordsApart(t *testing.T) {
	src := fakeIPRecordSource{records: []twvoice.VoiceV1IpRecord{
		{IpAddress: strp("203.0.113.0"), CidrPrefixLength: 24},
		{IpAddress: strp("203.0.113.0"), CidrPrefixLength: 32},
	}}
	dst := &fakeIPRecordDest{existing: []voiceml.VoiceV1IpRecord{{IpAddress: strp("203.0.113.0")}}}

	res, err := migrateIPRecords(context.Background(), src, dst, Options{})
	if err != nil {
		t.Fatalf("migrate: %v", err)
	}
	want := []ItemResult{
		{ID: "203.0.113.0/24", Status: StatusCreated},
		{ID: "203.0.113.0", Status: StatusSkipped, Detail: "already present on VoiceML"},
	}
	if !slices.Equal(res.Items, want) {
		t.Errorf("items=%+v want %+v", res.Items, want)
	}
	if len(dst.created) != 1 || voiceml.IntValue(dst.created[0].CidrPrefixLength) != 24 {
		t.Errorf("created=%+v", dst.created)
	}
}

// VoiceML refuses every new record; the reader has to learn that it is not
// about this address, before the run and after it.
func TestMigrateIPRecords_SaysThatVoiceMLRefusesNewRecords(t *testing.T) {
	src := fakeIPRecordSource{records: []twvoice.VoiceV1IpRecord{{IpAddress: strp("203.0.113.7")}}}
	refused := &voiceml.APIError{StatusCode: http.StatusForbidden, Code: 20003, Message: "Not authorized to claim the specified IP address or CIDR block"}
	other := &voiceml.APIError{StatusCode: http.StatusForbidden, Code: 20403, Message: "forbidden"}
	for _, tc := range []struct {
		name string
		err  error
		opts Options
		want ItemResult
	}{
		{"dry run", nil, Options{DryRun: true}, ItemResult{"203.0.113.7", StatusPlanned, ipRecordRefusalNote}},
		{"refused", refused, Options{}, ItemResult{"203.0.113.7", StatusFailed, refused.Error() + "; " + ipRecordRefusalNote}},
		{"refused for another reason", other, Options{}, ItemResult{"203.0.113.7", StatusFailed, other.Error()}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res, err := migrateIPRecords(context.Background(), src, &fakeIPRecordDest{createErr: tc.err}, tc.opts)
			if err != nil || !slices.Equal(res.Items, []ItemResult{tc.want}) {
				t.Errorf("items=%+v err=%v, want %+v", res.Items, err, tc.want)
			}
		})
	}
}
