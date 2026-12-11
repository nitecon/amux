package config_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nitecon/amux/config"
	gatewayclient "github.com/nitecon/amux/gateway/client"
)

func TestFleetSettingsIntersectDeviceProvidersAndRejectFailedReload(t *testing.T) {
	var failed atomic.Bool
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/providers" || r.Header.Get("Authorization") != "Bearer fixture" {
			http.Error(w, "invalid request", http.StatusBadRequest)
			return
		}
		if failed.Load() {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}
		fmt.Fprint(w, `[{"id":"antigravity","enabled":true},{"id":"claude","enabled":false},{"id":"codex","enabled":true}]`)
	}))
	defer host.Close()
	gateway, err := gatewayclient.New(host.URL, "fixture", host.Client())
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "config.yaml")
	settings := config.Client{GatewayEndpoint: host.URL, APIKeyEnv: "GATEWAY_API_KEY", Providers: []string{"claude", "codex"}}
	if err := config.SaveClient(path, settings); err != nil {
		t.Fatal(err)
	}
	if err := config.LoadClientFleet(context.Background(), path, gateway); err != nil {
		t.Fatal(err)
	}
	if got := config.Get().Providers; !slices.Equal(got, []string{"codex"}) {
		t.Fatalf("effective fleet providers = %v", got)
	}
	failed.Store(true)
	if err := config.LoadClientFleet(context.Background(), path, gateway); err == nil {
		t.Fatal("accepted a failed fleet settings request")
	}
	if got := config.Get().Providers; !slices.Equal(got, []string{"codex"}) {
		t.Fatalf("failed reload changed providers to %v", got)
	}
}

func TestPrivilegedProjectsRequireServerListAndDeviceOptIn(t *testing.T) {
	var asked atomic.Int32
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/providers":
			fmt.Fprint(w, `[{"id":"antigravity","enabled":true},{"id":"claude","enabled":true},{"id":"codex","enabled":true}]`)
		case "/v1/privileged-projects":
			asked.Add(1)
			fmt.Fprint(w, `{"projects":["sre-ops","other-ops"]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer host.Close()
	gateway, err := gatewayclient.New(host.URL, "fixture", host.Client())
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "config.yaml")
	settings := config.Client{GatewayEndpoint: host.URL, APIKeyEnv: "GATEWAY_API_KEY"}
	load := func(local ...string) config.Client {
		t.Helper()
		settings.PrivilegedProjects = local
		if err := config.SaveClient(path, settings); err != nil {
			t.Fatal(err)
		}
		if err := config.LoadClientFleet(context.Background(), path, gateway); err != nil {
			t.Fatal(err)
		}
		return config.Get()
	}
	if active := load(); active.Privileged("sre-ops") || asked.Load() != 0 {
		t.Fatalf("device without opt-in: privileged=%v gateway requests=%d", active.Privileged("sre-ops"), asked.Load())
	}
	active := load("sre-ops", "plain-app")
	if !active.Privileged("sre-ops") || active.Privileged("plain-app") || active.Privileged("other-ops") {
		t.Fatal("privileged projects are not the server list intersected with the device opt-in")
	}
	if err := config.LoadClient(path); err != nil {
		t.Fatal(err)
	}
	if config.Get().Privileged("sre-ops") {
		t.Fatal("device opt-in alone permitted privileged execution")
	}
	for _, invalid := range []string{"*", "sre-*", "", " sre-ops"} {
		settings.PrivilegedProjects = []string{invalid}
		if err := config.SaveClient(path, settings); err == nil {
			t.Fatalf("device accepted privileged project %q", invalid)
		}
		server := config.DefaultServer()
		server.Database, server.PrivilegedProjects = "gateway.db", []string{invalid}
		if err := server.Validate(); err == nil {
			t.Fatalf("server accepted privileged project %q", invalid)
		}
	}
}

func TestServerPrivilegedProjectsDefaultOffAndDecodeExplicitList(t *testing.T) {
	server, err := config.DecodeServer(strings.NewReader("database: gateway.db\n"))
	if err != nil || len(server.PrivilegedProjects) != 0 {
		t.Fatalf("default privileged projects = %v, err = %v", server.PrivilegedProjects, err)
	}
	server, err = config.DecodeServer(strings.NewReader("database: gateway.db\nprivileged-projects: [sre-ops]\n"))
	if err != nil || !slices.Equal(server.PrivilegedProjects, []string{"sre-ops"}) || server.Validate() != nil {
		t.Fatalf("privileged projects = %v, err = %v", server.PrivilegedProjects, err)
	}
}
