package memory

import (
	"context"
	"errors"
	"strings"
	"testing"
)

type failingOKFReader struct{ err error }

func (r failingOKFReader) Read([]byte) (int, error) { return 0, r.err }

func TestValidateOKFClassifiesInputErrors(t *testing.T) {
	readErr := errors.New("read failed")
	_, err := ValidateOKF(context.Background(), failingOKFReader{readErr})
	var inputErr *OKFInputError
	if !errors.As(err, &inputErr) || !errors.Is(err, readErr) {
		t.Fatalf("input error %v", err)
	}
	_, err = ValidateOKF(context.Background(), strings.NewReader(string([]byte{0xff})))
	if !errors.As(err, &inputErr) || !errors.Is(err, ErrOKFInvalidUTF8) {
		t.Fatalf("UTF-8 error %v", err)
	}
}

func TestValidateOKFLinkLimitAndDiagnostics(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		valid      bool
	}{
		{"links", strings.Repeat("[x](https://example.org)\n", 2049), false},
		{"images", strings.Repeat("![x](https://example.org)\n", 2049), true},
		{"code", "```\n" + strings.Repeat("[x](https://example.org)\n", 2049) + "```\n", true},
		{"autolinks", strings.Repeat("<https://example.org>\n", 2049), false},
		{"references", strings.Repeat("[x][id]\n", 2049) + "\n[id]: https://example.org\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ValidateOKF(context.Background(), strings.NewReader("---\ntype: Example\n---\n"+tc.body))
			if (err == nil) != tc.valid {
				t.Fatalf("error %v", err)
			}
		})
	}
	doc := "---\ntype: Test\ntimestamp: now\n---\n# Citations\n"
	n, err := ValidateOKF(context.Background(), strings.NewReader(doc))
	if err != nil || n != 2 {
		t.Fatalf("diagnostics=%d err=%v", n, err)
	}
	if _, err := ValidateOKF(context.Background(), strings.NewReader(strings.Repeat("x", 1048577))); err == nil {
		t.Fatal("accepted oversized document")
	}
}
