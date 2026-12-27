package migrate

import (
	"errors"
	"net/http"

	voiceml "github.com/voicetel/voiceml-go-sdk"
)

// refusedByVoiceML reports whether a failed create is certain to have created
// nothing, which only a 4xx answer proves. A lost connection reaches us as an
// APIError too, without a status code; it and a 5xx leave the outcome open.
func refusedByVoiceML(err error) bool {
	var apiErr *voiceml.APIError
	return errors.As(err, &apiErr) &&
		apiErr.StatusCode >= http.StatusBadRequest && apiErr.StatusCode < http.StatusInternalServerError
}
