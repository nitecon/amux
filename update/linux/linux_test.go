//go:build linux

package linux

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRemoveIntegration(t *testing.T) {
	tests := []struct {
		name     string
		linkTo   string // directory holding the link's target; empty for no link
		wantLink bool
	}{
		{name: "removes the entry and a link into the install", linkTo: "install"},
		{name: "keeps a link to another install", linkTo: "other", wantLink: true},
		{name: "accepts a missing link and entry"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			dir, link, entry := filepath.Join(root, "install"), filepath.Join(root, "amux"), filepath.Join(root, "amux.desktop")
			if tt.linkTo != "" {
				target := filepath.Join(root, tt.linkTo, "amux")
				if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
					t.Fatal(err)
				}
				for _, path := range []string{target, entry} {
					if err := os.WriteFile(path, nil, 0o644); err != nil {
						t.Fatal(err)
					}
				}
				if err := os.Symlink(target, link); err != nil {
					t.Fatal(err)
				}
			}
			if err := removeIntegration(dir, link, entry); err != nil {
				t.Fatalf("removeIntegration(%q)\n Recv: %#v\n Want %#v", dir, err, nil)
			}
			if _, err := os.Lstat(link); (err == nil) != tt.wantLink {
				t.Errorf("command link kept\n Recv: %#v\n Want %#v", err == nil, tt.wantLink)
			}
			if _, err := os.Lstat(entry); err == nil {
				t.Errorf("desktop entry kept\n Recv: %#v\n Want %#v", true, false)
			}
		})
	}
}
