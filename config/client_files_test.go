package config

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestClientBootstrapKeepsDeviceSettingsInSeparateFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	want := Client{
		GatewayEndpoint: "https://gateway.example", APIKeyEnv: "GATEWAY_API_KEY",
		WorkerJournal: filepath.Join(t.TempDir(), "workers.db"), Providers: []string{},
	}
	if err := SaveClient(path, want); err != nil {
		t.Fatal(err)
	}
	bootstrap, err := os.ReadFile(path)
	if err != nil || bytes.Contains(bootstrap, []byte("worker_journal")) || bytes.Contains(bootstrap, []byte("providers")) {
		t.Fatalf("bootstrap contains device settings: %s (%v)", bootstrap, err)
	}
	got, err := ReadClient(path)
	if err != nil || got.GatewayEndpoint != want.GatewayEndpoint || got.WorkerJournal != want.WorkerJournal || got.Providers == nil || len(got.Providers) != 0 {
		t.Fatalf("configuration after round trip = %+v, %v", got, err)
	}
}

func TestClientBootstrapMigratesExistingDeviceSettings(t *testing.T) {
	dir := t.TempDir()
	oldPath := filepath.Join(dir, "config.yml")
	path := filepath.Join(dir, "config.yaml")
	settings := Client{
		GatewayEndpoint: "https://gateway.example", APIKeyEnv: "GATEWAY_API_KEY",
		WorkerJournal: filepath.Join(dir, "workers.db"),
	}
	if err := SaveClient(oldPath, settings); err != nil {
		t.Fatal(err)
	}
	if err := LoadClient(path); err != nil {
		t.Fatal(err)
	}
	got, err := ReadClient(path)
	if err != nil || got.WorkerJournal != settings.WorkerJournal || got.GatewayEndpoint != settings.GatewayEndpoint {
		t.Fatalf("migrated configuration = %+v, %v", got, err)
	}
	if _, err := os.Stat(oldPath); err != nil {
		t.Fatal(err)
	}
}

func TestClientAutoPullRoundTripsInDeviceFile(t *testing.T) {
	on, off := true, false
	tests := []struct {
		name        string
		autoPull    *bool
		wantEnabled bool
		wantInFile  bool
	}{
		{name: "unset defaults to enabled", wantEnabled: true, wantInFile: false},
		{name: "explicit true saved in device file", autoPull: &on, wantEnabled: true, wantInFile: true},
		{name: "explicit false saved in device file", autoPull: &off, wantEnabled: false, wantInFile: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "config.yaml")
			want := Client{
				GatewayEndpoint: "https://gateway.example",
				APIKeyEnv:       "GATEWAY_API_KEY",
				AutoPull:        tt.autoPull,
			}
			if err := SaveClient(path, want); err != nil {
				t.Fatal(err)
			}
			bootstrap, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if bytes.Contains(bootstrap, []byte("auto_pull")) {
				t.Errorf("config.yaml unexpectedly contains auto_pull: %s", bootstrap)
			}
			device, err := os.ReadFile(filepath.Join(dir, "device.yaml"))
			if err != nil {
				t.Fatal(err)
			}
			if got := bytes.Contains(device, []byte("auto_pull")); got != tt.wantInFile {
				t.Errorf("device.yaml contains auto_pull\n Recv: %#v\n Want %#v\n content: %s", got, tt.wantInFile, device)
			}
			got, err := ReadClient(path)
			if err != nil {
				t.Fatal(err)
			}
			if got.AutoPullEnabled() != tt.wantEnabled {
				t.Errorf("ReadClient().AutoPullEnabled()\n Recv: %#v\n Want %#v", got.AutoPullEnabled(), tt.wantEnabled)
			}
		})
	}
}
