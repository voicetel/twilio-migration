package migrate

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"

	twclient "github.com/twilio/twilio-go/client"
)

// Local source shapes for Twilio's Assistants v1 API. Only the fields the
// assistants migrator reads are decoded; paths, query parameters and JSON
// keys follow the twilio-go v1.30.9 generated client.
type assistant struct {
	ID                string         `json:"id"`
	Name              string         `json:"name"`
	Owner             string         `json:"owner"`
	Model             string         `json:"model"`
	PersonalityPrompt string         `json:"personality_prompt"`
	CustomerAi        map[string]any `json:"customer_ai"`
}

type assistantTool struct {
	Name        string         `json:"name"`
	Type        string         `json:"type"`
	Enabled     bool           `json:"enabled"`
	Description string         `json:"description"`
	Meta        map[string]any `json:"meta"`
}

type assistantKnowledge struct {
	Name                   string         `json:"name"`
	Type                   string         `json:"type"`
	Description            string         `json:"description"`
	EmbeddingModel         string         `json:"embedding_model"`
	KnowledgeSourceDetails map[string]any `json:"knowledge_source_details"`
}

type assistantsPageMeta struct {
	NextPageURL *string `json:"next_page_url,omitempty"`
}

type assistantsPage struct {
	Assistants []assistant          `json:"assistants,omitempty"`
	Tools      []assistantTool      `json:"tools,omitempty"`
	Knowledge  []assistantKnowledge `json:"knowledge,omitempty"`
	Meta       assistantsPageMeta   `json:"meta,omitempty"`
}

const (
	assistantsBaseURL     = "https://assistants.twilio.com"
	assistantsPageSize    = "50" // v1.30.9 client.ReadLimits default for an unbounded list.
	assistantsContentType = "application/x-www-form-urlencoded"
)

// errAssistantsNotServed reports that assistants.twilio.com answered with a
// redirect. Since Twilio withdrew the product, the host sends every request to
// its website instead of to an API.
var errAssistantsNotServed = errors.New("the Twilio Assistants API is not served any more")

// assistantsReader reads the Twilio Assistants v1 API directly over the
// Twilio HTTP client. twilio-go v1.31.0 removed its generated Assistants
// package, so this small reader keeps the migrator working across the
// twilio-go upgrade.
type assistantsReader struct {
	handler *twclient.RequestHandler
}

func newAssistantsReader(handler *twclient.RequestHandler) *assistantsReader {
	return &assistantsReader{handler: handler}
}

func fetchAssistantsPage(handler *twclient.RequestHandler, pageURL string, query url.Values) (assistantsPage, error) {
	var page assistantsPage
	headers := map[string]interface{}{"Content-Type": assistantsContentType}
	resp, err := handler.Get(pageURL, query, headers, "")
	if err != nil {
		return page, err
	}
	defer func() { _ = resp.Body.Close() }()
	// The Twilio client returns a redirect as it is instead of following it.
	if resp.StatusCode >= http.StatusMultipleChoices {
		return page, fmt.Errorf("%w (HTTP %d)", errAssistantsNotServed, resp.StatusCode)
	}
	if err := json.NewDecoder(resp.Body).Decode(&page); err != nil {
		return page, err
	}
	return page, nil
}

// listPages reads every page of a v1.30.9 Assistants list endpoint. The
// initial request carries the default PageSize; subsequent requests follow
// meta.next_page_url verbatim.
func (r *assistantsReader) listPages(path string, visit func(assistantsPage)) error {
	pageURL := assistantsBaseURL + path
	query := url.Values{"PageSize": []string{assistantsPageSize}}
	for {
		page, err := fetchAssistantsPage(r.handler, pageURL, query)
		if err != nil {
			return err
		}
		visit(page)
		if page.Meta.NextPageURL == nil || *page.Meta.NextPageURL == "" {
			return nil
		}
		pageURL = *page.Meta.NextPageURL
		query = nil
	}
}

func (r *assistantsReader) ListAssistants() ([]assistant, error) {
	var out []assistant
	err := r.listPages("/v1/Assistants", func(p assistantsPage) {
		out = append(out, p.Assistants...)
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (r *assistantsReader) ListTools() ([]assistantTool, error) {
	var out []assistantTool
	err := r.listPages("/v1/Tools", func(p assistantsPage) {
		out = append(out, p.Tools...)
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (r *assistantsReader) ListKnowledge() ([]assistantKnowledge, error) {
	var out []assistantKnowledge
	err := r.listPages("/v1/Knowledge", func(p assistantsPage) {
		out = append(out, p.Knowledge...)
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (r *assistantsReader) ListToolsByAssistant(assistantID string) ([]assistantTool, error) {
	var out []assistantTool
	err := r.listPages("/v1/Assistants/"+assistantID+"/Tools", func(p assistantsPage) {
		out = append(out, p.Tools...)
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (r *assistantsReader) ListKnowledgeByAssistant(assistantID string) ([]assistantKnowledge, error) {
	var out []assistantKnowledge
	err := r.listPages("/v1/Assistants/"+assistantID+"/Knowledge", func(p assistantsPage) {
		out = append(out, p.Knowledge...)
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}
