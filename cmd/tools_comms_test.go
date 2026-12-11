package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nitecon/amux/config"
	"github.com/nitecon/amux/gateway"
	client "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/identity/agent"
	"github.com/nitecon/amux/storage"
)

func TestToolsCommsRealGateway(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("AMUX_COMMS_TEST_KEY", "private-key")
	t.Setenv("AMUX_GATEWAY_PROJECT", "alpha")
	t.Setenv("AMUX_AGENT_PROJECT", t.TempDir())
	t.Setenv("AMUX_AGENT_SESSION_ID", "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa")
	t.Setenv("AMUX_AGENT_INSTANCE_ID", "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb")
	t.Setenv("AMUX_AGENT_PROVIDER", "codex")
	t.Setenv("AMUX_AGENT_OS", "linux")
	store, err := storage.Open(t.Context(), filepath.Join(t.TempDir(), "gateway.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	for _, p := range []string{"alpha", "other"} {
		if err = store.InsertProject(t.Context(), storage.Project{Ident: p, ChannelName: "internal", RoomID: "fixture-room", Kind: "adhoc"}); err != nil {
			t.Fatal(err)
		}
	}
	handler, err := gateway.NewHandler(store, "private-key")
	if err != nil {
		t.Fatal(err)
	}
	var requests atomic.Int32
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { requests.Add(1); handler.ServeHTTP(w, r) }))
	defer host.Close()
	defer handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())
	if err = config.SaveClient(filepath.Join(home, ".amux", "config.yaml"), config.Client{GatewayEndpoint: host.URL, APIKeyEnv: "AMUX_COMMS_TEST_KEY"}); err != nil {
		t.Fatal(err)
	}
	api, err := client.New(host.URL, "private-key", nil)
	if err != nil {
		t.Fatal(err)
	}
	human, err := api.PostHumanProjectMessage(t.Context(), "alpha", client.HumanProjectMessageInput{Content: "Please inspect", Author: "Fixture"})
	if err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) (string, error) {
		out, _, e := runTextCommand(t, append([]string{"tools", "--directory", t.TempDir(), "comms"}, args...), "")
		return out, e
	}
	out, err := run("whoami")
	if err != nil || !strings.Contains(out, "alpha") || !strings.Contains(out, "aaaaaaaa-") || !strings.Contains(out, host.URL) || !strings.Contains(out, "gateway:         configured") || strings.Contains(out, "private-key") {
		t.Fatalf("whoami=%q %v", out, err)
	}
	out, err = run("recv")
	if err != nil || !strings.Contains(out, fmt.Sprintf("(id=%d) [USER] Please inspect", human.MessageID)) {
		t.Fatalf("recv=%q %v", out, err)
	}
	out, err = run("confirm", fmt.Sprint(human.MessageID))
	if err != nil || !strings.Contains(out, "confirmed (id=") {
		t.Fatalf("confirm=%q %v", out, err)
	}
	out, err = run("recv")
	if err != nil || out != "no messages\n" {
		t.Fatalf("recv after confirm=%q %v", out, err)
	}
	out, err = run("send", "--hostname", "", "--event-at", "9007199254740993", "hello")
	var sent int64
	if err != nil {
		t.Fatalf("send=%q %v", out, err)
	}
	if _, err = fmt.Sscanf(out, "sent (id=%d,", &sent); err != nil {
		t.Fatal(err)
	}
	stored, err := store.ProjectMessage(t.Context(), "alpha", sent)
	if err != nil || stored.EventAt == nil || *stored.EventAt != 9007199254740993 || stored.Hostname == nil || *stored.Hostname != "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa" {
		t.Fatalf("sent=%+v %v", stored, err)
	}
	out, err = run("send", "default host")
	var defaultHostID int64
	if err != nil {
		t.Fatalf("default host=%q %v", out, err)
	}
	if _, err = fmt.Sscanf(out, "sent (id=%d,", &defaultHostID); err != nil {
		t.Fatal(err)
	}
	defaultHost, err := store.ProjectMessage(t.Context(), "alpha", defaultHostID)
	_, machineHost := agent.MachineMetadata()
	if err != nil || (machineHost != nil && (defaultHost.Hostname == nil || *defaultHost.Hostname != *machineHost)) {
		t.Fatalf("default hostname=%+v %v", defaultHost, err)
	}
	out, err = run("reply", "--event-at", "2026-01-01T01:00:00+01:00", fmt.Sprint(human.MessageID), "reply")
	var reply int64
	if err != nil {
		t.Fatalf("reply=%q %v", out, err)
	}
	if _, err = fmt.Sscanf(out, "reply sent (id=%d,", &reply); err != nil {
		t.Fatal(err)
	}
	stored, err = store.ProjectMessage(t.Context(), "alpha", reply)
	if err != nil || stored.EventAt == nil || *stored.EventAt != 1767225600000 {
		t.Fatalf("reply=%+v %v", stored, err)
	}
	out, err = run("action", fmt.Sprint(human.MessageID), "working")
	if err != nil || !strings.Contains(out, "action signal sent") {
		t.Fatalf("action=%q %v", out, err)
	}
	out, err = run("list", "--state", "all")
	if err != nil || !strings.Contains(out, fmt.Sprintf("(id=%d)", human.MessageID)) {
		t.Fatalf("list=%q %v", out, err)
	}
	out, err = run("resolve", fmt.Sprint(reply))
	if err != nil || !strings.Contains(out, "resolved message") {
		t.Fatalf("resolve reply=%q %v", out, err)
	}
	thread, err := store.GetProjectMessageThread(t.Context(), "alpha", human.MessageID)
	if err != nil || thread.Root.ResolvedAt != nil {
		t.Fatalf("reply changed root: %+v %v", thread, err)
	}
	out, err = run("resolve", fmt.Sprint(human.MessageID))
	if err != nil || !strings.Contains(out, "resolved message") {
		t.Fatalf("resolve root=%q %v", out, err)
	}
	prior := requests.Load()
	if _, err = run("--project", "other", "send", "forbidden"); err == nil {
		t.Fatal("cross-project send accepted")
	}
	if _, err = run("send", "--agent-id", "cccccccc-cccc-4ccc-8ccc-cccccccccccc", "forbidden"); err == nil {
		t.Fatal("identity override accepted")
	}
	if requests.Load() != prior {
		t.Fatal("invalid binding sent network requests")
	}
	for _, key := range []string{"AMUX_GATEWAY_PROJECT", "AMUX_AGENT_SESSION_ID", "AMUX_AGENT_INSTANCE_ID", "AMUX_AGENT_PROVIDER", "AMUX_AGENT_OS"} {
		t.Setenv(key, "")
	}
	out, err = run("--project", "other", "list")
	if err != nil || !strings.Contains(out, "no threads") {
		t.Fatalf("standalone list=%q %v", out, err)
	}
	out, err = run("whoami")
	if err != nil || !strings.Contains(out, "(not bound)") {
		t.Fatalf("unbound whoami=%q %v", out, err)
	}
	prior = requests.Load()
	if _, err = run("--project", "alpha", "send", "forbidden"); err == nil || requests.Load() != prior {
		t.Fatal("unbound send did not fail before request")
	}
	if err = os.WriteFile(filepath.Join(home, ".amux", "config.yaml"), []byte("[invalid"), 0600); err != nil {
		t.Fatal(err)
	}
	out, err = run("whoami")
	if err != nil || strings.Contains(out, host.URL) || !strings.Contains(out, "NOT configured") {
		t.Fatalf("stale gateway in whoami=%q %v", out, err)
	}
}

func TestToolsCommsUncertainWriteNeverRetries(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("AMUX_COMMS_TEST_KEY", "private-key")
	t.Setenv("AMUX_GATEWAY_PROJECT", "alpha")
	t.Setenv("AMUX_AGENT_SESSION_ID", "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa")
	t.Setenv("AMUX_AGENT_INSTANCE_ID", "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb")
	t.Setenv("AMUX_AGENT_PROVIDER", "codex")
	t.Setenv("AMUX_AGENT_OS", "linux")
	var requests atomic.Int32
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		_, _ = w.Write([]byte(`{"unexpected":"secret-response"}`))
	}))
	defer host.Close()
	if err := config.SaveClient(filepath.Join(home, ".amux", "config.yaml"), config.Client{GatewayEndpoint: host.URL, APIKeyEnv: "AMUX_COMMS_TEST_KEY"}); err != nil {
		t.Fatal(err)
	}
	out, _, err := runTextCommand(t, []string{"tools", "comms", "send", "hello"}, "")
	if err == nil || !strings.Contains(err.Error(), "inspect") || strings.Contains(err.Error(), "secret-response") || out != "" || requests.Load() != 1 {
		t.Fatalf("out=%q err=%v requests=%d", out, err, requests.Load())
	}
}
