package migrate

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	twilio "github.com/twilio/twilio-go"
	twclient "github.com/twilio/twilio-go/client"
	twapi "github.com/twilio/twilio-go/rest/api/v2010"
	voiceml "github.com/voicetel/voiceml-go-sdk"
)

const (
	apiKeyTestAccountSID = "AC00000000000000000000000000abcd"
	apiKeyCanaryA        = "SK_SECRET_CANARY_do_not_leak_AAA111"
	apiKeyCanaryB        = "SK_SECRET_CANARY_do_not_leak_BBB222"
	apiKeyCanaryC        = "SK_SECRET_CANARY_do_not_leak_CCC333"
)

var apiKeyAllCanaries = []string{apiKeyCanaryA, apiKeyCanaryB, apiKeyCanaryC}

type fakeAPIKeySource struct {
	keys []twapi.ApiV2010Key
	err  error
}

func (f fakeAPIKeySource) ListKey(*twapi.ListKeyParams) ([]twapi.ApiV2010Key, error) {
	return f.keys, f.err
}

// fakeAPIKeyDest implements only apiKeyDest (not Iterate), exercising the List
// page-token fallback. Create errors and minted secrets are indexed by Create
// call order (skipped items never call Create).
type fakeAPIKeyDest struct {
	existing   []voiceml.Key
	pages      []voiceml.KeyList
	listErrs   []error
	createErrs []error
	createSids []string
	createSecs []string
	addToExist bool

	created    []voiceml.CreateKeyParams
	listParams []voiceml.ListPageParams
}

func (f *fakeAPIKeyDest) List(_ context.Context, params voiceml.ListPageParams) (*voiceml.KeyList, error) {
	i := len(f.listParams)
	f.listParams = append(f.listParams, params)
	if i < len(f.listErrs) && f.listErrs[i] != nil {
		return nil, f.listErrs[i]
	}
	if f.pages != nil {
		if i >= len(f.pages) {
			return nil, errors.New("unexpected extra List call")
		}
		return &f.pages[i], nil
	}
	return &voiceml.KeyList{Keys: f.existing}, nil
}

func (f *fakeAPIKeyDest) Create(_ context.Context, p voiceml.CreateKeyParams) (*voiceml.NewKey, error) {
	i := len(f.created)
	f.created = append(f.created, p)
	if i < len(f.createErrs) && f.createErrs[i] != nil {
		return nil, f.createErrs[i]
	}
	sid := fmt.Sprintf("SKFAKE%026d", i+1)
	if i < len(f.createSids) && f.createSids[i] != "" {
		sid = f.createSids[i]
	}
	var sec *string
	if i < len(f.createSecs) && f.createSecs[i] != "" {
		sec = strp(f.createSecs[i])
	}
	k := voiceml.Key{Sid: strp(sid), FriendlyName: p.FriendlyName}
	if f.addToExist {
		f.existing = append(f.existing, k)
	}
	return &voiceml.NewKey{Key: k, Secret: sec}, nil
}

type apiKeyRoundTripFunc func(*http.Request) (*http.Response, error)

func (f apiKeyRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func apiKeyHTTPResponse(req *http.Request, status int, body string) *http.Response {
	return &http.Response{
		Request:    req,
		StatusCode: status,
		Status:     fmt.Sprintf("%d %s", status, http.StatusText(status)),
		Proto:      "HTTP/1.1",
		ProtoMajor: 1,
		ProtoMinor: 1,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func apiKeyVoiceMLClient(t *testing.T, baseURL string, rt http.RoundTripper) *voiceml.Client {
	t.Helper()
	zero := 0
	opts := voiceml.ClientOptions{
		AccountSid: apiKeyTestAccountSID,
		AuthToken:  "voicemltoken000000000000000000",
		BaseURL:    baseURL,
		MaxRetries: &zero,
	}
	if rt != nil {
		opts.HTTPClient = &http.Client{Transport: rt}
	}
	client, err := voiceml.NewClient(opts)
	if err != nil {
		t.Fatalf("voiceml.NewClient: %v", err)
	}
	return client
}

func apiKeyTwilioAPI(rt http.RoundTripper) *twapi.ApiService {
	tc := &twclient.Client{
		Credentials: twclient.NewCredentials(apiKeyTestAccountSID, "twiliotoken0000000000000000000"),
		HTTPClient:  &http.Client{Transport: rt},
	}
	tc.SetAccountSid(apiKeyTestAccountSID)
	rc := twilio.NewRestClientWithParams(twilio.ClientParams{Client: tc})
	return rc.Api
}

func apiKeyCaptureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(prev) })
	return &buf
}

func apiKeyAllText(res Result) string {
	var b strings.Builder
	b.WriteString(res.Resource)
	for _, it := range res.Items {
		b.WriteString("\n")
		b.WriteString(it.ID)
		b.WriteString("|")
		b.WriteString(string(it.Status))
		b.WriteString("|")
		b.WriteString(it.Detail)
	}
	return b.String()
}

func apiKeyAssertNoCanary(t *testing.T, where, text string, canaries ...string) {
	t.Helper()
	for _, c := range canaries {
		if strings.Contains(text, c) {
			t.Errorf("secret canary leaked in %s: %q", where, text)
		}
	}
}

func TestAPIKeysMetadata(t *testing.T) {
	if got := (APIKeys{}).Name(); got != "api-keys" {
		t.Errorf("Name() = %q, want %q", got, "api-keys")
	}
	for _, m := range Default() {
		if m.Name() == "api-keys" {
			t.Error("api-keys must not be registered in Default(); it is opt-in")
		}
	}
}

func TestAPIKeysMigrate_WiringEmptySource(t *testing.T) {
	clients, cleanup := newWiringTestClients(t)
	defer cleanup()

	res, err := APIKeys{}.Migrate(context.Background(), clients, Options{})
	if err != nil {
		t.Fatalf("APIKeys.Migrate: %v", err)
	}
	if res.Resource != "api-keys" {
		t.Errorf("Resource = %q, want %q", res.Resource, "api-keys")
	}
	if len(res.Items) != 0 {
		t.Errorf("expected 0 items against an empty source, got %+v", res.Items)
	}
}

func TestMigrateAPIKeys_Table(t *testing.T) {
	srcListErr := errors.New("twilio api unavailable")
	dstListErr := errors.New("voiceml list unavailable")
	page2Err := errors.New("page 2 unavailable")
	createFailErr := &voiceml.APIError{StatusCode: http.StatusBadRequest, Message: "friendly name rejected"}

	nextWithToken := func(token string) *voiceml.Page {
		return &voiceml.Page{
			NextPageURI: strp("/2010-04-01/Accounts/" + apiKeyTestAccountSID + "/Keys.json?PageToken=" + token),
			PageSize:    1,
		}
	}

	type tc struct {
		name        string
		srcKeys     []twapi.ApiV2010Key
		srcErr      error
		dst         *fakeAPIKeyDest
		dryRun      bool
		wantErrSub  string
		wantErrIs   error
		wantCreated int
		wantSkipped int
		wantPlanned int
		wantFailed  int
		check       func(t *testing.T, res Result, dst *fakeAPIKeyDest)
	}

	cases := []tc{
		{
			name: "empty source produces no items",
			dst:  &fakeAPIKeyDest{},
			check: func(t *testing.T, _ Result, dst *fakeAPIKeyDest) {
				if len(dst.listParams) != 1 {
					t.Errorf("List calls = %d, want 1 (idempotency reads destination even on empty source)", len(dst.listParams))
				}
			},
		},
		{
			name:    "create success surfaces SID and secret once in Detail",
			srcKeys: []twapi.ApiV2010Key{{FriendlyName: strp("alpha")}, {FriendlyName: strp("beta")}},
			dst: &fakeAPIKeyDest{
				createSids: []string{"SKNEW00000000000000000000000a", "SKNEW00000000000000000000000b"},
				createSecs: []string{apiKeyCanaryA, apiKeyCanaryB},
			},
			wantCreated: 2,
			check: func(t *testing.T, res Result, dst *fakeAPIKeyDest) {
				pairs := [][2]string{
					{res.Items[0].ID, res.Items[0].Detail},
					{res.Items[1].ID, res.Items[1].Detail},
				}
				if pairs[0][0] != "alpha" || pairs[1][0] != "beta" {
					t.Errorf("unexpected IDs: %+v", pairs)
				}
				if strings.Count(pairs[0][1], "SKNEW00000000000000000000000a") != 1 || strings.Count(pairs[0][1], apiKeyCanaryA) != 1 {
					t.Errorf("item 0 Detail must contain SID and secret once: %q", pairs[0][1])
				}
				if strings.Count(pairs[1][1], "SKNEW00000000000000000000000b") != 1 || strings.Count(pairs[1][1], apiKeyCanaryB) != 1 {
					t.Errorf("item 1 Detail must contain SID and secret once: %q", pairs[1][1])
				}
				all := apiKeyAllText(res)
				if strings.Count(all, apiKeyCanaryA) != 1 || strings.Count(all, apiKeyCanaryB) != 1 {
					t.Errorf("each secret must appear exactly once in the whole result: %q", all)
				}
				if len(dst.created) != 2 || deref(dst.created[0].FriendlyName) != "alpha" || deref(dst.created[1].FriendlyName) != "beta" {
					t.Errorf("unexpected create params: %+v", dst.created)
				}
			},
		},
		{
			name: "duplicate names partial overlap uses count matching",
			srcKeys: []twapi.ApiV2010Key{
				{FriendlyName: strp("build")},
				{FriendlyName: strp("build")},
				{FriendlyName: strp("build")},
			},
			dst: &fakeAPIKeyDest{
				existing: []voiceml.Key{
					{FriendlyName: strp("build")},
					{FriendlyName: strp("build ")},
					{FriendlyName: strp("   ")},
					{FriendlyName: nil},
				},
				createSids: []string{"SKNEW00000000000000000000001a", "SKNEW00000000000000000000001b"},
				createSecs: []string{apiKeyCanaryA, apiKeyCanaryB},
			},
			wantCreated: 2,
			wantSkipped: 1,
			check: func(t *testing.T, res Result, dst *fakeAPIKeyDest) {
				wantIDs := []string{"build", "build (2)", "build (3)"}
				for i, id := range wantIDs {
					if res.Items[i].ID != id {
						t.Errorf("item %d ID = %q, want %q", i, res.Items[i].ID, id)
					}
				}
				if res.Items[0].Status != StatusSkipped || res.Items[0].Detail != "already present on VoiceML" {
					t.Errorf("first build should skip: %+v", res.Items[0])
				}
				if len(dst.created) != 2 || deref(dst.created[0].FriendlyName) != "build" || deref(dst.created[1].FriendlyName) != "build" {
					t.Errorf("excess creates must use the original friendly name, not the display ID: %+v", dst.created)
				}
			},
		},
		{
			name:        "destination has more matching keys than source skips all",
			srcKeys:     []twapi.ApiV2010Key{{FriendlyName: strp("build")}},
			dst:         &fakeAPIKeyDest{existing: []voiceml.Key{{FriendlyName: strp("build")}, {FriendlyName: strp("build")}, {FriendlyName: strp("build")}}},
			wantSkipped: 1,
			check: func(t *testing.T, res Result, dst *fakeAPIKeyDest) {
				if len(dst.created) != 0 || len(res.Items) != 1 || res.Items[0].ID != "build" {
					t.Errorf("unexpected result: %+v created=%+v", res.Items, dst.created)
				}
			},
		},
		{
			name:        "dry-run with more existing on destination still skips and mints nothing",
			srcKeys:     []twapi.ApiV2010Key{{FriendlyName: strp("build")}},
			dst:         &fakeAPIKeyDest{existing: []voiceml.Key{{FriendlyName: strp("build")}, {FriendlyName: strp("build")}, {FriendlyName: strp("build")}}},
			dryRun:      true,
			wantSkipped: 1,
			check: func(t *testing.T, _ Result, dst *fakeAPIKeyDest) {
				if len(dst.created) != 0 {
					t.Errorf("dry-run must never call Create: %+v", dst.created)
				}
			},
		},
		{
			name: "dry-run plans only excess named keys with zero Create calls",
			srcKeys: []twapi.ApiV2010Key{
				{FriendlyName: strp("build")},
				{FriendlyName: strp("build")},
				{FriendlyName: strp("new-key")},
				{FriendlyName: strp("")},
				{FriendlyName: strp(" \t ")},
			},
			dst: &fakeAPIKeyDest{
				existing:   []voiceml.Key{{FriendlyName: strp("build")}},
				createErrs: []error{errors.New("Create must not be called during dry-run")},
			},
			dryRun:      true,
			wantSkipped: 3,
			wantPlanned: 2,
			check: func(t *testing.T, res Result, dst *fakeAPIKeyDest) {
				wantIDs := []string{"build", "build (2)", "new-key", "unnamed API key", "unnamed API key (2)"}
				for i, id := range wantIDs {
					if res.Items[i].ID != id {
						t.Errorf("item %d ID = %q, want %q", i, res.Items[i].ID, id)
					}
				}
				for _, i := range []int{1, 2} {
					if res.Items[i].Status != StatusPlanned || res.Items[i].Detail != "would create a new API key with a freshly generated secret" {
						t.Errorf("item %d not planned cleanly: %+v", i, res.Items[i])
					}
				}
				if len(dst.created) != 0 {
					t.Errorf("dry-run called Create %d times", len(dst.created))
				}
			},
		},
		{
			name: "nil empty and whitespace friendly names are reported not created",
			srcKeys: []twapi.ApiV2010Key{
				{FriendlyName: nil},
				{FriendlyName: strp("")},
				{FriendlyName: strp("   \t")},
				{FriendlyName: strp("named")},
			},
			dst: &fakeAPIKeyDest{
				existing:   []voiceml.Key{{FriendlyName: strp("")}, {FriendlyName: strp("  ")}},
				createSecs: []string{apiKeyCanaryC},
			},
			wantCreated: 1,
			wantSkipped: 3,
			check: func(t *testing.T, res Result, dst *fakeAPIKeyDest) {
				for i := 0; i < 3; i++ {
					it := res.Items[i]
					if it.Status != StatusSkipped || it.Detail != "source API key has no friendly name; reported, not created" {
						t.Errorf("unnamed item %d reported incorrectly: %+v", i, it)
					}
					for j := i + 1; j < 3; j++ {
						if it.ID == res.Items[j].ID {
							t.Errorf("unnamed items share ID %q", it.ID)
						}
					}
				}
				if len(dst.created) != 1 || deref(dst.created[0].FriendlyName) != "named" {
					t.Errorf("only the named key may be created: %+v", dst.created)
				}
			},
		},
		{
			name: "create failure never leaks secret and other items still skip or create",
			srcKeys: []twapi.ApiV2010Key{
				{FriendlyName: strp("build")},
				{FriendlyName: strp("bad-create")},
				{FriendlyName: strp("good-create")},
				{FriendlyName: strp("nil-secret")},
			},
			dst: &fakeAPIKeyDest{
				existing: []voiceml.Key{{FriendlyName: strp("build")}},
				// Create call 0 is "bad-create" (fails; its slot's canaryA must never appear).
				createErrs: []error{createFailErr},
				createSids: []string{"SKFAIL00000000000000000000000", "SKNEW00000000000000000000000c", "SKNEW00000000000000000000000d"},
				createSecs: []string{apiKeyCanaryA, apiKeyCanaryB, ""},
			},
			wantSkipped: 1,
			wantFailed:  1,
			wantCreated: 2,
			check: func(t *testing.T, res Result, dst *fakeAPIKeyDest) {
				if res.Items[0].Status != StatusSkipped || res.Items[0].Detail != "already present on VoiceML" {
					t.Errorf("skipped item wrong: %+v", res.Items[0])
				}
				if res.Items[1].Status != StatusFailed || res.Items[1].ID != "bad-create" || res.Items[1].Detail != createFailErr.Error() {
					t.Errorf("failed item must carry friendly-name ID and server error only: %+v", res.Items[1])
				}
				if res.Items[2].Status != StatusCreated || strings.Count(res.Items[2].Detail, apiKeyCanaryB) != 1 || strings.Count(res.Items[2].Detail, "SKNEW00000000000000000000000c") != 1 {
					t.Errorf("successful item must carry its SID and secret once: %+v", res.Items[2])
				}
				if res.Items[3].Status != StatusCreated || !strings.Contains(res.Items[3].Detail, "SKNEW00000000000000000000000d") {
					t.Errorf("item with nil secret pointer must still read SID via StringValue: %+v", res.Items[3])
				}
				if !res.HasFailures() || res.Count(StatusFailed) != 1 {
					t.Errorf("HasFailures should report the single failed item")
				}
				all := apiKeyAllText(res)
				apiKeyAssertNoCanary(t, "all non-returned slots", all, apiKeyCanaryA)
				if strings.Count(all, apiKeyCanaryB) != 1 {
					t.Errorf("returned secret canaryB must appear once overall: %q", all)
				}
			},
		},
		{
			name:       "source list error is wrapped and returned",
			srcKeys:    []twapi.ApiV2010Key{{FriendlyName: strp("a")}},
			srcErr:     srcListErr,
			dst:        &fakeAPIKeyDest{},
			wantErrSub: "list Twilio API keys",
			wantErrIs:  srcListErr,
			check: func(t *testing.T, _ Result, dst *fakeAPIKeyDest) {
				if len(dst.listParams) != 0 {
					t.Errorf("destination must not be listed when source listing fails: %+v", dst.listParams)
				}
			},
		},
		{
			name:       "destination List error on first page is wrapped and returned",
			srcKeys:    []twapi.ApiV2010Key{{FriendlyName: strp("a")}},
			dst:        &fakeAPIKeyDest{listErrs: []error{dstListErr}},
			wantErrSub: "list VoiceML API keys",
			wantErrIs:  dstListErr,
		},
		{
			name: "destination List fallback reads every page before deciding",
			srcKeys: []twapi.ApiV2010Key{
				{FriendlyName: strp("One")},
				{FriendlyName: strp("Two")},
				{FriendlyName: strp("Three")},
			},
			dst: &fakeAPIKeyDest{
				pages: []voiceml.KeyList{
					{Keys: []voiceml.Key{{FriendlyName: strp("One")}}, Page: *nextWithToken("p2")},
					{Keys: []voiceml.Key{{FriendlyName: strp("Two")}}, Page: voiceml.Page{NextPageURI: strp(""), PageSize: 1}},
				},
			},
			wantSkipped: 2,
			wantCreated: 1,
			check: func(t *testing.T, res Result, dst *fakeAPIKeyDest) {
				if len(dst.listParams) != 2 || dst.listParams[0].PageToken != "" || dst.listParams[1].PageToken != "p2" {
					t.Errorf("unexpected List page tokens: %+v", dst.listParams)
				}
				if res.Items[1].ID != "Two" || res.Items[1].Status != StatusSkipped || res.Items[2].ID != "Three" || res.Items[2].Status != StatusCreated {
					t.Errorf("page-2 item was not used for idempotency: %+v", res.Items)
				}
			},
		},
		{
			name:    "destination List fallback page-2 error is wrapped and returned",
			srcKeys: []twapi.ApiV2010Key{{FriendlyName: strp("Three")}},
			dst: &fakeAPIKeyDest{
				pages: []voiceml.KeyList{
					{Keys: []voiceml.Key{{FriendlyName: strp("One")}}, Page: *nextWithToken("p2")},
					{},
				},
				listErrs: []error{nil, page2Err},
			},
			wantErrSub: "list VoiceML API keys",
			wantErrIs:  page2Err,
			check: func(t *testing.T, _ Result, dst *fakeAPIKeyDest) {
				if len(dst.listParams) != 2 || dst.listParams[1].PageToken != "p2" {
					t.Errorf("expected two List calls ending on p2: %+v", dst.listParams)
				}
			},
		},
		{
			name: "destination List fallback stops on a repeated page token",
			srcKeys: []twapi.ApiV2010Key{
				{FriendlyName: strp("One")},
				{FriendlyName: strp("Two")},
			},
			dst: &fakeAPIKeyDest{
				pages: []voiceml.KeyList{
					{Keys: []voiceml.Key{{FriendlyName: strp("One")}}, Page: *nextWithToken("p2")},
					{Keys: []voiceml.Key{{FriendlyName: strp("Two")}}, Page: *nextWithToken("p2")},
				},
			},
			wantSkipped: 2,
			check: func(t *testing.T, _ Result, dst *fakeAPIKeyDest) {
				if len(dst.listParams) != 2 {
					t.Errorf("expected exactly 2 List calls before stopping on repeated token, got %d", len(dst.listParams))
				}
			},
		},
		{
			name:    "destination List fallback stops when NextPageURI has no PageToken",
			srcKeys: []twapi.ApiV2010Key{{FriendlyName: strp("One")}},
			dst: &fakeAPIKeyDest{
				pages: []voiceml.KeyList{
					{
						Keys: []voiceml.Key{{FriendlyName: strp("One")}},
						Page: voiceml.Page{NextPageURI: strp("/2010-04-01/Accounts/" + apiKeyTestAccountSID + "/Keys.json?Page=1")},
					},
				},
			},
			wantSkipped: 1,
			check: func(t *testing.T, _ Result, dst *fakeAPIKeyDest) {
				if len(dst.listParams) != 1 {
					t.Errorf("expected 1 List call, got %d", len(dst.listParams))
				}
			},
		},
		{
			name:       "destination List fallback invalid NextPageURI returns wrapped error",
			srcKeys:    []twapi.ApiV2010Key{{FriendlyName: strp("One")}},
			dst:        &fakeAPIKeyDest{pages: []voiceml.KeyList{{Keys: []voiceml.Key{{FriendlyName: strp("One")}}, Page: voiceml.Page{NextPageURI: strp("://bad-url")}}}},
			wantErrSub: "list VoiceML API keys: parse next page URI",
		},
	}

	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			dst := tt.dst
			if dst == nil {
				dst = &fakeAPIKeyDest{}
			}
			logBuf := apiKeyCaptureLog(t)
			res, err := apiKeyMigrate(context.Background(), fakeAPIKeySource{keys: tt.srcKeys, err: tt.srcErr}, dst, Options{DryRun: tt.dryRun})

			if tt.wantErrSub != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErrSub) {
					t.Fatalf("err = %v, want substring %q", err, tt.wantErrSub)
				}
				if tt.wantErrIs != nil && !errors.Is(err, tt.wantErrIs) {
					t.Errorf("err = %v, want errors.Is(%v)", err, tt.wantErrIs)
				}
				if len(res.Items) != 0 || len(dst.created) != 0 {
					t.Errorf("list failures must not produce items or Create calls: items=%+v created=%+v", res.Items, dst.created)
				}
			} else {
				if err != nil {
					t.Fatalf("apiKeyMigrate: %v", err)
				}
				wantTotal := tt.wantCreated + tt.wantSkipped + tt.wantPlanned + tt.wantFailed
				if len(res.Items) != wantTotal ||
					res.Count(StatusCreated) != tt.wantCreated ||
					res.Count(StatusSkipped) != tt.wantSkipped ||
					res.Count(StatusPlanned) != tt.wantPlanned ||
					res.Count(StatusFailed) != tt.wantFailed {
					t.Fatalf("status counts mismatch: %+v (items=%+v)", res, res.Items)
				}
			}

			if res.Resource != "api-keys" {
				t.Errorf("Resource = %q, want %q", res.Resource, "api-keys")
			}
			for i, it := range res.Items {
				if it.Status != StatusCreated {
					apiKeyAssertNoCanary(t, fmt.Sprintf("non-created item %d", i), it.ID+"|"+it.Detail+"|"+string(it.Status), apiKeyAllCanaries...)
				}
			}
			apiKeyAssertNoCanary(t, "log output", logBuf.String(), apiKeyAllCanaries...)

			if tt.check != nil {
				tt.check(t, res, dst)
			}
		})
	}
}

func TestMigrateAPIKeys_TwoRunIdempotencyCountMatching(t *testing.T) {
	logBuf := apiKeyCaptureLog(t)
	src := fakeAPIKeySource{keys: []twapi.ApiV2010Key{
		{FriendlyName: strp("build")},
		{FriendlyName: strp("build")},
		{FriendlyName: strp("build")},
		{FriendlyName: strp("deploy")},
		{FriendlyName: strp("")},
	}}
	dst := &fakeAPIKeyDest{
		existing:   []voiceml.Key{{FriendlyName: strp("build")}},
		addToExist: true,
		createSecs: []string{apiKeyCanaryA, apiKeyCanaryB, apiKeyCanaryC},
	}

	res1, err := apiKeyMigrate(context.Background(), src, dst, Options{})
	if err != nil {
		t.Fatalf("run 1: %v", err)
	}
	if res1.Count(StatusSkipped) != 2 || res1.Count(StatusCreated) != 3 || len(dst.created) != 3 {
		t.Fatalf("run 1 expected 2 skipped + 3 created, got %+v", res1.Items)
	}
	all1 := apiKeyAllText(res1)
	for _, c := range apiKeyAllCanaries {
		if strings.Count(all1, c) != 1 {
			t.Errorf("run 1 secret %q must be reported exactly once, got %d", c, strings.Count(all1, c))
		}
	}

	res2, err := apiKeyMigrate(context.Background(), src, dst, Options{})
	if err != nil {
		t.Fatalf("run 2: %v", err)
	}
	if res2.Count(StatusSkipped) != 5 || res2.Count(StatusCreated) != 0 || res2.Count(StatusFailed) != 0 {
		t.Fatalf("run 2 must skip every item, got %+v", res2.Items)
	}
	if len(dst.created) != 3 || len(dst.existing) != 4 {
		t.Fatalf("run 2 must not create or add keys: created=%d existing=%d", len(dst.created), len(dst.existing))
	}
	for i, it := range res2.Items {
		if it.Status != StatusSkipped {
			t.Errorf("run 2 item %d status = %s", i, it.Status)
		}
		apiKeyAssertNoCanary(t, fmt.Sprintf("run 2 item %d", i), it.ID+it.Detail, apiKeyAllCanaries...)
	}
	apiKeyAssertNoCanary(t, "logs", logBuf.String(), apiKeyAllCanaries...)
}

func TestAPIKeys_IterateMultiPageAndPageTwoError(t *testing.T) {
	keysPath := "/2010-04-01/Accounts/" + apiKeyTestAccountSID + "/Keys.json"

	t.Run("multi-page Iterate skips page-1 and page-2 matches and creates excess", func(t *testing.T) {
		logBuf := apiKeyCaptureLog(t)
		postCount := 0
		rt := apiKeyRoundTripFunc(func(req *http.Request) (*http.Response, error) {
			switch {
			case req.Method == http.MethodGet && req.URL.Path == keysPath && req.URL.Query().Get("PageToken") == "":
				return apiKeyHTTPResponse(req, http.StatusOK, `{
					"keys":[{"sid":"SKD1","friendly_name":"One"}],
					"next_page_uri":"https://voiceml.test`+keysPath+`?PageToken=p2",
					"page":0,"page_size":1
				}`), nil
			case req.Method == http.MethodGet && req.URL.Path == keysPath && req.URL.Query().Get("PageToken") == "p2":
				return apiKeyHTTPResponse(req, http.StatusOK, `{
					"keys":[{"sid":"SKD2","friendly_name":"Two"}],
					"next_page_uri":"","page":1,"page_size":1
				}`), nil
			case req.Method == http.MethodPost && req.URL.Path == keysPath:
				postCount++
				return apiKeyHTTPResponse(req, http.StatusCreated,
					`{"sid":"SKNEWITER0000000000000000000001","friendly_name":"Two","secret":"`+apiKeyCanaryC+`"}`), nil
			default:
				return nil, fmt.Errorf("unexpected request %s %s", req.Method, req.URL)
			}
		})
		keysSvc := apiKeyVoiceMLClient(t, "https://voiceml.test", rt).Keys
		src := fakeAPIKeySource{keys: []twapi.ApiV2010Key{
			{FriendlyName: strp("One")},
			{FriendlyName: strp("Two")},
			{FriendlyName: strp("Two")},
		}}

		res, err := apiKeyMigrate(context.Background(), src, keysSvc, Options{})
		if err != nil {
			t.Fatalf("apiKeyMigrate: %v", err)
		}
		if res.Count(StatusSkipped) != 2 || res.Count(StatusCreated) != 1 || postCount != 1 {
			t.Fatalf("expected 2 skipped + 1 created and 1 POST, got %+v postCount=%d", res.Items, postCount)
		}
		created := res.Items[2]
		if created.ID != "Two (2)" || strings.Count(created.Detail, apiKeyCanaryC) != 1 || strings.Count(created.Detail, "SKNEWITER0000000000000000000001") != 1 {
			t.Errorf("created item did not surface decoded SID and secret once: %+v", created)
		}
		apiKeyAssertNoCanary(t, "page-1 and page-2 skipped items", res.Items[0].Detail+res.Items[1].Detail+logBuf.String(), apiKeyAllCanaries...)
	})

	t.Run("Iterate page-2 error aborts before any create", func(t *testing.T) {
		postCount := 0
		rt := apiKeyRoundTripFunc(func(req *http.Request) (*http.Response, error) {
			if req.Method == http.MethodPost {
				postCount++
			}
			if req.URL.Query().Get("PageToken") == "p2" {
				return apiKeyHTTPResponse(req, http.StatusInternalServerError, `{"code":20004,"message":"iterate page 2 failed","status":500}`), nil
			}
			return apiKeyHTTPResponse(req, http.StatusOK, `{
				"keys":[{"sid":"SKD1","friendly_name":"One"}],
				"next_page_uri":"https://voiceml.test`+keysPath+`?PageToken=p2",
				"page":0,"page_size":1
			}`), nil
		})
		keysSvc := apiKeyVoiceMLClient(t, "https://voiceml.test", rt).Keys
		src := fakeAPIKeySource{keys: []twapi.ApiV2010Key{{FriendlyName: strp("New")}}}

		res, err := apiKeyMigrate(context.Background(), src, keysSvc, Options{})
		if err == nil || !strings.Contains(err.Error(), "list VoiceML API keys") || !strings.Contains(err.Error(), "iterate page 2 failed") {
			t.Fatalf("expected wrapped page-2 Iterate error, got %v", err)
		}
		var apiErr *voiceml.APIError
		if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusInternalServerError {
			t.Errorf("expected wrapped *voiceml.APIError with status 500, got %v", err)
		}
		if len(res.Items) != 0 || postCount != 0 {
			t.Errorf("no create may happen on a page listing failure: items=%+v posts=%d", res.Items, postCount)
		}
	})
}

func TestAPIKeysMigrate_HTTPServerIntegration(t *testing.T) {
	logBuf := apiKeyCaptureLog(t)

	var mu sync.Mutex
	destKeys := []map[string]any{
		{"sid": "SKD000000000000000000000000001", "friendly_name": "existing"},
		{"sid": "SKD000000000000000000000000002", "friendly_name": "dup"},
	}
	mintedSecrets := []string{apiKeyCanaryA, apiKeyCanaryB, apiKeyCanaryC}
	var postedNames []string
	postCount := 0

	keysPath := "/2010-04-01/Accounts/" + apiKeyTestAccountSID + "/Keys.json"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path != keysPath {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"not found"}`))
			return
		}

		mu.Lock()
		defer mu.Unlock()

		switch r.Method {
		case http.MethodGet:
			idx := 0
			if pt := r.URL.Query().Get("PageToken"); pt != "" {
				n, err := strconv.Atoi(strings.TrimPrefix(pt, "p"))
				if err != nil {
					t.Errorf("bad PageToken %q: %v", pt, err)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				idx = n
			}
			page := map[string]any{
				"page":      idx,
				"page_size": 1,
				"keys":      []map[string]any{},
			}
			if idx < len(destKeys) {
				page["keys"] = []map[string]any{destKeys[idx]}
			}
			if idx+1 < len(destKeys) {
				page["next_page_uri"] = fmt.Sprintf("%s?PageToken=p%d", keysPath, idx+1)
			}
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(page)
		case http.MethodPost:
			if err := r.ParseForm(); err != nil {
				t.Errorf("ParseForm: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			name := r.Form.Get("FriendlyName")
			n := postCount
			if n >= len(mintedSecrets) {
				t.Errorf("unexpected extra POST #%d", n+1)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			postCount++
			sid := fmt.Sprintf("SKMINTED%025d", n+1)
			secret := mintedSecrets[n]
			postedNames = append(postedNames, name)
			destKeys = append(destKeys, map[string]any{"sid": sid, "friendly_name": name})
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"sid":           sid,
				"friendly_name": name,
				"secret":        secret,
			})
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	defer srv.Close()

	twRT := apiKeyRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		switch req.URL.Query().Get("PageToken") {
		case "":
			return apiKeyHTTPResponse(req, http.StatusOK, `{
				"keys":[
					{"sid":"SKTW1","friendly_name":"existing"},
					{"sid":"SKTW2","friendly_name":"dup"},
					{"sid":"SKTW3","friendly_name":"fresh-a"}
				],
				"next_page_uri":"`+keysPath+`?PageToken=tw-p2",
				"page":0,"page_size":3
			}`), nil
		case "tw-p2":
			return apiKeyHTTPResponse(req, http.StatusOK, `{
				"keys":[
					{"sid":"SKTW4","friendly_name":"dup"},
					{"sid":"SKTW5","friendly_name":"fresh-b"},
					{"sid":"SKTW6","friendly_name":"  "}
				],
				"page":1,"page_size":3
			}`), nil
		default:
			return nil, fmt.Errorf("unexpected Twilio PageToken %q", req.URL.Query().Get("PageToken"))
		}
	})

	clients := &Clients{
		Twilio:  apiKeyTwilioAPI(twRT),
		VoiceML: apiKeyVoiceMLClient(t, srv.URL, nil),
	}
	ctx := context.Background()

	// 1. Dry-run through the real adapter mints nothing.
	dryRes, err := APIKeys{}.Migrate(ctx, clients, Options{DryRun: true})
	if err != nil {
		t.Fatalf("dry-run Migrate: %v", err)
	}
	if dryRes.Count(StatusSkipped) != 3 || dryRes.Count(StatusPlanned) != 3 || dryRes.Count(StatusCreated) != 0 {
		t.Fatalf("unexpected dry-run result: %+v", dryRes.Items)
	}
	mu.Lock()
	if postCount != 0 || len(destKeys) != 2 {
		t.Fatalf("dry-run minted keys over HTTP: postCount=%d destKeys=%d", postCount, len(destKeys))
	}
	mu.Unlock()
	apiKeyAssertNoCanary(t, "dry-run output and logs", apiKeyAllText(dryRes)+logBuf.String(), apiKeyAllCanaries...)

	// 2. Live run through the real adapter mints only the excess keys.
	liveRes, err := APIKeys{}.Migrate(ctx, clients, Options{})
	if err != nil {
		t.Fatalf("live Migrate: %v", err)
	}
	if liveRes.Count(StatusSkipped) != 3 || liveRes.Count(StatusCreated) != 3 || liveRes.HasFailures() {
		t.Fatalf("unexpected live result: %+v", liveRes.Items)
	}

	mu.Lock()
	gotPosted := append([]string(nil), postedNames...)
	gotPostCount := postCount
	mu.Unlock()

	wantPosted := []string{"fresh-a", "dup", "fresh-b"}
	if gotPostCount != 3 || len(gotPosted) != len(wantPosted) {
		t.Fatalf("postedNames = %v, want %v", gotPosted, wantPosted)
	}
	for i := range wantPosted {
		if gotPosted[i] != wantPosted[i] {
			t.Errorf("posted[%d] = %q, want %q", i, gotPosted[i], wantPosted[i])
		}
	}

	allLive := apiKeyAllText(liveRes)
	for n, secret := range mintedSecrets {
		sid := fmt.Sprintf("SKMINTED%025d", n+1)
		if strings.Count(allLive, secret) != 1 || strings.Count(allLive, sid) != 1 {
			t.Errorf("minted pair %d must each appear once across result: %q", n, allLive)
		}
	}
	for _, it := range liveRes.Items {
		if it.Status == StatusCreated {
			if !strings.Contains(it.Detail, "SID: SKMINTED") || !strings.Contains(it.Detail, "NEW secret (save now, shown once): ") {
				t.Errorf("created Detail not self-explanatory: %q", it.Detail)
			}
		} else {
			apiKeyAssertNoCanary(t, "skipped item", it.ID+it.Detail, apiKeyAllCanaries...)
		}
	}
	apiKeyAssertNoCanary(t, "logs after live run", logBuf.String(), apiKeyAllCanaries...)

	// 3. Second live run skips everything and mints nothing new.
	res3, err := APIKeys{}.Migrate(ctx, clients, Options{})
	if err != nil {
		t.Fatalf("second live Migrate: %v", err)
	}
	if res3.Count(StatusSkipped) != 6 || res3.Count(StatusCreated) != 0 {
		t.Fatalf("second live run must skip all 6 items: %+v", res3.Items)
	}
	mu.Lock()
	gotPostCount = postCount
	mu.Unlock()
	if gotPostCount != 3 {
		t.Errorf("second live run created keys: POST count = %d, want 3", gotPostCount)
	}
	for _, it := range res3.Items {
		apiKeyAssertNoCanary(t, "second run item", it.ID+it.Detail, apiKeyAllCanaries...)
	}
	apiKeyAssertNoCanary(t, "logs after second run", logBuf.String(), apiKeyAllCanaries...)
}

func TestAPIKeysMigrate_RealClientListErrors(t *testing.T) {
	keysPath := "/2010-04-01/Accounts/" + apiKeyTestAccountSID + "/Keys.json"

	t.Run("Twilio non-2xx aborts before touching VoiceML", func(t *testing.T) {
		twRT := apiKeyRoundTripFunc(func(req *http.Request) (*http.Response, error) {
			return apiKeyHTTPResponse(req, http.StatusInternalServerError,
				`{"code":20003,"message":"twilio list exploded","more_info":"https://www.twilio.com/docs/errors/20003","status":500}`), nil
		})
		var vmHits int
		var mu sync.Mutex
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			mu.Lock()
			vmHits++
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{}`))
		}))
		defer srv.Close()

		clients := &Clients{Twilio: apiKeyTwilioAPI(twRT), VoiceML: apiKeyVoiceMLClient(t, srv.URL, nil)}
		res, err := APIKeys{}.Migrate(context.Background(), clients, Options{})
		if err == nil || !strings.Contains(err.Error(), "list Twilio API keys") {
			t.Fatalf("expected wrapped Twilio list error, got %v", err)
		}
		mu.Lock()
		hits := vmHits
		mu.Unlock()
		if hits != 0 || res.Resource != "api-keys" || len(res.Items) != 0 {
			t.Errorf("VoiceML must not be called on source list failure: hits=%d res=%+v", hits, res)
		}
	})

	t.Run("Twilio transport failure is wrapped", func(t *testing.T) {
		twRT := apiKeyRoundTripFunc(func(*http.Request) (*http.Response, error) {
			return nil, errors.New("in-process transport failure")
		})
		clients := &Clients{
			Twilio:  apiKeyTwilioAPI(twRT),
			VoiceML: apiKeyVoiceMLClient(t, "http://127.0.0.1:1", nil),
		}
		_, err := APIKeys{}.Migrate(context.Background(), clients, Options{})
		if err == nil || !strings.Contains(err.Error(), "list Twilio API keys") || !strings.Contains(err.Error(), "in-process transport failure") {
			t.Fatalf("expected wrapped Twilio transport error, got %v", err)
		}
	})

	t.Run("VoiceML 500 on list aborts before any create", func(t *testing.T) {
		twRT := apiKeyRoundTripFunc(func(req *http.Request) (*http.Response, error) {
			if req.URL.Path != keysPath {
				return nil, fmt.Errorf("unexpected Twilio path %s", req.URL.Path)
			}
			return apiKeyHTTPResponse(req, http.StatusOK, `{"keys":[{"sid":"SKTW1","friendly_name":"brand-new"}]}`), nil
		})
		var postHits int
		var mu sync.Mutex
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			if r.Method == http.MethodPost {
				postHits++
			}
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"code":20004,"message":"voiceml keys list exploded","status":500}`))
		}))
		defer srv.Close()

		clients := &Clients{Twilio: apiKeyTwilioAPI(twRT), VoiceML: apiKeyVoiceMLClient(t, srv.URL, nil)}
		logBuf := apiKeyCaptureLog(t)
		res, err := APIKeys{}.Migrate(context.Background(), clients, Options{})
		if err == nil || !strings.Contains(err.Error(), "list VoiceML API keys") || !strings.Contains(err.Error(), "voiceml keys list exploded") {
			t.Fatalf("expected wrapped VoiceML list error, got %v", err)
		}
		var apiErr *voiceml.APIError
		if !errors.As(err, &apiErr) {
			t.Errorf("expected error chain to contain *voiceml.APIError, got %v", err)
		}
		mu.Lock()
		posts := postHits
		mu.Unlock()
		if posts != 0 || len(res.Items) != 0 {
			t.Errorf("no create may happen when destination list fails: posts=%d items=%+v", posts, res.Items)
		}
		apiKeyAssertNoCanary(t, "error and logs", err.Error()+logBuf.String(), apiKeyAllCanaries...)
	})
}

// A create without an answer may have left a key behind whose secret is lost.
func TestMigrateAPIKeys_CreateErrors(t *testing.T) {
	const hint = "delete it there before running again"
	src := fakeAPIKeySource{keys: []twapi.ApiV2010Key{{FriendlyName: strp("build")}}}

	lost := errors.New("connection reset")
	refused := &voiceml.APIError{StatusCode: http.StatusBadRequest, Code: 20001, Message: "bad name"}
	for _, tc := range []struct {
		name     string
		err      error
		wantHint bool
	}{
		{"no answer", lost, true},
		{"refused by the API", refused, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res, err := apiKeyMigrate(context.Background(), src, &fakeAPIKeyDest{createErrs: []error{tc.err}}, Options{})
			if err != nil || len(res.Items) != 1 {
				t.Fatalf("res=%+v err=%v", res, err)
			}
			item := res.Items[0]
			if item.Status != StatusFailed || !strings.HasPrefix(item.Detail, tc.err.Error()) || strings.Contains(item.Detail, hint) != tc.wantHint {
				t.Errorf("item=%+v, want failed with %q, hint %v", item, tc.err, tc.wantHint)
			}
		})
	}
}

func TestMigrateAPIKeys_InterruptedBeforeCreate(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	dst := &fakeAPIKeyDest{}
	res, err := apiKeyMigrate(ctx, fakeAPIKeySource{keys: []twapi.ApiV2010Key{{FriendlyName: strp("build")}}}, dst, Options{})
	if err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if len(dst.created) != 0 {
		t.Errorf("created after the interrupt: %+v", dst.created)
	}
	if want := (ItemResult{"build", StatusFailed, context.Canceled.Error()}); len(res.Items) != 1 || res.Items[0] != want {
		t.Errorf("items=%+v want %+v", res.Items, want)
	}
}
