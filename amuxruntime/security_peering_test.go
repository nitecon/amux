package amuxruntime

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
	server "github.com/nitecon/amux/gateway"
	"github.com/nitecon/amux/storage"
)

func TestServerPeeringKeyGenerateAndCopyUseProfileIdentity(t *testing.T) {
	profile := t.TempDir()
	_, stop := startSecureProfileServer(t, profile, uuid.NewString())
	defer stop()
	if _, err := server.LockSecurityProfile(profile); err == nil {
		t.Fatal("server did not retain security profile ownership")
	}
	if key, err := ServerPeeringKey(context.Background(), profile, true); err == nil || key != "" {
		t.Fatalf("copy without an active invitation: key=%q err=%v", key, err)
	}

	key, err := ServerPeeringKey(context.Background(), profile, false)
	if err != nil {
		t.Fatal(err)
	}
	if key == "" || strings.ContainsAny(key, " \n") || !strings.HasPrefix(key, "amux1.") {
		t.Fatalf("generation did not return one invitation: %q", key)
	}
	if strings.Contains(key, "BEGIN CERTIFICATE") {
		t.Fatal("invitation contained credentials")
	}

	copied, err := ServerPeeringKey(context.Background(), profile, true)
	if err != nil {
		t.Fatal(err)
	}
	if copied != key {
		t.Fatalf("copy changed the active invitation: generated=%q copied=%q", key, copied)
	}
}

func TestServerPeeringKeyRejectsNonLoopbackProfileURL(t *testing.T) {
	profile := t.TempDir()
	_, stop := startSecureProfileServer(t, profile, uuid.NewString())
	defer stop()
	// Join credential maintenance before editing the manifest: ProvisionLocal
	// restores the loopback URL during reconciliation, including at startup.
	stop()
	if _, err := storage.LoadLocalClientCredentials(profile); err != nil {
		t.Fatalf("load valid local credentials: %v", err)
	}
	manifestPath := filepath.Join(profile, "local-client.json")
	data, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	var manifest storage.LocalSecurityProfile
	if err := json.Unmarshal(data, &manifest); err != nil {
		t.Fatal(err)
	}
	manifest.URL = "https://example.com:24182"
	data, err = json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(manifestPath, data, 0600); err != nil {
		t.Fatal(err)
	}
	if key, err := ServerPeeringKey(context.Background(), profile, false); err == nil || err.Error() != "local server URL must use a loopback IP and explicit port" || key != "" {
		t.Fatalf("expected non-loopback URL rejection, got key=%q err=%v", key, err)
	}
}
