package project

import (
	"context"
	"path/filepath"
	"testing"
)

func TestPrepareCheckoutUsesSelectedLocation(t *testing.T) {
	parent := t.TempDir()
	source := filepath.Join(parent, "source.git")
	exact := filepath.Join(parent, "checkout with spaces")
	defaultLocation := filepath.Join(parent, "source")
	tests := []struct {
		method, selected, want string
	}{
		{method: CloneAtLocation, selected: exact, want: exact},
		{method: OpenInFolder, selected: exact, want: exact},
		{method: CloneInProjects, want: defaultLocation},
	}
	for _, tt := range tests {
		t.Run(tt.method, func(t *testing.T) {
			calls := 0
			fixture := checkoutOperations{
				cloneAt: func(_ context.Context, location, repository string) (string, error) {
					calls++
					if tt.method != CloneAtLocation || location != exact || repository != source {
						t.Errorf("unexpected clone at location %q for %q", location, repository)
					}
					return location, nil
				},
				cloneIn: func(_ context.Context, directory, repository string) (string, error) {
					calls++
					if tt.method != CloneInProjects || directory != parent || repository != source {
						t.Errorf("unexpected clone in directory %q for %q", directory, repository)
					}
					return defaultLocation, nil
				},
				resolve: func(_ context.Context, location string) (Identity, error) {
					return Identity{Directory: location}, nil
				},
				origin: func(_ context.Context, location string) (*string, error) {
					if location != tt.want {
						t.Errorf("looked up origin at %q, want %q", location, tt.want)
					}
					return &source, nil
				},
			}
			got, origin, err := fixture.prepare(t.Context(), "adhoc", nil, tt.method, parent, tt.selected, source)
			if err != nil || got.Directory != tt.want || origin == nil || *origin != source {
				t.Errorf("prepare checkout\n Recv: %+v, %v, %v\n Want: checkout at %q with source %q", got, origin, err, tt.want, source)
			}
			if (tt.method == OpenInFolder && calls != 0) || (tt.method != OpenInFolder && calls != 1) {
				t.Errorf("unexpected clone count for %s: %d", tt.method, calls)
			}
		})
	}
}
