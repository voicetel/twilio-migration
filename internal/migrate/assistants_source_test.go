package migrate

import (
	"errors"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"

	twclient "github.com/twilio/twilio-go/client"
)

// assistantsTestTransport answers Twilio HTTP requests from a scripted map
// keyed by "METHOD path?query" (query omitted when empty) and records each
// request it receives.
type assistantsTestTransport struct {
	responses map[string]func() (*http.Response, error)
	requests  []string
}

func (t *assistantsTestTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	key := req.Method + " " + req.URL.Path
	if req.URL.RawQuery != "" {
		key += "?" + req.URL.RawQuery
	}
	t.requests = append(t.requests, key)
	if fn, ok := t.responses[key]; ok {
		return fn()
	}
	return nil, errors.New("unexpected request: " + key)
}

func assistantsJSON(body string) func() (*http.Response, error) {
	return func() (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Status:     "200 OK",
			Proto:      "HTTP/1.1",
			ProtoMajor: 1,
			ProtoMinor: 1,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(body)),
			Request:    &http.Request{},
		}, nil
	}
}

func assistantsHTTPError(status int) func() (*http.Response, error) {
	return func() (*http.Response, error) {
		return &http.Response{
			StatusCode: status,
			Status:     http.StatusText(status),
			Proto:      "HTTP/1.1",
			ProtoMajor: 1,
			ProtoMinor: 1,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(`{"code":20500,"message":"server error","status":500}`)),
		}, nil
	}
}

func newAssistantsTestReader(responses map[string]func() (*http.Response, error)) (*assistantsReader, *assistantsTestTransport) {
	transport := &assistantsTestTransport{responses: responses}
	client := &twclient.Client{
		Credentials: twclient.NewCredentials("AC00000000000000000000000000abcd", "testtoken"),
		HTTPClient:  &http.Client{Transport: transport},
	}
	return newAssistantsReader(twclient.NewRequestHandler(client)), transport
}

func TestAssistantsReader_AllListsAndPagination(t *testing.T) {
	secondAssistantPage := "https://assistants.twilio.com/v1/Assistants?PageToken=p2"
	secondToolPage := "https://assistants.twilio.com/v1/Tools?PageToken=p2"
	reader, transport := newAssistantsTestReader(map[string]func() (*http.Response, error){
		"GET /v1/Assistants?PageSize=50": assistantsJSON(`{
			"assistants": [
				{"id":"AA1","name":"Support Bot","owner":"Acme","model":"gpt-4o","personality_prompt":"Be helpful.","customer_ai":{"perception_engine_enabled":true}}
			],
			"meta": {"next_page_url": "` + secondAssistantPage + `"}
		}`),
		"GET /v1/Assistants?PageToken=p2": assistantsJSON(`{
			"assistants": [{"id":"AA2","name":"Second Bot"}],
			"meta": {"next_page_url": ""}
		}`),
		"GET /v1/Tools?PageSize=50": assistantsJSON(`{
			"tools": [{"name":"lookup","type":"WEBHOOK","enabled":true,"description":"looks stuff up","meta":{"method":"GET"}}],
			"meta": {"next_page_url": "` + secondToolPage + `"}
		}`),
		"GET /v1/Tools?PageToken=p2": assistantsJSON(`{
			"tools": [{"name":"lookup2"}]
		}`),
		"GET /v1/Knowledge?PageSize=50": assistantsJSON(`{
			"knowledge": [{"name":"faq","type":"Text","description":"FAQ doc","embedding_model":"text-embedding-3","knowledge_source_details":{"text":"hello"}}]
		}`),
		"GET /v1/Assistants/AA1/Tools?PageSize=50": assistantsJSON(`{
			"tools": [{"name":"lookup"}]
		}`),
		"GET /v1/Assistants/AA1/Knowledge?PageSize=50": assistantsJSON(`{
			"knowledge": [{"name":"faq"}]
		}`),
	})

	assistants, err := reader.ListAssistants()
	if err != nil {
		t.Fatalf("ListAssistants: %v", err)
	}
	wantAssistants := []assistant{
		{
			ID:                "AA1",
			Name:              "Support Bot",
			Owner:             "Acme",
			Model:             "gpt-4o",
			PersonalityPrompt: "Be helpful.",
			CustomerAi:        map[string]any{"perception_engine_enabled": true},
		},
		{ID: "AA2", Name: "Second Bot"},
	}
	if !reflect.DeepEqual(assistants, wantAssistants) {
		t.Errorf("assistants=%+v want %+v", assistants, wantAssistants)
	}

	tools, err := reader.ListTools()
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	wantTools := []assistantTool{
		{Name: "lookup", Type: "WEBHOOK", Enabled: true, Description: "looks stuff up", Meta: map[string]any{"method": "GET"}},
		{Name: "lookup2"},
	}
	if !reflect.DeepEqual(tools, wantTools) {
		t.Errorf("tools=%+v want %+v", tools, wantTools)
	}

	knowledge, err := reader.ListKnowledge()
	if err != nil {
		t.Fatalf("ListKnowledge: %v", err)
	}
	wantKnowledge := []assistantKnowledge{
		{Name: "faq", Type: "Text", Description: "FAQ doc", EmbeddingModel: "text-embedding-3", KnowledgeSourceDetails: map[string]any{"text": "hello"}},
	}
	if !reflect.DeepEqual(knowledge, wantKnowledge) {
		t.Errorf("knowledge=%+v want %+v", knowledge, wantKnowledge)
	}

	asstTools, err := reader.ListToolsByAssistant("AA1")
	if err != nil {
		t.Fatalf("ListToolsByAssistant: %v", err)
	}
	if !reflect.DeepEqual(asstTools, []assistantTool{{Name: "lookup"}}) {
		t.Errorf("assistant tools=%+v", asstTools)
	}

	asstKnowledge, err := reader.ListKnowledgeByAssistant("AA1")
	if err != nil {
		t.Fatalf("ListKnowledgeByAssistant: %v", err)
	}
	if !reflect.DeepEqual(asstKnowledge, []assistantKnowledge{{Name: "faq"}}) {
		t.Errorf("assistant knowledge=%+v", asstKnowledge)
	}

	wantRequests := []string{
		"GET /v1/Assistants?PageSize=50",
		"GET /v1/Assistants?PageToken=p2",
		"GET /v1/Tools?PageSize=50",
		"GET /v1/Tools?PageToken=p2",
		"GET /v1/Knowledge?PageSize=50",
		"GET /v1/Assistants/AA1/Tools?PageSize=50",
		"GET /v1/Assistants/AA1/Knowledge?PageSize=50",
	}
	if !reflect.DeepEqual(transport.requests, wantRequests) {
		t.Errorf("requests=%v want %v", transport.requests, wantRequests)
	}
}

func TestAssistantsReader_ErrorAnswers(t *testing.T) {
	t.Run("HTTP errors on every list", func(t *testing.T) {
		cases := []struct {
			name   string
			call   func(*assistantsReader) error
			key    string
			status int
		}{
			{"assistants", func(r *assistantsReader) error { _, err := r.ListAssistants(); return err }, "GET /v1/Assistants?PageSize=50", http.StatusInternalServerError},
			{"tools", func(r *assistantsReader) error { _, err := r.ListTools(); return err }, "GET /v1/Tools?PageSize=50", http.StatusBadGateway},
			{"knowledge", func(r *assistantsReader) error { _, err := r.ListKnowledge(); return err }, "GET /v1/Knowledge?PageSize=50", http.StatusUnauthorized},
			{"tools by assistant", func(r *assistantsReader) error { _, err := r.ListToolsByAssistant("AA1"); return err }, "GET /v1/Assistants/AA1/Tools?PageSize=50", http.StatusForbidden},
			{"knowledge by assistant", func(r *assistantsReader) error { _, err := r.ListKnowledgeByAssistant("AA1"); return err }, "GET /v1/Assistants/AA1/Knowledge?PageSize=50", http.StatusServiceUnavailable},
		}
		for _, c := range cases {
			t.Run(c.name, func(t *testing.T) {
				reader, _ := newAssistantsTestReader(map[string]func() (*http.Response, error){
					c.key: assistantsHTTPError(c.status),
				})
				if err := c.call(reader); err == nil {
					t.Errorf("%s: expected error", c.name)
				}
			})
		}
	})

	t.Run("transport failure", func(t *testing.T) {
		transport := &assistantsTestTransport{responses: map[string]func() (*http.Response, error){}}
		// A response that is not scripted makes the transport return an error.
		client := &twclient.Client{
			Credentials: twclient.NewCredentials("AC00000000000000000000000000abcd", "testtoken"),
			HTTPClient:  &http.Client{Transport: transport},
		}
		reader := newAssistantsReader(twclient.NewRequestHandler(client))
		if _, err := reader.ListAssistants(); err == nil {
			t.Error("expected transport error")
		}
	})

	t.Run("malformed JSON", func(t *testing.T) {
		reader, _ := newAssistantsTestReader(map[string]func() (*http.Response, error){
			"GET /v1/Tools?PageSize=50": assistantsJSON(`not-json`),
		})
		if _, err := reader.ListTools(); err == nil {
			t.Error("expected decode error")
		}
	})

	t.Run("later page fails", func(t *testing.T) {
		reader, _ := newAssistantsTestReader(map[string]func() (*http.Response, error){
			"GET /v1/Knowledge?PageSize=50": assistantsJSON(`{
				"knowledge": [{"name":"faq"}],
				"meta": {"next_page_url": "https://assistants.twilio.com/v1/Knowledge?PageToken=p2"}
			}`),
			"GET /v1/Knowledge?PageToken=p2": assistantsHTTPError(http.StatusInternalServerError),
		})
		if _, err := reader.ListKnowledge(); err == nil {
			t.Error("expected second-page error")
		}
	})
}
