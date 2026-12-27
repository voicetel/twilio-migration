package migrate

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	voiceml "github.com/voicetel/voiceml-go-sdk"
)

func TestRefusedByVoiceML(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{"bad request", &voiceml.APIError{StatusCode: http.StatusBadRequest}, true},
		{"wrapped conflict", fmt.Errorf("create: %w", &voiceml.APIError{StatusCode: http.StatusConflict}), true},
		{"server error", &voiceml.APIError{StatusCode: http.StatusInternalServerError}, false},
		{"no answer", &voiceml.APIError{Message: "transport error"}, false},
		{"another error", errors.New("boom"), false},
	} {
		if got := refusedByVoiceML(tc.err); got != tc.want {
			t.Errorf("%s: got %v want %v", tc.name, got, tc.want)
		}
	}
}

// What the real client returns when the connection drops after the request was
// sent has to count as an open outcome, for passwords and for key secrets.
func TestCreateErrorDetails_ConnectionLost(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		panic(http.ErrAbortHandler) // closes the connection without an answer
	}))
	defer srv.Close()
	c := apiKeyVoiceMLClient(t, srv.URL, nil)

	_, err := c.SIP.CredentialLists.CreateCredential(context.Background(), "CL1", voiceml.CreateSIPCredentialParams{Username: "7501", Password: "generated-pw"})
	if err == nil {
		t.Fatal("want an error")
	}
	if detail := credentialErrorDetail(err, "generated-pw"); !strings.Contains(detail, "generated-pw") {
		t.Errorf("the password is lost: %q", detail)
	}

	_, err = c.Keys.Create(context.Background(), voiceml.CreateKeyParams{FriendlyName: strp("build")})
	if err == nil {
		t.Fatal("want an error")
	}
	if detail := apiKeyErrorDetail(err); !strings.Contains(detail, "delete it there before running again") {
		t.Errorf("no warning about the key: %q", detail)
	}
}
