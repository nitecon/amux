package main

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/nitecon/amux/clientcontrol"
	"github.com/nitecon/amux/config"
	"github.com/nitecon/amux/gateway"
	"github.com/nitecon/amux/storage"
)

func TestHeadlessProcessUsesGatewayWithoutDesktop(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	home := t.TempDir()
	configPath := filepath.Join(home, ".amux", "config.yaml")
	state := filepath.Join(home, "headless.db")
	store, err := storage.Open(ctx, filepath.Join(t.TempDir(), "gateway.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	const key = "headless-test-key"
	handler, err := gateway.NewHandler(store, key)
	if err != nil {
		t.Fatal(err)
	}
	read, wrote := make(chan struct{}, 1), make(chan struct{}, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "Bearer "+key {
			switch {
			case r.Method == http.MethodGet && r.URL.Path == "/v1/providers":
				select {
				case read <- struct{}{}:
				default:
				}
			case r.Method == http.MethodPut && r.URL.Path == "/v1/checkouts":
				select {
				case wrote <- struct{}{}:
				default:
				}
			}
		}
		handler.ServeHTTP(w, r)
	}))
	defer server.Close()
	defer handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())
	if err := config.SaveClient(configPath, config.Client{GatewayEndpoint: server.URL, APIKeyEnv: "GATEWAY_API_KEY"}); err != nil {
		t.Fatal(err)
	}

	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestAmuxProcessHelper$", "--", "headless", "--state", state)
	cmd.Env = append(os.Environ(), "AMUX_GO_CLI_TEST=1", "HOME="+home, "USERPROFILE="+home,
		"GATEWAY_API_KEY="+key, "DISPLAY=", "WAYLAND_DISPLAY=", "DBUS_SESSION_BUS_ADDRESS=")
	var output bytes.Buffer
	cmd.Stdout, cmd.Stderr = &output, &output
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	exited := make(chan struct{})
	go func() {
		defer close(exited)
		done <- cmd.Wait()
	}()
	defer func() {
		_ = cmd.Process.Kill()
		<-exited
	}()
	for _, request := range []struct {
		path string
		seen <-chan struct{}
	}{{"GET /v1/providers", read}, {"PUT /v1/checkouts", wrote}} {
		select {
		case <-request.seen:
		case err := <-done:
			t.Fatalf("client exited before %s: %v\n%s", request.path, err, &output)
		case <-ctx.Done():
			_ = cmd.Process.Kill()
			<-done
			t.Fatalf("client did not send %s\n%s", request.path, &output)
		}
	}
	status, err := clientcontrol.Request(ctx, configPath, http.MethodGet, "/status", nil)
	if err != nil || string(bytes.TrimSpace(status)) != server.URL {
		t.Fatalf("status = %q, %v, want %q", status, err, server.URL)
	}
	if _, err := os.Stat(state); err != nil {
		t.Fatal(err)
	}
	if _, err := clientcontrol.Request(ctx, configPath, http.MethodPost, "/shutdown", nil); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatalf("client shutdown: %v\n%s", err, &output)
	}
}
