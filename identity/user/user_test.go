package user

import (
	"errors"
	"strings"
	"testing"
)

func TestNormalizeUsername(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		want    string
		wantErr error
	}{
		{name: "normalizes whitespace and case", input: "  USER.name_42-Test  ", want: "user.name_42-test"},
		{name: "minimum length", input: "A1", want: "a1"},
		{name: "maximum length", input: strings.Repeat("A", 40), want: strings.Repeat("a", 40)},
		{name: "too short", input: "a", wantErr: ErrInvalid},
		{name: "too long", input: strings.Repeat("a", 41), wantErr: ErrInvalid},
		{name: "internal space", input: "two names", wantErr: ErrInvalid},
		{name: "non-ASCII", input: "café", wantErr: ErrInvalid},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := NormalizeUsername(tt.input)
			if got != tt.want || !errors.Is(err, tt.wantErr) {
				t.Errorf("NormalizeUsername(%q)\n Recv: %q, %v\n Want: %q, %v", tt.input, got, err, tt.want, tt.wantErr)
			}
		})
	}
}
