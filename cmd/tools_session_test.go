package main

import (
	"context"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nitecon/amux/auth"
	"github.com/nitecon/amux/config"
	"github.com/nitecon/amux/gateway"
	"github.com/nitecon/amux/identity/agent"
	"github.com/nitecon/amux/storage"
)

func TestToolsSessionPeersProjectAndMachineIsolation(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("AMUX_SESSION_TEST_KEY", "fixture-key")
	t.Setenv("AMUX_GATEWAY_PROJECT", "alpha")
	store, err := storage.Open(t.Context(), filepath.Join(t.TempDir(), "gateway.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	for _, project := range []string{"alpha", "other"} {
		if err := store.InsertProject(t.Context(), storage.Project{Ident: project, Kind: "adhoc", ChannelName: "internal"}); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now()
	register := func(project string, at time.Time, enrolled bool) storage.RegisteredTarget {
		t.Helper()
		origin := agent.Origin{SessionID: uuid.NewString(), InstanceID: uuid.NewString(), Provider: "codex", OS: "linux"}
		ctx := t.Context()
		if enrolled {
			ctx = auth.WithEnrolledMachine(ctx, uuid.NewString())
		}
		var slot *int
		if enrolled {
			value := 0
			slot = &value
		}
		target, err := store.RegisterTarget(ctx, project, storage.TargetRegistration{Origin: origin, Generation: uuid.NewString(), Slot: slot}, at)
		if err != nil {
			t.Fatal(err)
		}
		return target
	}
	first, second := register("alpha", now, true), register("alpha", now, true)
	other := register("other", now, true)
	expired := register("alpha", now.Add(-5*time.Minute), true)
	unregistered := register("alpha", now, false)
	handler, err := gateway.NewHandler(store, "fixture-key")
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(handler)
	defer server.Close()
	defer handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())
	if err := config.SaveClient(filepath.Join(home, ".amux", "config.yaml"), config.Client{GatewayEndpoint: server.URL, APIKeyEnv: "AMUX_SESSION_TEST_KEY"}); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) (string, error) {
		out, _, err := runTextCommand(t, append([]string{"tools", "session"}, args...), "")
		return out, err
	}
	out, err := run("--peers")
	if err != nil {
		t.Fatal(err)
	}
	for _, target := range []storage.RegisteredTarget{first, second} {
		if !strings.Contains(out, target.Target.Origin.SessionID) || !strings.Contains(out, target.Agent.MachineID) {
			t.Fatalf("missing enrolled machine: %s", out)
		}
	}
	for _, target := range []storage.RegisteredTarget{other, expired, unregistered} {
		if strings.Contains(out, target.Target.Origin.SessionID) {
			t.Fatalf("unexpected session in project listing: %s", out)
		}
	}
	out, err = run("--peers", "--json", "--project", "other")
	if err != nil || !strings.Contains(out, other.Target.Origin.SessionID) || strings.Contains(out, first.Target.Origin.SessionID) {
		t.Fatalf("other project: %s %v", out, err)
	}
	if _, err := run(); err == nil {
		t.Fatal("session without --peers accepted")
	}
}
