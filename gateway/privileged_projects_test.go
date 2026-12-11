package gateway

import (
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/nitecon/amux/config"
	gatewayclient "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/storage"
)

func TestPrivilegedProjectsComeFromServerSettings(t *testing.T) {
	ctx := context.Background()
	store, err := storage.Open(ctx, filepath.Join(t.TempDir(), "gateway.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	handler, err := NewHandler(store, "fixture")
	if err != nil {
		t.Fatal(err)
	}
	host := httptest.NewServer(handler)
	defer host.Close()
	client, err := gatewayclient.New(host.URL, "fixture", host.Client())
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "server.yaml")
	load := func(yaml string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(yaml), 0600); err != nil {
			t.Fatal(err)
		}
		if err := config.LoadServer(path); err != nil {
			t.Fatal(err)
		}
	}
	load("database: gateway.db\n")
	if projects, err := client.PrivilegedProjects(ctx); err != nil || len(projects) != 0 {
		t.Fatalf("default privileged projects = %v, err = %v", projects, err)
	}
	load("database: gateway.db\nprivileged-projects: [sre-ops]\n")
	defer load("database: gateway.db\n")
	if projects, err := client.PrivilegedProjects(ctx); err != nil || !slices.Equal(projects, []string{"sre-ops"}) {
		t.Fatalf("privileged projects = %v, err = %v", projects, err)
	}
	unauthenticated, err := gatewayclient.New(host.URL, "wrong", host.Client())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := unauthenticated.PrivilegedProjects(ctx); err == nil {
		t.Fatal("privileged projects were readable without the gateway credential")
	}
}
