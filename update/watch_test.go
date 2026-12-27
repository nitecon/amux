package update

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestCheckOnce(t *testing.T) {
	failed := errors.New("stage failed")
	tests := []struct {
		name      string
		enabled   bool
		installed bool
		info      UpdateInfo
		stageErr  error
		want      string
		wantStage bool
		wantErr   error
	}{
		{name: "installs a newer release", enabled: true, installed: true, info: UpdateInfo{Available: true, Version: "1.1.0"}, want: "1.1.0", wantStage: true},
		{name: "does nothing when up to date", enabled: true, installed: true, info: UpdateInfo{Version: "1.0.0"}, wantStage: true},
		{name: "does not check when disabled", installed: true, info: UpdateInfo{Available: true, Version: "1.1.0"}},
		{name: "does not check a source build", enabled: true, info: UpdateInfo{Available: true, Version: "1.1.0"}},
		{name: "reports a failed check", enabled: true, installed: true, stageErr: failed, wantStage: true, wantErr: failed},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			if tt.installed {
				data, err := json.Marshal(Build{Tag: "v1.0.0", Version: "1.0.0"})
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, ManifestName), data, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			staged, installed := false, ""
			stage := func(context.Context, string) (string, UpdateInfo, error) {
				staged = true
				return "archive", tt.info, tt.stageErr
			}
			got, err := checkOnce(context.Background(), filepath.Join(dir, "amux"), func() bool { return tt.enabled }, stage,
				func(archive string) error { installed = archive; return nil })
			if got != tt.want || !errors.Is(err, tt.wantErr) {
				t.Errorf("checkOnce()\n Recv: %#v, %#v\n Want %#v, %#v", got, err, tt.want, tt.wantErr)
			}
			if staged != tt.wantStage {
				t.Errorf("release checked\n Recv: %#v\n Want %#v", staged, tt.wantStage)
			}
			if wantInstalled := map[bool]string{true: "archive"}[tt.want != ""]; installed != wantInstalled {
				t.Errorf("archive installed\n Recv: %#v\n Want %#v", installed, wantInstalled)
			}
		})
	}
}
