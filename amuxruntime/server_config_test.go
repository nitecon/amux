package amuxruntime

import (
	"bytes"
	"context"
	"os"
	"strings"
	"testing"

	"github.com/nitecon/amux/config"
	gatewayclient "github.com/nitecon/amux/gateway/client"
)

func TestGenerateAndRunServerConfig(t *testing.T) {
	t.Chdir(t.TempDir())
	const path = "amux-server.yml"
	if err := config.GenerateServer(path, config.DefaultServer(), "# test notes\n"); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil || !bytes.Contains(data, []byte("profile-tls-name: []")) || !bytes.Contains(data, []byte("message-retention-days: 30")) {
		t.Fatalf("generated file %q, error %v", data, err)
	}
	if err := config.GenerateServer(path, config.DefaultServer(), ""); err == nil {
		t.Fatal("regeneration should reject an existing file")
	}
	data = bytes.Replace(data, []byte("database: \"\""), []byte("database: application.sqlite"), 1)
	data = bytes.Replace(data, []byte("listen: 127.0.0.1:7913"), []byte("listen: 127.0.0.1:0"), 1)
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	address, stop := startServerConfig(t, path)
	defer stop()
	client, err := gatewayclient.New("http://"+address, profileTestEnv("GATEWAY_API_KEY"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.Projects(context.Background()); err != nil {
		t.Fatalf("configured gateway request: %v", err)
	}
	if err := os.WriteFile("bad.yml", []byte("unknown-setting: true\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := config.LoadServer("bad.yml"); err == nil || !strings.Contains(err.Error(), "unknown server setting") {
		t.Fatalf("invalid setting returned %v", err)
	}
}
