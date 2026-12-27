package update

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestUninstallAt(t *testing.T) {
	_, cli, _, err := target()
	if err != nil {
		t.Skip(err)
	}
	manifest := Build{Tag: "v1.0.0", Version: "1.0.0", Files: []File{{Path: cli, Executable: true}, {Path: "LICENSE"}, {Path: "models.json"}}}
	tests := []struct {
		name        string
		manifest    *Build
		extra       []string
		integration error
		want        []string
		wantDir     bool
		wantErr     bool
	}{
		{name: "removes listed files, the update lock, and the empty directory", manifest: &manifest, extra: []string{updateLockName}},
		{name: "keeps files the manifest never listed", manifest: &manifest, extra: []string{"notes.txt"}, want: []string{"notes.txt"}, wantDir: true},
		{name: "ignores a listed file that is already gone", manifest: &Build{Tag: "v1.0.0", Version: "1.0.0", Files: append(slices.Clone(manifest.Files), File{Path: "gone.txt"})}},
		{name: "refuses an install without a manifest", extra: []string{cli}, want: []string{cli}, wantDir: true, wantErr: true},
		{name: "touches nothing when integration cannot be removed", manifest: &manifest, integration: fs.ErrPermission,
			want: []string{"LICENSE", cli, "models.json", ManifestName}, wantDir: true, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "amux")
			if err := os.Mkdir(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			names := slices.Clone(tt.extra)
			if tt.manifest != nil {
				data, err := json.Marshal(tt.manifest)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, ManifestName), data, 0o644); err != nil {
					t.Fatal(err)
				}
				names = append(names, cli, "LICENSE", "models.json")
			}
			for _, name := range names {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(name), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			err := uninstallAt(dir, "", cli, func(string) error { return tt.integration }, os.Remove)
			if (err != nil) != tt.wantErr {
				t.Fatalf("uninstallAt error\n Recv: %#v\n Want error: %#v", err, tt.wantErr)
			}
			var got []string
			entries, readErr := os.ReadDir(dir)
			if gotDir := readErr == nil; gotDir != tt.wantDir {
				t.Fatalf("install directory kept\n Recv: %#v\n Want %#v", gotDir, tt.wantDir)
			}
			for _, entry := range entries {
				got = append(got, entry.Name())
			}
			slices.Sort(got)
			slices.Sort(tt.want)
			if !slices.Equal(got, tt.want) {
				t.Errorf("files left in %s\n Recv: %#v\n Want %#v", dir, got, tt.want)
			}
			if tt.integration != nil && !errors.Is(err, tt.integration) {
				t.Errorf("uninstallAt error\n Recv: %#v\n Want %#v", err, tt.integration)
			}
		})
	}
}
