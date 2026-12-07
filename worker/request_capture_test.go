package worker

import (
	"bytes"
	"errors"
	"io"
	"net/http"
)

// captureRequestBody lets test transports inspect a request while forwarding
// the same bytes, without depending on the optional replay callback.
func captureRequestBody(request *http.Request) (*http.Request, []byte, error) {
	if request.Body == nil {
		return nil, nil, errors.New("fixture request has no body")
	}
	data, readErr := io.ReadAll(request.Body)
	closeErr := request.Body.Close()
	if err := errors.Join(readErr, closeErr); err != nil {
		return nil, nil, err
	}
	copy := request.Clone(request.Context())
	copy.Body = io.NopCloser(bytes.NewReader(data))
	return copy, data, nil
}
