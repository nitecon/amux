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
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nitecon/amux/config"
	"github.com/nitecon/amux/gateway"
	gatewayclient "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/memory"
	"github.com/nitecon/amux/storage"
	"github.com/urfave/cli/v3"
)

func TestMemoryRecordCommandsUseAuthenticatedGatewayAndEmitJSON(t *testing.T) {
	ctx := t.Context()
	clearWorkerBinding(t)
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

	output, err = runMemoryCLI(ctx, "memory", "store", "--project", "cli-project", "--agent", "agent: Ω ", "--source-file", "../missing file.md", "Lesson from the gateway")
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
	var provenance struct {
		Current struct {
			Snapshot string `json:"snapshot_json"`
		} `json:"_amux_memory_current"`
	}
	raw, err := json.Marshal(record.Provenance)
	if err != nil || json.Unmarshal(raw, &provenance) != nil {
		t.Fatalf("provenance=%s err=%v", raw, err)
	}
	var snapshot struct {
		Agent      *string `json:"agent"`
		SourceFile *string `json:"source_file"`
	}
	if err := json.Unmarshal([]byte(provenance.Current.Snapshot), &snapshot); err != nil || snapshot.Agent == nil || *snapshot.Agent != "agent: Ω " || snapshot.SourceFile == nil || *snapshot.SourceFile != "../missing file.md" || record.SourceAgentID == nil || *record.SourceAgentID != "user" {
		t.Fatalf("snapshot=%+v record=%+v err=%v", snapshot, record, err)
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

	client, err := gatewayclient.New(host.URL, "memory-cli-test-key", host.Client())
	if err != nil {
		t.Fatal(err)
	}
	document := "---\r\ntype: Reference\r\nx-unknown: preserved\r\nx-agent-memory:\r\n  id: source-local-id\r\n  project: source-project\r\n  scope: project\r\n  edges:\r\n    - target: source-other-id\r\n      relation: cites\r\n---\r\nDocument body without final newline"
	conceptHash := strings.Repeat("a", 64)
	envelope, err := json.Marshal(map[string]any{"version": 1, "format": "okf-markdown", "revision": 5, "semantic_hash": conceptHash, "document": document})
	if err != nil {
		t.Fatal(err)
	}
	content, memoryType := "separate gateway content", "reference"
	response, err := client.PushMemories(ctx, "live-project", []memory.PushItem{{Content: &content, MemoryType: &memoryType, ConceptHash: &conceptHash, OKF: envelope}})
	if err != nil || response == nil || len(response.Results) != 1 || response.Results[0].GatewayMemoryID == nil {
		t.Fatalf("seed document response=%+v err=%v", response, err)
	}
	documentID := *response.Results[0].GatewayMemoryID
	output, err = runMemoryCLI(ctx, "memory", "okf", "get", "--project", "live-project", documentID)
	if err != nil || output != document {
		t.Fatalf("document output=%q err=%v want=%q", output, err, document)
	}
	current, err := memory.CurrentRecord(ctx, client, "live-project", documentID)
	if err != nil || current.Content != content || current.MemoryType != memoryType || current.ConceptHash == nil || *current.ConceptHash != conceptHash {
		t.Fatalf("snapshot read changed record: %+v err=%v", current, err)
	}
	if output, err = runMemoryCLI(ctx, "memory", "okf", "get", "--project", "cli-project", documentID); !errors.Is(err, memory.ErrRecordNotFound) || output != "" {
		t.Fatalf("wrong scope output=%q err=%v", output, err)
	}
	if _, err := memory.ForgetCurrent(ctx, client, "live-project", documentID); err != nil {
		t.Fatal(err)
	}
	if output, err = runMemoryCLI(ctx, "memory", "okf", "get", "--project", "live-project", documentID); !errors.Is(err, memory.ErrRecordNotFound) || output != "" {
		t.Fatalf("tombstone output=%q err=%v", output, err)
	}
	plainContent, plainType := "ordinary memory", "reference"
	plainResponse, err := client.PushMemories(ctx, "live-project", []memory.PushItem{{Content: &plainContent, MemoryType: &plainType}})
	if err != nil || plainResponse == nil || len(plainResponse.Results) != 1 || plainResponse.Results[0].GatewayMemoryID == nil {
		t.Fatalf("seed plain memory=%+v err=%v", plainResponse, err)
	}
	plain := plainResponse.Results[0]
	if output, err = runMemoryCLI(ctx, "memory", "okf", "get", "--project", "live-project", *plain.GatewayMemoryID); !errors.Is(err, memory.ErrRecordNoOKF) || output != "" {
		t.Fatalf("missing envelope output=%q err=%v", output, err)
	}
	globalType := "preference"
	global, err := client.PushMemories(ctx, memory.GlobalScopeIdent, []memory.PushItem{{Content: &content, MemoryType: &globalType, ConceptHash: &conceptHash, OKF: envelope}})
	if err != nil || global == nil || len(global.Results) != 1 || global.Results[0].GatewayMemoryID == nil {
		t.Fatalf("seed global document=%+v err=%v", global, err)
	}
	if output, err = runMemoryCLI(ctx, "memory", "okf", "get", "--scope", "global", *global.Results[0].GatewayMemoryID); err != nil || output != document {
		t.Fatalf("global document output=%q err=%v", output, err)
	}
	host.Close()
	for _, args := range [][]string{{"memory", "okf", "get"}, {"memory", "okf", "get", "first", "extra"}} {
		command := newCommand()
		command.ExitErrHandler = func(context.Context, *cli.Command, error) {}
		var out, stderr bytes.Buffer
		command.Writer, command.ErrWriter = &out, &stderr
		err := command.Run(ctx, append([]string{"amux"}, args...))
		var exit cli.ExitCoder
		if !errors.As(err, &exit) || exit.ExitCode() != 2 || out.Len() != 0 {
			t.Fatalf("invalid arguments %v output=%q err=%v", args, out.String(), err)
		}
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
	if err != nil {
		t.Fatalf("global store without type output=%q err=%v", output, err)
	}
	var defaultStore memory.PushResult
	if err := json.Unmarshal([]byte(output), &defaultStore); err != nil || defaultStore.GatewayMemoryID == nil {
		t.Fatalf("default global store=%q %v", output, err)
	}
	output, err = runMemoryCLI(ctx, "memory", "get", "--scope", "global", *defaultStore.GatewayMemoryID)
	var defaultRecord storage.GatewayMemory
	if err != nil || json.Unmarshal([]byte(output), &defaultRecord) != nil || defaultRecord.MemoryType != "user" || defaultRecord.ProjectIdent != memory.GlobalScopeIdent {
		t.Fatalf("default global record=%q %v", output, err)
	}
	output, err = runMemoryCLI(ctx, "memory", "store", "--scope", "global", "--memory-type", "preference", "explicit global preference")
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

// clearWorkerBinding makes a test run as a plain terminal even when the test
// process itself was started by a bound worker.
func clearWorkerBinding(t *testing.T) {
	t.Helper()
	for _, key := range []string{"AMUX_AGENT_SESSION_ID", "AMUX_AGENT_INSTANCE_ID", "AMUX_AGENT_PROVIDER", "AMUX_AGENT_OS", "AMUX_AGENT_CONVERSATION_ID"} {
		t.Setenv(key, "")
	}
}
