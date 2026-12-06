package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"sync/atomic"
	"testing"

	"github.com/nitecon/amux/config"
	"github.com/nitecon/amux/gateway"
	gatewayclient "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/memory"
	"github.com/nitecon/amux/storage"
)

func TestMemoryRecordCommandsUseAuthenticatedGatewayAndEmitJSON(t *testing.T) {
	ctx := t.Context()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("AMUX_MEMORY_CLI_TEST_KEY", "memory-cli-test-key")
	store, err := storage.Open(ctx, filepath.Join(t.TempDir(), "memory-cli.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.InsertProject(ctx, storage.Project{Ident: "cli-project", ChannelName: "cli", RoomID: "cli", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	for _, ident := range []string{"live-project", "empty-project"} {
		if err := store.InsertProject(ctx, storage.Project{Ident: ident, ChannelName: ident, RoomID: ident, Kind: "adhoc"}); err != nil {
			t.Fatal(err)
		}
	}
	handler, err := gateway.NewHandler(store, "memory-cli-test-key")
	if err != nil {
		t.Fatal(err)
	}
	defer handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())
	host := httptest.NewServer(handler)
	defer host.Close()
	configPath, err := config.DefaultClientPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := config.SaveClient(configPath, config.Client{GatewayEndpoint: host.URL, APIKeyEnv: "AMUX_MEMORY_CLI_TEST_KEY"}); err != nil {
		t.Fatal(err)
	}
	output, err := runMemoryCLI(ctx, "memory", "projects")
	var projects memory.ProjectsResponse
	if err != nil || json.Unmarshal([]byte(output), &projects) != nil || len(projects.Projects) != 0 {
		t.Fatalf("empty projects output=%q result=%+v err=%v", output, projects, err)
	}
	if output, err := runMemoryCLI(ctx, "memory", "projects", "extra"); err == nil || output != "" {
		t.Fatalf("projects extra argument output=%q err=%v", output, err)
	}

	output, err = runMemoryCLI(ctx, "memory", "store", "--project", "cli-project", "Lesson from the gateway")
	if err != nil {
		t.Fatalf("store: %v, output=%s", err, output)
	}
	var stored memory.PushResult
	if err := json.Unmarshal([]byte(output), &stored); err != nil || stored.Action != "created" || stored.GatewayMemoryID == nil || stored.ServerRevision == nil {
		t.Fatalf("store JSON=%q parsed=%+v err=%v", output, stored, err)
	}
	id := *stored.GatewayMemoryID

	output, err = runMemoryCLI(ctx, "memory", "get", "--project", "cli-project", id)
	if err != nil {
		t.Fatalf("get: %v, output=%s", err, output)
	}
	var record storage.GatewayMemory
	if err := json.Unmarshal([]byte(output), &record); err != nil || record.ID != id || record.Content != "Lesson from the gateway" {
		t.Fatalf("get JSON=%q parsed=%+v err=%v", output, record, err)
	}

	output, err = runMemoryCLI(ctx, "memory", "update", "--project", "cli-project", id, "--content", "Updated gateway lesson")
	if err != nil {
		t.Fatalf("update: %v, output=%s", err, output)
	}
	var updated memory.PushResult
	if err := json.Unmarshal([]byte(output), &updated); err != nil || updated.Action != "updated" || updated.ServerRevision == nil || *updated.ServerRevision != 2 {
		t.Fatalf("update JSON=%q parsed=%+v err=%v", output, updated, err)
	}

	output, err = runMemoryCLI(ctx, "memory", "forget", "--project", "cli-project", id)
	if err != nil {
		t.Fatalf("forget: %v, output=%s", err, output)
	}
	var forgotten memory.PushResult
	if err := json.Unmarshal([]byte(output), &forgotten); err != nil || forgotten.Action != "tombstoned" {
		t.Fatalf("forget JSON=%q parsed=%+v err=%v", output, forgotten, err)
	}
	output, err = runMemoryCLI(ctx, "memory", "list", "--project", "cli-project")
	if err != nil {
		t.Fatalf("list: %v, output=%s", err, output)
	}
	var listed []storage.GatewayMemory
	if err := json.Unmarshal([]byte(output), &listed); err != nil || len(listed) != 0 {
		t.Fatalf("list JSON=%q parsed=%+v err=%v", output, listed, err)
	}
	for _, args := range [][]string{
		{"memory", "store", "--project", "live-project", "First live lesson"},
		{"memory", "store", "--project", "live-project", "Second live lesson"},
		{"memory", "store", "--scope", "global", "--memory-type", "preference", "Global preference"},
	} {
		if output, err := runMemoryCLI(ctx, args...); err != nil {
			t.Fatalf("seed %v: output=%q err=%v", args, output, err)
		}
	}
	output, err = runMemoryCLI(ctx, "memory", "projects")
	projects = memory.ProjectsResponse{}
	decodeErr := json.Unmarshal([]byte(output), &projects)
	want := []memory.Project{
		{ProjectIdent: memory.GlobalScopeIdent, MemoryCount: 1, ServerRevision: 1},
		{ProjectIdent: "cli-project", MemoryCount: 0, ServerRevision: 3},
		{ProjectIdent: "live-project", MemoryCount: 2, ServerRevision: 2},
	}
	if err != nil || decodeErr != nil || !reflect.DeepEqual(projects.Projects, want) {
		t.Fatalf("projects output=%q result=%+v err=%v decode=%v want=%+v", output, projects, err, decodeErr, want)
	}
}

func TestMemoryRecordCommandsRequireExplicitGlobalTypeAndRejectMissingProject(t *testing.T) {
	ctx := t.Context()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("AMUX_MEMORY_CLI_TEST_KEY", "memory-cli-test-key")
	store, err := storage.Open(ctx, filepath.Join(t.TempDir(), "memory-cli.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	handler, err := gateway.NewHandler(store, "memory-cli-test-key")
	if err != nil {
		t.Fatal(err)
	}
	defer handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())
	host := httptest.NewServer(handler)
	defer host.Close()
	configPath, err := config.DefaultClientPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := config.SaveClient(configPath, config.Client{GatewayEndpoint: host.URL, APIKeyEnv: "AMUX_MEMORY_CLI_TEST_KEY"}); err != nil {
		t.Fatal(err)
	}

	output, err := runMemoryCLI(ctx, "memory", "store", "--scope", "global", "global lesson")
	if err == nil || output != "" || !bytes.Contains([]byte(err.Error()), []byte("requires --memory-type")) {
		t.Fatalf("global store without type output=%q err=%v", output, err)
	}
	output, err = runMemoryCLI(ctx, "memory", "store", "--scope", "global", "--memory-type", "preference", "global lesson")
	if err != nil {
		t.Fatalf("global store: %v output=%s", err, output)
	}
	var stored memory.PushResult
	if err := json.Unmarshal([]byte(output), &stored); err != nil || stored.Action != "created" {
		t.Fatalf("global store JSON=%q result=%+v err=%v", output, stored, err)
	}
	output, err = runMemoryCLI(ctx, "memory", "list", "--project", "missing-project")
	var httpErr *gatewayclient.HTTPError
	if !errors.As(err, &httpErr) || httpErr.Status != 404 || output != "" {
		t.Fatalf("missing project output=%q err=%v", output, err)
	}
}

func TestMemoryUpdateCommandEmitsConflictJSONAndReturnsError(t *testing.T) {
	ctx := t.Context()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("AMUX_MEMORY_CLI_TEST_KEY", "memory-cli-test-key")
	store, err := storage.Open(ctx, filepath.Join(t.TempDir(), "memory-cli.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.InsertProject(ctx, storage.Project{Ident: "cli-project", ChannelName: "cli", RoomID: "cli", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	api, err := gateway.NewHandler(store, "memory-cli-test-key")
	if err != nil {
		t.Fatal(err)
	}
	var armed atomic.Bool
	recordID := ""
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/v1/projects/cli-project/memories/push" && armed.Swap(false) {
			id := recordID
			content, base := "concurrent winner", int64(1)
			response, pushErr := memory.Push(ctx, store, "cli-project", memory.PushSource{}, []memory.PushItem{{GatewayMemoryID: &id, BaseRevision: &base, Content: &content}})
			if pushErr != nil || response == nil || len(response.Results) != 1 || response.Results[0].Action != "updated" {
				http.Error(w, fmt.Sprintf("failed to interleave competing update: %+v %v", response, pushErr), http.StatusInternalServerError)
				return
			}
		}
		api.ServeHTTP(w, r)
	})
	defer api.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())
	host := httptest.NewServer(handler)
	defer host.Close()
	configPath, err := config.DefaultClientPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := config.SaveClient(configPath, config.Client{GatewayEndpoint: host.URL, APIKeyEnv: "AMUX_MEMORY_CLI_TEST_KEY"}); err != nil {
		t.Fatal(err)
	}

	output, err := runMemoryCLI(ctx, "memory", "store", "--project", "cli-project", "Original")
	if err != nil {
		t.Fatalf("seed store: %v output=%s", err, output)
	}
	var stored memory.PushResult
	if err := json.Unmarshal([]byte(output), &stored); err != nil || stored.GatewayMemoryID == nil || stored.ServerRevision == nil {
		t.Fatalf("seed JSON=%q record=%+v err=%v", output, stored, err)
	}
	recordID = *stored.GatewayMemoryID
	armed.Store(true)
	output, err = runMemoryCLI(ctx, "memory", "update", "--project", "cli-project", recordID, "--content", "stale writer")
	if !errors.Is(err, memory.ErrRecordConflict) || output == "" {
		t.Fatalf("stale CLI update output=%q err=%v, want conflict and nonzero result", output, err)
	}
	var conflict memory.PushResult
	if decodeErr := json.Unmarshal([]byte(output), &conflict); decodeErr != nil || conflict.Action != "conflict" || conflict.Conflict == nil {
		t.Fatalf("conflict output=%q result=%+v err=%v", output, conflict, decodeErr)
	}
}

func runMemoryCLI(ctx context.Context, args ...string) (string, error) {
	var output, stderr bytes.Buffer
	command := newCommand()
	command.Writer, command.ErrWriter = &output, &stderr
	fullArgs := append([]string{"amux"}, args...)
	err := command.Run(ctx, fullArgs)
	return output.String(), err
}
