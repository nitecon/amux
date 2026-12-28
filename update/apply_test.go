package update

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestCheckInstallableRejectsFilesTheHelperCannotReplace(t *testing.T) {
	_, cli, _, err := target()
	if err != nil || runtime.GOOS == "darwin" {
		t.Skip("the fixture uses a flat release")
	}
	dir := t.TempDir()
	for _, name := range []string{cli} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(name), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	manifest, _ := json.Marshal(Build{Version: "1.0.0", Tag: "v1.0.0", Files: []File{{Path: cli}, {Path: "models.json"}}})
	if err := os.WriteFile(filepath.Join(dir, ManifestName), manifest, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := CheckInstallable(filepath.Join(dir, cli)); err != nil {
		t.Fatalf("replaceable install rejected: %v", err)
	}
	if err := os.Mkdir(filepath.Join(dir, "models.json"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := CheckInstallable(filepath.Join(dir, cli)); err == nil || !strings.Contains(err.Error(), "models.json") {
		t.Fatalf("irregular installed file error = %v", err)
	}
}

func TestCheckInstallableExplainsUnwritableInstallDirectory(t *testing.T) {
	_, cli, _, err := target()
	if err != nil || runtime.GOOS == "darwin" || runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a flat release in a directory the user cannot write")
	}
	dir := t.TempDir()
	for _, name := range []string{cli} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(name), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(dir, 0o700)
	check := func(name string) {
		err := CheckInstallable(filepath.Join(dir, cli))
		if err == nil || !strings.Contains(err.Error(), dir) || !strings.Contains(err.Error(), "chown") || !strings.Contains(err.Error(), "move amux") {
			t.Fatalf("%s: unwritable install error = %v", name, err)
		}
	}
	check("no lock")
	// A lock left by an earlier update still opens, but staging cannot be created.
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".amux-update.lock"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	check("existing lock")
}

func TestTakeFailureReportsTheLatestFailedInstallOnce(t *testing.T) {
	cache := t.TempDir()
	write := func(tag, message string, age time.Duration) string {
		stage := filepath.Join(cache, "amux", "updates", tag)
		if err := os.MkdirAll(stage, 0o700); err != nil {
			t.Fatal(err)
		}
		log := filepath.Join(stage, "install.log")
		if err := os.WriteFile(log, []byte(message), 0o600); err != nil {
			t.Fatal(err)
		}
		stamp := time.Now().Add(-age)
		if err := os.Chtimes(log, stamp, stamp); err != nil {
			t.Fatal(err)
		}
		return stage
	}
	write("v1.0.0", "update completed\n", time.Hour)
	stage := write("v1.0.1", "cannot install amux: access denied\n", time.Minute)
	if got := takeFailureAt(cache); got != "cannot install amux: access denied" {
		t.Fatalf("failure = %q", got)
	}
	if got := takeFailureAt(cache); got != "" {
		t.Fatalf("failure reported twice: %q", got)
	}
	if kept, err := os.ReadFile(filepath.Join(stage, "install.reported.log")); err != nil || !strings.Contains(string(kept), "access denied") {
		t.Fatalf("diagnostic log not kept: %q, %v", kept, err)
	}
	// An older failure nobody saw must not be reported after a later success.
	write("v1.0.1", "cannot install amux: access denied\n", time.Hour)
	write("v1.0.2", "update completed\n", time.Minute)
	if got := takeFailureAt(cache); got != "" {
		t.Fatalf("stale failure reported after a successful update: %q", got)
	}
}

func TestFinishUpdateRecordsFailureBeforeReopeningDesktop(t *testing.T) {
	cache := t.TempDir()
	stage := filepath.Join(cache, "amux", "updates", "v1.0.1")
	if err := os.MkdirAll(stage, 0o700); err != nil {
		t.Fatal(err)
	}
	// No verified package is staged, so the install fails after the handoff.
	request := helperRequest{archivePath: filepath.Join(stage, "bundle.zip"), executable: filepath.Join(t.TempDir(), "amux"), cacheRoot: cache, restartArgs: []string{}}
	noWait := func(int) error { return nil }

	seenAtStartup, launches := "", 0
	err := finishUpdate(request, noWait, func(string, []string) error {
		launches++
		seenAtStartup = takeFailureAt(cache)
		return nil
	})
	if err == nil || launches != 1 {
		t.Fatalf("err = %v, launches = %d", err, launches)
	}
	if !strings.HasPrefix(seenAtStartup, "The amux update was not installed: ") || !strings.Contains(seenAtStartup, err.Error()) {
		t.Fatalf("reopened desktop saw %q, want install error %v", seenAtStartup, err)
	}

	err = finishUpdate(request, noWait, func(string, []string) error { return errors.New("injected launch failure") })
	if err == nil || !strings.Contains(err.Error(), "injected launch failure") {
		t.Fatalf("err = %v", err)
	}
	got := takeFailureAt(cache)
	if !strings.HasPrefix(got, "The amux update was not installed: ") || !strings.Contains(got, "amux also could not reopen: injected launch failure") {
		t.Fatalf("failure kept for the next desktop start = %q", got)
	}

	request.pids = []int{42}
	err = finishUpdate(request, func(int) error { return errors.New("timed out waiting for process 42 to exit") }, func(string, []string) error {
		t.Fatal("opened a second desktop while a process was still running")
		return nil
	})
	if got := takeFailureAt(cache); err == nil || got != "The amux update was not installed: timed out waiting for process 42 to exit" {
		t.Fatalf("err = %v, failure = %q", err, got)
	}
}

func TestInstallFilesFailureRestoresPreviousFiles(t *testing.T) {
	root := t.TempDir()
	installed := filepath.Join(root, "install")
	stage := filepath.Join(root, "stage")
	if err := os.Mkdir(installed, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(stage, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{"amux": "old cli", "models.json": "old catalog"} {
		if err := os.WriteFile(filepath.Join(installed, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(stage, name), []byte("new "+name), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(stage, ManifestName), []byte("new metadata"), 0o600); err != nil {
		t.Fatal(err)
	}
	rename := func(source, destination string) error {
		if filepath.Dir(source) == stage && filepath.Base(source) == "models.json" {
			return errors.New("injected install failure")
		}
		return os.Rename(source, destination)
	}
	err := installFiles(installed, stage, []string{"amux", ManifestName, "models.json"}, []string{"legacy-helper"}, func() error { return nil }, rename)
	if err == nil || !strings.Contains(err.Error(), "injected install failure") || strings.Contains(err.Error(), "rollback also failed") {
		t.Fatalf("install error = %v", err)
	}
	for name, want := range map[string]string{"amux": "old cli", "models.json": "old catalog"} {
		got, readErr := os.ReadFile(filepath.Join(installed, name))
		if readErr != nil || string(got) != want {
			t.Fatalf("restored %s = %q, err=%v", name, got, readErr)
		}
	}
	if _, err := os.Stat(filepath.Join(installed, ManifestName)); !os.IsNotExist(err) {
		t.Fatalf("rollback retained previously missing metadata: %v", err)
	}
}

func TestInstallFilesRetainsBackupWhenRollbackFails(t *testing.T) {
	root := t.TempDir()
	installed := filepath.Join(root, "install")
	stage := filepath.Join(root, "stage")
	_ = os.Mkdir(installed, 0o700)
	_ = os.Mkdir(stage, 0o700)
	for _, name := range []string{"amux", "models.json"} {
		_ = os.WriteFile(filepath.Join(installed, name), []byte("old "+name), 0o600)
		_ = os.WriteFile(filepath.Join(stage, name), []byte("new "+name), 0o600)
	}
	rename := func(source, destination string) error {
		if filepath.Dir(source) == stage && filepath.Base(source) == "models.json" {
			return errors.New("injected install failure")
		}
		if strings.Contains(filepath.Dir(source), ".amux-update-backup-") {
			return errors.New("injected rollback failure")
		}
		return os.Rename(source, destination)
	}
	err := installFiles(installed, stage, []string{"amux", "models.json"}, nil, func() error { return nil }, rename)
	if err == nil || !strings.Contains(err.Error(), "rollback also failed") {
		t.Fatalf("install error = %v", err)
	}
	entries, readErr := os.ReadDir(installed)
	if readErr != nil {
		t.Fatal(readErr)
	}
	var backup string
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".amux-update-backup-") {
			backup = filepath.Join(installed, entry.Name())
		}
	}
	if backup == "" {
		t.Fatal("backup directory was removed after rollback failure")
	}
	for _, name := range []string{"amux", "models.json"} {
		if _, err := os.Stat(filepath.Join(backup, name)); err != nil {
			t.Fatalf("previous %s was not retained in backup: %v", name, err)
		}
	}
}

func TestInstallFilesRemovesFilesTheManifestDropped(t *testing.T) {
	tests := []struct {
		name      string
		verifyErr error
		wantStale bool
		wantCLI   string
	}{
		{name: "verified install removes the dropped file", wantCLI: "new cli"},
		{name: "failed verification restores the dropped file", verifyErr: errors.New("bad bundle"), wantStale: true, wantCLI: "old cli"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			installed, stage := filepath.Join(root, "install"), filepath.Join(root, "stage")
			for path, content := range map[string]string{
				filepath.Join(installed, "amux"): "old cli", filepath.Join(installed, "legacy-helper"): "helper",
				filepath.Join(stage, "amux"): "new cli",
			} {
				if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			err := installFiles(installed, stage, []string{"amux"}, []string{"legacy-helper", "never-installed"}, func() error { return tt.verifyErr }, os.Rename)
			if (err != nil) != (tt.verifyErr != nil) {
				t.Fatalf("installFiles error\n Recv: %#v\n Want %#v", err, tt.verifyErr)
			}
			_, staleErr := os.Stat(filepath.Join(installed, "legacy-helper"))
			if got := staleErr == nil; got != tt.wantStale {
				t.Errorf("dropped file present\n Recv: %#v\n Want %#v", got, tt.wantStale)
			}
			if got, _ := os.ReadFile(filepath.Join(installed, "amux")); string(got) != tt.wantCLI {
				t.Errorf("installed executable\n Recv: %#v\n Want %#v", string(got), tt.wantCLI)
			}
		})
	}
}
