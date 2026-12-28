package testfixture

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
)

func TestCloneDatabase(t *testing.T) {
	tests := []struct {
		name    string
		exists  bool
		wantErr error
	}{
		{name: "copies seed into two independent files"},
		{name: "preserves an existing file", exists: true, wantErr: os.ErrExist},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			first := filepath.Join(dir, "first.db")
			open := CloneDatabase(func(_ context.Context, path string) (*os.File, error) {
				if filepath.Base(path) == "template.db" {
					if err := os.WriteFile(path, []byte("seed"), 0600); err != nil {
						return nil, err
					}
				}
				return os.OpenFile(path, os.O_RDWR, 0600)
			})
			if tt.exists {
				if err := os.WriteFile(first, []byte("existing"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			db, err := open(t.Context(), first)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("open(%q)\n Recv: %v\n Want: %v", first, err, tt.wantErr)
			}
			if tt.exists {
				if got, err := os.ReadFile(first); err != nil || string(got) != "existing" {
					t.Fatalf("first database\n Recv: %q, %v\n Want: existing", got, err)
				}
				return
			}
			defer db.Close()
			if _, err := db.WriteString("mutated"); err != nil {
				t.Fatal(err)
			}
			copy, err := open(t.Context(), filepath.Join(dir, "second.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer copy.Close()
			if got, err := io.ReadAll(copy); err != nil || string(got) != "seed" {
				t.Fatalf("second database\n Recv: %q, %v\n Want: seed", got, err)
			}
		})
	}
}
