package migrate

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"

	voiceml "github.com/voicetel/voiceml-go-sdk"
)

// jsonPager serves the page a next link leads to from its JSON. An unscripted
// link is an error, so a test cannot lose a page silently.
type jsonPager map[string]string

func (p jsonPager) NextPage(_ context.Context, current voiceml.PageLinks, next any) (bool, error) {
	link := voiceml.StringValue(current.(voiceml.VoiceV1Meta).NextPageURL)
	if link == "" {
		return false, nil
	}
	body, ok := p[link]
	if !ok {
		return false, errors.New("no page at " + link)
	}
	return true, json.Unmarshal([]byte(body), next)
}

// nextMeta is the meta of a page followed by the page at link.
func nextMeta(link string) voiceml.VoiceV1Meta { return voiceml.VoiceV1Meta{NextPageURL: &link} }

func TestAllPages(t *testing.T) {
	names := func(l *voiceml.AssistantsV1ToolList) ([]string, voiceml.PageLinks) {
		var out []string
		for _, tool := range l.Tools {
			out = append(out, deref(tool.Name))
		}
		return out, l.Meta
	}
	first := &voiceml.AssistantsV1ToolList{Tools: []voiceml.AssistantsV1Tool{{Name: strp("a")}}, Meta: nextMeta("p2")}

	got, err := allPages(context.Background(), jsonPager{
		"p2": `{"tools":[{"name":"b"}],"meta":{"next_page_url":"p3"}}`,
		"p3": `{"tools":[{"name":"c"}]}`,
	}, first, names)
	if err != nil {
		t.Fatalf("allPages: %v", err)
	}
	if !slices.Equal(got, []string{"a", "b", "c"}) {
		t.Errorf("allPages = %v, want [a b c]", got)
	}

	if _, err := allPages(context.Background(), jsonPager{}, first, names); err == nil {
		t.Error("a page that cannot be read must be an error, not a short list")
	}
}
