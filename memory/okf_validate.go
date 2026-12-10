package memory

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode/utf8"
)

var ErrOKFInvalidUTF8 = errors.New("stream did not contain valid UTF-8")

// OKFInputError identifies failures while reading the input stream.
type OKFInputError struct{ Err error }

func (e *OKFInputError) Error() string { return e.Err.Error() }
func (e *OKFInputError) Unwrap() error { return e.Err }

// ValidateOKF reads and validates a standalone memory OKF document. Its result
// is the number of legacy-format diagnostics, matching the reference validator.
// It does not read configuration or persist the document.
func ValidateOKF(ctx context.Context, input io.Reader) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	data, err := io.ReadAll(io.LimitReader(input, okfCodecMaxDocumentBytes+1))
	if err != nil {
		return 0, &OKFInputError{Err: err}
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if len(data) > okfCodecMaxDocumentBytes {
		return 0, fmt.Errorf("OKF document exceeds byte limit")
	}
	if !utf8.Valid(data) {
		return 0, &OKFInputError{Err: ErrOKFInvalidUTF8}
	}
	concept, err := semanticParseConcept(string(data))
	if err != nil {
		return 0, err
	}
	diagnostics := 0
	extensions := concept.fields["extensions"].(map[string]any)
	if _, ok := extensions["timestamp"]; ok && concept.fields["generated"] == nil {
		diagnostics++
	}
	if len(concept.fields["sources"].([]any)) == 0 {
		for _, line := range strings.Split(concept.source.Body, "\n") {
			line = strings.TrimSpace(line)
			if asciiEqualFold(line, "# citations") {
				diagnostics++
				break
			}
		}
	}
	return diagnostics, nil
}

func asciiEqualFold(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range len(a) {
		c := a[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c != b[i] {
			return false
		}
	}
	return true
}
