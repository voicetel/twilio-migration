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

	twapi "github.com/twilio/twilio-go/rest/api/v2010"
	voiceml "github.com/voicetel/voiceml-go-sdk"
)

type fakeQueueSource struct {
	queues []twapi.ApiV2010Queue
	err    error
}

func (f fakeQueueSource) ListQueue(*twapi.ListQueueParams) ([]twapi.ApiV2010Queue, error) {
	return f.queues, f.err
}

type fakeQueueDest struct {
	existing  []voiceml.Queue
	listErr   error
	createErr error
	created   []voiceml.CreateQueueParams
}

func (f *fakeQueueDest) List(context.Context, voiceml.ListPageParams) (*voiceml.QueueList, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	return &voiceml.QueueList{Queues: f.existing}, nil
}

func (f *fakeQueueDest) Create(_ context.Context, p voiceml.CreateQueueParams) (*voiceml.Queue, error) {
	if f.createErr != nil {
		return nil, f.createErr
	}
	f.created = append(f.created, p)
	return &voiceml.Queue{FriendlyName: strp(p.FriendlyName)}, nil
}

func newQueuesTestService(t *testing.T, handler http.Handler) (*voiceml.QueuesService, func()) {
	t.Helper()
	srv := httptest.NewServer(handler)
	zero := 0
	client, err := voiceml.NewClient(voiceml.ClientOptions{
		AccountSid: "AC00000000000000000000000000abcd",
		AuthToken:  "voicemltoken000000000000000000",
		BaseURL:    srv.URL,
		MaxRetries: &zero,
	})
	if err != nil {
		srv.Close()
		t.Fatalf("voiceml.NewClient: %v", err)
	}
	return client.Queues, srv.Close
}

func TestMigrateQueues(t *testing.T) {
	src := fakeQueueSource{queues: []twapi.ApiV2010Queue{
		{FriendlyName: strp("Support"), MaxSize: 50},
		{FriendlyName: strp("Sales")}, // exists → skip
		{FriendlyName: nil},           // no name → fail
	}}
	dst := &fakeQueueDest{existing: []voiceml.Queue{{FriendlyName: strp("Sales")}}}

	res, err := migrateQueues(context.Background(), src, dst, Options{})
	if err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if res.Resource != "queues" || res.Count(StatusCreated) != 1 || res.Count(StatusSkipped) != 1 || res.Count(StatusFailed) != 1 {
		t.Errorf("counts: %+v", res)
	}
	if len(dst.created) != 1 || dst.created[0].MaxSize == nil || *dst.created[0].MaxSize != 50 {
		t.Errorf("max size not mapped: %+v", dst.created)
	}
}

func TestMigrateQueues_SharedFriendlyNames(t *testing.T) {
	for _, tc := range []struct {
		name     string
		existing []voiceml.Queue
		dryRun   bool
	}{
		{name: "live run fails both without creating"},
		{name: "dry run fails both instead of planning", dryRun: true},
		{name: "rerun fails both even when one is already on VoiceML", existing: []voiceml.Queue{{FriendlyName: strp("Twin")}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := fakeQueueSource{queues: []twapi.ApiV2010Queue{
				{FriendlyName: strp("Twin"), MaxSize: 10},
				{FriendlyName: strp("Twin"), MaxSize: 20},
			}}
			dst := &fakeQueueDest{existing: tc.existing}

			res, err := migrateQueues(context.Background(), src, dst, Options{DryRun: tc.dryRun})
			if err != nil {
				t.Fatalf("migrate: %v", err)
			}
			if len(res.Items) != 2 || res.Count(StatusFailed) != 2 || res.Count(StatusSkipped) != 0 || res.Count(StatusPlanned) != 0 {
				t.Fatalf("expected both duplicates to fail, got %+v", res.Items)
			}
			for i, item := range res.Items {
				if item.ID != "Twin" || item.Status != StatusFailed || item.Detail != sharedNameDetail {
					t.Errorf("item[%d] = %+v, want failed Twin with shared-name detail", i, item)
				}
			}
			if len(dst.created) != 0 {
				t.Errorf("duplicate-named queues must never be created: %+v", dst.created)
			}
		})
	}
}

func TestMigrateQueues_UniqueNamesUnaffectedBySharedCheck(t *testing.T) {
	src := fakeQueueSource{queues: []twapi.ApiV2010Queue{
		{FriendlyName: strp("New"), MaxSize: 25},
		{FriendlyName: strp("Existing")},
	}}
	dst := &fakeQueueDest{existing: []voiceml.Queue{{FriendlyName: strp("Existing")}}}

	res, err := migrateQueues(context.Background(), src, dst, Options{})
	if err != nil {
		t.Fatalf("live migrate: %v", err)
	}
	if res.Count(StatusCreated) != 1 || res.Count(StatusSkipped) != 1 || res.HasFailures() || len(dst.created) != 1 {
		t.Errorf("live unique names: %+v created=%+v", res.Items, dst.created)
	}

	dryDst := &fakeQueueDest{existing: []voiceml.Queue{{FriendlyName: strp("Existing")}}}
	dryRes, err := migrateQueues(context.Background(), src, dryDst, Options{DryRun: true})
	if err != nil {
		t.Fatalf("dry migrate: %v", err)
	}
	if dryRes.Count(StatusPlanned) != 1 || dryRes.Count(StatusSkipped) != 1 || dryRes.HasFailures() || len(dryDst.created) != 0 {
		t.Errorf("dry unique names: %+v created=%+v", dryRes.Items, dryDst.created)
	}
}

func TestMigrateQueues_MaxSizeDefaultOmitted(t *testing.T) {
	src := fakeQueueSource{queues: []twapi.ApiV2010Queue{
		{FriendlyName: strp("DefaultMax"), MaxSize: 0},
	}}
	dst := &fakeQueueDest{}

	res, err := migrateQueues(context.Background(), src, dst, Options{})
	if err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if res.Count(StatusCreated) != 1 || len(dst.created) != 1 {
		t.Fatalf("expected 1 created queue, got %+v", res)
	}
	if dst.created[0].FriendlyName != "DefaultMax" || dst.created[0].MaxSize != nil {
		t.Errorf("expected MaxSize omitted when 0 so server defaults to 1000, got %+v", dst.created[0])
	}
}

func TestMigrateQueuesDryRunAndErrors(t *testing.T) {
	src := fakeQueueSource{queues: []twapi.ApiV2010Queue{{FriendlyName: strp("Q")}}}
	dst := &fakeQueueDest{}
	res, err := migrateQueues(context.Background(), src, dst, Options{DryRun: true})
	if err != nil || res.Count(StatusPlanned) != 1 {
		t.Fatalf("dry run: err=%v res=%+v", err, res)
	}
	if len(dst.created) != 0 {
		t.Errorf("dry run must not create queues: %+v", dst.created)
	}

	res, _ = migrateQueues(context.Background(), src, &fakeQueueDest{createErr: errors.New("x")}, Options{})
	if res.Count(StatusFailed) != 1 || res.Items[0].Detail != "x" {
		t.Errorf("create error: %+v", res)
	}

	srcErr := errors.New("source down")
	if _, err := migrateQueues(context.Background(), fakeQueueSource{err: srcErr}, &fakeQueueDest{}, Options{}); !errors.Is(err, srcErr) || !strings.Contains(err.Error(), "list Twilio queues") {
		t.Errorf("want wrapped Twilio source error, got %v", err)
	}
	listErr := errors.New("dest down")
	if _, err := migrateQueues(context.Background(), src, &fakeQueueDest{listErr: listErr}, Options{}); !errors.Is(err, listErr) || !strings.Contains(err.Error(), "list VoiceML queues") {
		t.Errorf("want wrapped VoiceML list error, got %v", err)
	}
}

func TestMigrateQueues_IterateSkipsQueueOnPageTwo(t *testing.T) {
	const path = "/2010-04-01/Accounts/AC00000000000000000000000000abcd/Queues.json"
	var postCount atomic.Int32
	queues, cleanup := newQueuesTestService(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == path && r.URL.Query().Get("PageToken") == "":
			_, _ = fmt.Fprintf(w, `{"queues":[{"sid":"QU1","friendly_name":"PageOne"}],"next_page_uri":%q,"page":0,"page_size":1}`, path+"?PageToken=p2")
		case r.Method == http.MethodGet && r.URL.Path == path && r.URL.Query().Get("PageToken") == "p2":
			_, _ = w.Write([]byte(`{"queues":[{"sid":"QU2","friendly_name":"PageTwo"},{"sid":"QU3","friendly_name":"MaxDefault"}],"page":1,"page_size":2}`))
		case r.Method == http.MethodPost && r.URL.Path == path:
			postCount.Add(1)
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"sid":"QU4","friendly_name":"PageThree","max_size":250}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = fmt.Fprintf(w, `{"code":20404,"message":"unexpected %s %s","status":404}`, r.Method, r.URL.String())
		}
	}))
	defer cleanup()

	src := fakeQueueSource{queues: []twapi.ApiV2010Queue{
		{FriendlyName: strp("PageOne"), MaxSize: 100},
		{FriendlyName: strp("PageTwo"), MaxSize: 100},   // on destination page 2 -> skip
		{FriendlyName: strp("MaxDefault"), MaxSize: 0},  // on destination page 2 -> skip
		{FriendlyName: strp("PageThree"), MaxSize: 250}, // new -> create
	}}

	res, err := migrateQueues(context.Background(), src, queues, Options{})
	if err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if res.Count(StatusSkipped) != 3 || res.Count(StatusCreated) != 1 || res.HasFailures() {
		t.Errorf("unexpected result: %+v", res.Items)
	}
	if postCount.Load() != 1 {
		t.Errorf("POST count=%d want 1", postCount.Load())
	}
}

func TestMigrateQueues_IterateErrors(t *testing.T) {
	t.Run("page one error", func(t *testing.T) {
		queues, cleanup := newQueuesTestService(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"code":20004,"message":"boom","status":500}`))
		}))
		defer cleanup()

		_, err := allQueues(context.Background(), queues, voiceml.ListPageParams{})
		if err == nil {
			t.Fatal("expected error from Iterate page 1")
		}
	})

	t.Run("page two error wrapped by migrateQueues", func(t *testing.T) {
		const path = "/2010-04-01/Accounts/AC00000000000000000000000000abcd/Queues.json"
		queues, cleanup := newQueuesTestService(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if r.URL.Query().Get("PageToken") == "p2" {
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte(`{"code":20004,"message":"page two boom","status":500}`))
				return
			}
			_, _ = fmt.Fprintf(w, `{"queues":[{"sid":"QU1","friendly_name":"PageOne"}],"next_page_uri":%q,"page":0,"page_size":1}`, path+"?PageToken=p2")
		}))
		defer cleanup()

		_, err := migrateQueues(context.Background(), fakeQueueSource{}, queues, Options{})
		if err == nil || !strings.Contains(err.Error(), "list VoiceML queues") || !strings.Contains(err.Error(), "page two boom") {
			t.Fatalf("expected wrapped page-2 error, got %v", err)
		}
	})

	t.Run("foreign next page link refused", func(t *testing.T) {
		queues, cleanup := newQueuesTestService(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"queues":[{"sid":"QU1","friendly_name":"One"}],"next_page_uri":"https://evil.example.com/Queues.json?PageToken=x"}`))
		}))
		defer cleanup()

		_, err := allQueues(context.Background(), queues, voiceml.ListPageParams{})
		if err == nil {
			t.Fatal("expected error for foreign next_page_uri")
		}
	})
}

func TestQueuesMigrateAdapter(t *testing.T) {
	clients, cleanup := newWiringTestClients(t)
	defer cleanup()
	for _, opts := range []Options{{}, {DryRun: true}} {
		res, err := (Queues{}).Migrate(context.Background(), clients, opts)
		if err != nil || len(res.Items) != 0 || res.Resource != "queues" {
			t.Errorf("adapter (opts=%+v): res=%+v err=%v", opts, res, err)
		}
	}
}

func TestQueuesName(t *testing.T) {
	if (Queues{}).Name() != "queues" {
		t.Errorf("name=%q", (Queues{}).Name())
	}
}
