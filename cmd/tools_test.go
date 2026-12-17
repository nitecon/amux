package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nitecon/amux/auth"
	"github.com/nitecon/amux/config"
	"github.com/nitecon/amux/gateway"
	client "github.com/nitecon/amux/gateway/client"
	projectid "github.com/nitecon/amux/identity/project"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/tools"
	"github.com/nitecon/amux/worker/identity/agent"
	"github.com/urfave/cli/v3"
)

func TestToolsCommandsUseSelectedCheckout(t *testing.T) {
	directory := t.TempDir()
	file := filepath.Join(directory, "design notes.md")
	content := "# Top\nbody\n## Heading with spaces\nsection body\n## Next\nnext body\n"
	if err := os.WriteFile(file, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name string
		args []string
		want string
	}{
		{
			name: "read with literal filename and range",
			args: []string{"tools", "--directory", directory, "read", "--lines", "3:4", "design notes.md"},
			want: "## Heading with spaces\nsection body\n",
		},
		{
			name: "outline",
			args: []string{"tools", "--directory", directory, "doc", "outline", "design notes.md"},
			want: "# Top (L1)\n  ## Heading with spaces (L3)\n  ## Next (L5)\n",
		},
		{
			name: "section with literal heading",
			args: []string{"tools", "--directory", directory, "doc", "section", "design notes.md", "Heading with spaces"},
			want: "## Heading with spaces\nsection body\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			command := newCommand()
			var output bytes.Buffer
			command.Writer = &output
			command.ErrWriter = &bytes.Buffer{}
			if err := command.Run(context.Background(), append([]string{"amux"}, tt.args...)); err != nil {
				t.Fatal(err)
			}
			if got := output.String(); got != tt.want {
				t.Fatalf("output = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestToolsCommandsRequireArguments(t *testing.T) {
	for _, args := range [][]string{
		{"tools", "index", "unexpected"},
		{"tools", "symbols"},
		{"tools", "read"},
		{"tools", "doc", "outline"},
		{"tools", "doc", "section", "file.md"},
	} {
		command := newCommand()
		command.Writer = &bytes.Buffer{}
		command.ErrWriter = &bytes.Buffer{}
		if err := command.Run(context.Background(), append([]string{"amux"}, args...)); err == nil {
			t.Errorf("accepted missing arguments for %q", args)
		}
	}
}

func TestToolsArtifactsRealGateway(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("AMUX_ARTIFACT_KEY", "key")
	t.Setenv("AMUX_GATEWAY_PROJECT", "demo")
	t.Setenv("AMUX_AGENT_SESSION_ID", "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa")
	t.Setenv("AMUX_AGENT_INSTANCE_ID", "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb")
	t.Setenv("AMUX_AGENT_PROVIDER", "codex")
	t.Setenv("AMUX_AGENT_OS", "linux")
	store, err := storage.Open(t.Context(), filepath.Join(t.TempDir(), "gateway.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err = store.InsertProject(t.Context(), storage.Project{Ident: "demo", ChannelName: "demo", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	handler, err := gateway.NewHandler(store, "key")
	if err != nil {
		t.Fatal(err)
	}
	defer handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())
	var calls atomic.Int32
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1); handler.ServeHTTP(w, r) }))
	defer host.Close()
	if err = config.SaveClient(filepath.Join(home, ".amux", "config.yaml"), config.Client{GatewayEndpoint: host.URL, APIKeyEnv: "AMUX_ARTIFACT_KEY"}); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	if err = os.WriteFile(filepath.Join(root, "manifest.json"), []byte(`{"title":"Design","large":9007199254740993,"items":[{"manifest_item_id":"one","title":"One"}]}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(root, "body.md"), []byte("comment body"), 0600); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) (string, error) {
		out, _, e := runTextCommand(t, append([]string{"tools", "--directory", root}, args...), "")
		return out, e
	}
	decode := func(out string, v any) {
		t.Helper()
		_, s, ok := strings.Cut(out, "data:\n")
		if !ok {
			t.Fatalf("missing data: %s", out)
		}
		if e := json.Unmarshal([]byte(s), v); e != nil {
			t.Fatal(e)
		}
	}
	out, err := run("specs", "import", "--body", "first body", "--label", "feature", "manifest.json")
	if err != nil {
		t.Fatalf("import %s: %v", out, err)
	}
	var created client.SpecImportData
	decode(out, &created)
	id, first := created.Artifact.ArtifactID, created.Version.ArtifactVersionID
	out, err = run("specs", "version", "--body", "second body", id, "manifest.json")
	if err != nil {
		t.Fatalf("version %s: %v", out, err)
	}
	var v storage.ArtifactVersion
	decode(out, &v)
	for _, tc := range []struct {
		args []string
		want string
	}{{[]string{"artifacts", "list", "--kind", "spec", "--label", "feature"}, id}, {[]string{"artifacts", "get", id}, "second body"}, {[]string{"artifacts", "versions", id}, first}, {[]string{"artifacts", "diff", id, first, v.ArtifactVersionID}, "second body"}, {[]string{"artifacts", "comments", id, "list"}, "(none)"}} {
		out, err = run(tc.args...)
		if err != nil || !strings.Contains(out, tc.want) {
			t.Fatalf("%v: %q %v", tc.args, out, err)
		}
	}
	out, err = run("artifacts", "get", id)
	if err != nil || !strings.Contains(out, "9007199254740993") {
		t.Fatalf("artifact numeric metadata %q: %v", out, err)
	}
	out, err = run("artifacts", "comments", id, "add", "--body-file", "body.md", "--idempotency-key", "comment-key")
	if err != nil {
		t.Fatalf("add %q: %v", out, err)
	}
	comments, err := store.ArtifactComments(t.Context(), "demo", id)
	if err != nil || len(comments) != 1 {
		t.Fatalf("comments %+v %v", comments, err)
	}
	commentID := comments[0].CommentID
	out, err = run("artifacts", "comments", id, "add", "--body-file", "body.md", "--idempotency-key", "comment-key")
	if err != nil || !strings.Contains(out, "replay: true") {
		t.Fatalf("replay %q: %v", out, err)
	}
	for _, action := range []string{"resolve", "reopen"} {
		out, err = run("artifacts", "comments", id, action, commentID, "--note", "reviewed")
		if err != nil {
			t.Fatalf("%s %q: %v", action, out, err)
		}
	}
	out, err = run("artifacts", "comment", id, "--body", "alias body")
	if err != nil {
		t.Fatalf("alias %q: %v", out, err)
	}
	out, err = run("artifacts", "comments", id, "list")
	if err != nil || !strings.Contains(out, "comment body") || !strings.Contains(out, "alias body") {
		t.Fatalf("comment list %q: %v", out, err)
	}
	before := calls.Load()
	for _, args := range [][]string{
		{"artifacts", "comments", id, "list", "--body", "x"},
		{"artifacts", "comments", id, "list", "--idempotency-key", "x"},
		{"artifacts", "comments", id, "resolve", commentID, "--body", "x"},
		{"artifacts", "comments", id, "reopen", commentID, "--target-kind", "artifact"},
		{"artifacts", "comments", id, "add", "--body", "x", "--note", "x"},
		{"artifacts", "comment", id, "--body", "x", "--note", "x"},
	} {
		if _, err = run(args...); err == nil || calls.Load() != before {
			t.Fatalf("invalid flags %v: %v, requests=%d", args, err, calls.Load()-before)
		}
	}
	if _, err = run("artifacts", "comment", "--project", "other", id, "--body", "x"); err == nil || calls.Load() != before {
		t.Fatalf("identity %v", err)
	}
}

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

func TestToolsDocumentVirtualAndPhysicalCheckoutSelection(t *testing.T) {
	home, main, task := t.TempDir(), t.TempDir(), filepath.Join(t.TempDir(), "task")
	const repository = "https://github.com/example/virtual"
	const initial = "fixture"
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("AMUX_BUNDLED_DIR", t.TempDir())
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(t.TempDir(), "missing"))
	if err := os.WriteFile(filepath.Join(main, "initial.txt"), []byte(initial), 0600); err != nil {
		t.Fatal(err)
	}
	var checkout tools.CheckoutTools
	if os.Getenv("AMUX_INTEGRATION") == "1" {
		toolsFixtureGit(t, main, "init", "-q")
		toolsFixtureGit(t, main, "config", "user.name", "Fixture")
		toolsFixtureGit(t, main, "config", "user.email", "fixture@example.invalid")
		toolsFixtureGit(t, main, "remote", "add", "origin", repository)
		toolsFixtureGit(t, main, "add", "initial.txt")
		toolsFixtureGit(t, main, "commit", "-qm", "fixture")
		toolsFixtureGit(t, main, "worktree", "add", "-qb", "task", task)
	} else {
		if err := os.Mkdir(task, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(task, "initial.txt"), []byte(initial), 0600); err != nil {
			t.Fatal(err)
		}
		checkout = fixtureCommandCheckout(t, repository, map[string]string{"initial.txt": initial}, main, task)
	}
	write := func(dir, name, title, body string) {
		t.Helper()
		target := filepath.Join(dir, ".agents", "knowledge")
		if err := os.MkdirAll(target, 0700); err != nil {
			t.Fatal(err)
		}
		text := "---\ntype: Guide\ntitle: " + title + "\n---\n# " + title + "\n\n## Details\n" + body + "\n"
		if err := os.WriteFile(filepath.Join(target, name), []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(main, "main.md", "Primary guide", "primary-only text")
	write(task, "task.md", "Task guide", "task-only text")
	write(main, "duplicate1.md", "Shared title", "one")
	write(main, "duplicate2.md", "Shared title", "two")
	if err := os.WriteFile(filepath.Join(main, "Primary guide"), []byte("# Physical file\nphysical-only text\n"), 0600); err != nil {
		t.Fatal(err)
	}
	run := func(dir string, args ...string) (string, error) {
		t.Helper()
		out, _, err := runTextCommandWithCheckout(t, append([]string{"tools", "--directory", dir}, args...), "", checkout)
		return out, err
	}
	// A real path wins even with --project and no gateway configuration.
	for _, args := range [][]string{{"read", "--project", "target", "Primary guide"}, {"doc", "outline", "--project", "target", "Primary guide"}, {"doc", "section", "--project", "target", "Primary guide", "Physical file"}} {
		out, err := run(main, args...)
		if err != nil || !strings.Contains(out, "Physical file") {
			t.Fatalf("physical %v: %q %v", args, out, err)
		}
	}
	if _, err := run(main, "read", "does-not-exist"); err == nil {
		t.Fatal("missing physical file accepted")
	}
	store, err := storage.Open(t.Context(), filepath.Join(t.TempDir(), "gateway.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	remote := "github.com/example/virtual"
	if err = store.InsertProject(t.Context(), storage.Project{Ident: "target", ChannelName: "target", Kind: "repo", CanonicalRemote: &remote}); err != nil {
		t.Fatal(err)
	}
	handler, err := gateway.NewHandler(store, "fixture-key")
	if err != nil {
		t.Fatal(err)
	}
	host := httptest.NewServer(handler)
	defer host.Close()
	defer handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())
	t.Setenv("AMUX_DOCUMENT_TEST_KEY", "fixture-key")
	if err = config.SaveClient(filepath.Join(home, ".amux/config.yaml"), config.Client{GatewayEndpoint: host.URL, APIKeyEnv: "AMUX_DOCUMENT_TEST_KEY"}); err != nil {
		t.Fatal(err)
	}
	uri := "okf://github.com/example/virtual/.agents/knowledge/main.md"
	for _, tc := range []struct {
		dir       string
		args      []string
		want, not string
	}{
		{main, []string{"read", "--project", "target", uri}, "primary-only text", "task-only text"},
		{main, []string{"read", "--project", "target", "--lines", "5:6", uri}, "# Primary guide", "task-only text"},
		{main, []string{"doc", "outline", "--project", "target", uri}, "## Details", "task-only text"},
		{main, []string{"doc", "section", "--project", "target", uri, "details"}, "primary-only text", "task-only text"},
		{task, []string{"read", "--project", "target", "Task guide"}, "task-only text", "primary-only text"},
	} {
		out, err := run(tc.dir, tc.args...)
		if err != nil || !strings.Contains(out, tc.want) || strings.Contains(out, tc.not) {
			t.Fatalf("%v: %q %v", tc.args, out, err)
		}
	}
	for _, tc := range []struct {
		dir  string
		args []string
	}{{task, []string{"read", "--project", "target", uri}}, {main, []string{"read", "--project", "target", "Shared title"}}, {main, []string{"doc", "outline", "--project", "target", "Missing resource"}}, {main, []string{"doc", "section", "--project", "target", uri, "Missing section"}}, {main, []string{"read", "--project", "unknown", uri}}} {
		if out, err := run(tc.dir, tc.args...); err == nil {
			t.Fatalf("accepted %v: %q", tc.args, out)
		}
	}
	command := newCommandWithCheckout(checkout)
	var output bytes.Buffer
	command.Writer = &output
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	err = command.Run(ctx, []string{"amux", "tools", "--directory", main, "read", "--project", "target", uri})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled command: %v", err)
	}
}

func TestToolsDocumentReferenceParity(t *testing.T) {
	binary := os.Getenv("AMUX_REFERENCE_AGENT_TOOLS")
	if binary == "" {
		t.Skip("AMUX_REFERENCE_AGENT_TOOLS not set")
	}
	binary, err := filepath.Abs(binary)
	if err != nil {
		t.Fatal(err)
	}
	home, root := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, "data"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "config"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, "cache"))
	t.Setenv("AGENT_TOOLS_STATE_DIR", filepath.Join(home, "state"))
	t.Setenv("AGENT_TOOLS_NO_UPDATE", "1")
	t.Setenv("AGENT_MEMORY_NO_UPDATE", "1")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(home, "missing"))
	toolsFixtureGit(t, root, "init", "-q")
	toolsFixtureGit(t, root, "config", "user.name", "Fixture")
	toolsFixtureGit(t, root, "config", "user.email", "fixture@example.invalid")
	toolsFixtureGit(t, root, "remote", "add", "origin", "https://github.com/example/virtual")
	path := filepath.Join(root, ".agents", "knowledge")
	if err = os.MkdirAll(path, 0700); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(path, "guide.md"), []byte("---\ntype: Guide\ntitle: Example guide\n---\n# Example guide\n\n## Details\nBody here.\n"), 0600); err != nil {
		t.Fatal(err)
	}
	toolsFixtureGit(t, root, "add", "-f", ".agents/knowledge/guide.md")
	toolsFixtureGit(t, root, "commit", "-qm", "fixture")
	reference := func(args ...string) string {
		t.Helper()
		cmd := exec.Command(binary, args...)
		cmd.Dir = root
		cmd.Env = os.Environ()
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("reference %v: %s %v", args, out, err)
		}
		return string(out)
	}
	reference("index")
	store, err := storage.Open(t.Context(), filepath.Join(t.TempDir(), "gateway.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	remote := "github.com/example/virtual"
	if err = store.InsertProject(t.Context(), storage.Project{Ident: "target", ChannelName: "target", Kind: "repo", CanonicalRemote: &remote}); err != nil {
		t.Fatal(err)
	}
	handler, err := gateway.NewHandler(store, "fixture-key")
	if err != nil {
		t.Fatal(err)
	}
	host := httptest.NewServer(handler)
	defer host.Close()
	defer handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())
	t.Setenv("AMUX_DOCUMENT_TEST_KEY", "fixture-key")
	if err = config.SaveClient(filepath.Join(home, ".amux/config.yaml"), config.Client{GatewayEndpoint: host.URL, APIKeyEnv: "AMUX_DOCUMENT_TEST_KEY"}); err != nil {
		t.Fatal(err)
	}
	uri := "okf://github.com/example/virtual/.agents/knowledge/guide.md"
	for _, tc := range []struct{ ref, args []string }{
		{[]string{"read", uri}, []string{"read", "--project", "target", uri}},
		{[]string{"read", uri, "--lines", "5:7"}, []string{"read", "--project", "target", "--lines", "5:7", uri}},
		{[]string{"doc", "outline", uri}, []string{"doc", "outline", "--project", "target", uri}},
		{[]string{"doc", "section", uri, "Details"}, []string{"doc", "section", "--project", "target", uri, "Details"}},
	} {
		want := reference(tc.ref...)
		out, stderr, err := runTextCommand(t, append([]string{"tools", "--directory", root}, tc.args...), "")
		if err != nil || stderr != "" || out != want {
			t.Fatalf("%v native=%q stderr=%q err=%v reference=%q", tc.args, out, stderr, err, want)
		}
	}
}

func TestToolsCodeGraphCommands(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		cmd := exec.CommandContext(ctx, "git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_AUTHOR_NAME=Fixture", "GIT_AUTHOR_EMAIL=fixture@example.invalid", "GIT_COMMITTER_NAME=Fixture", "GIT_COMMITTER_EMAIL=fixture@example.invalid")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %s %v", args, out, err)
		}
	}
	const origin = "https://github.com/example/demo"
	files := map[string]string{
		"main.go":    "package demo\nimport \"./helper\"\nfunc Foo() { Bar(); Missing() }\n",
		"helper.go":  "package demo\nfunc Bar() {}\n",
		"service.ts": "interface ITask {}\nclass Worker implements ITask {}\n",
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	var checkout tools.CheckoutTools
	if os.Getenv("AMUX_INTEGRATION") == "1" {
		git("init", "-q")
		git("remote", "add", "origin", origin)
		git("add", ".")
		git("commit", "-qm", "fixture")
	} else {
		checkout = fixtureCommandCheckout(t, origin, files, dir)
	}
	store, err := storage.Open(ctx, filepath.Join(t.TempDir(), "gateway.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	repository := "github.com/example/demo"
	if err := store.InsertProject(ctx, storage.Project{Ident: "demo", ChannelName: "demo", Kind: "repo", CanonicalRemote: &repository}); err != nil {
		t.Fatal(err)
	}
	handler, err := gateway.NewHandler(store, "fixture-secret")
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(handler)
	defer server.Close()
	defer handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("AMUX_GRAPH_TEST_KEY", "fixture-secret")
	if err := config.SaveClient(filepath.Join(home, ".amux", "config.yaml"), config.Client{GatewayEndpoint: server.URL, APIKeyEnv: "AMUX_GRAPH_TEST_KEY"}); err != nil {
		t.Fatal(err)
	}
	foo := "symbol://github.com/example/demo/main.go#Foo:fn"
	bar := "symbol://github.com/example/demo/helper.go#Bar:fn"
	task := "symbol://github.com/example/demo/service.ts#ITask:interface"
	file := "repo://github.com/example/demo/main.go"
	tests := []struct {
		name     string
		args     []string
		contains []string
		excludes []string
	}{
		{"refs default", []string{"refs", "--project", "demo", foo}, []string{"d1 out calls " + foo + " -> " + bar + " [resolved] main.go:3", "(1 unresolved references hidden; pass --all to include them)"}, []string{"-> ?Missing"}},
		{"refs all", []string{"refs", "--project", "demo", "--all", foo}, []string{"-> ?Missing [extracted] main.go:3", "-> " + bar + " [resolved]"}, nil},
		{"imports", []string{"imports", "--project", "demo", file}, []string{"d1 out imports " + file + " -> repo://github.com/example/demo/helper.go [resolved] main.go:2"}, nil},
		{"implementations", []string{"impls", "--project", "demo", task}, []string{"d1 in implements symbol://github.com/example/demo/service.ts#Worker:class -> " + task + " [resolved] service.ts:2"}, nil},
		{"graph incoming", []string{"graph", "--project", "demo", "--direction", "in", "--relation", "calls", bar}, []string{"d1 in calls " + foo + " -> " + bar + " [resolved]"}, nil},
		{"graph zero depth", []string{"graph", "--project", "demo", "--depth", "0", foo}, []string{"No matching relationships from " + foo}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			command := newCommandWithCheckout(checkout)
			var out bytes.Buffer
			command.Writer = &out
			command.ErrWriter = &bytes.Buffer{}
			args := append([]string{"amux", "tools", "--directory", dir}, tt.args...)
			if err := command.Run(ctx, args); err != nil {
				t.Fatal(err)
			}
			for _, want := range tt.contains {
				if !strings.Contains(out.String(), want) {
					t.Fatalf("output=%q missing=%q", out.String(), want)
				}
			}
			for _, absent := range tt.excludes {
				if strings.Contains(out.String(), absent) {
					t.Fatalf("output=%q contains=%q", out.String(), absent)
				}
			}
		})
	}
	for _, name := range []string{"graph", "refs", "imports", "impls"} {
		t.Run("validation/"+name, func(t *testing.T) {
			for _, args := range [][]string{{name, "--project=", foo}, {name, "--project", "demo"}, {name, "--project", "demo", foo, "extra"}} {
				command := newCommand()
				command.Writer = &bytes.Buffer{}
				command.ErrWriter = &bytes.Buffer{}
				if err := command.Run(ctx, append([]string{"amux", "tools", "--directory", dir}, args...)); err == nil {
					t.Fatalf("accepted arguments %q", args)
				}
			}
			command := newCommand()
			var output bytes.Buffer
			command.Writer = &output
			command.ErrWriter = &bytes.Buffer{}
			if err := command.Run(ctx, []string{"amux", "tools", name, "--help"}); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(output.String(), "current checkout resource URI") || !strings.Contains(output.String(), "omitted uses a fresh local snapshot") {
				t.Fatalf("help=%q", output.String())
			}
		})
	}
}

func TestToolsKnowledgeImportedAndAuthoredCLI(t *testing.T) {
	t.Setenv("AMUX_GATEWAY_PROJECT", "")
	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	if err := os.MkdirAll(repo, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", filepath.Join(root, "home"))
	t.Setenv("USERPROFILE", filepath.Join(root, "home"))
	t.Setenv("AMUX_BUNDLED_DIR", t.TempDir())
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(root, "no-git-config"))
	if err := os.MkdirAll(filepath.Join(repo, ".agents/knowledge"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".agents/knowledge/a.md"), []byte("---\ntype: Service\ntitle: Alpha service\n---\n# Alpha service\n[Beta](b.md)\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".agents/knowledge/b.md"), []byte("---\ntype: Service\ntitle: Beta service\n---\n# Beta service\n"), 0600); err != nil {
		t.Fatal(err)
	}
	const origin = "https://github.com/example/fixture"
	integration := os.Getenv("AMUX_INTEGRATION") == "1"
	var checkout tools.CheckoutTools
	if integration {
		toolsFixtureGit(t, repo, "init", "-q")
		toolsFixtureGit(t, repo, "config", "user.name", "Fixture")
		toolsFixtureGit(t, repo, "config", "user.email", "fixture@example.invalid")
		toolsFixtureGit(t, repo, "remote", "add", "origin", origin)
		toolsFixtureGit(t, repo, "add", ".")
		toolsFixtureGit(t, repo, "commit", "-qm", "fixture")
	} else {
		staged := map[string]string{}
		for _, name := range []string{".agents/knowledge/a.md", ".agents/knowledge/b.md"} {
			data, err := os.ReadFile(filepath.Join(repo, name))
			if err != nil {
				t.Fatal(err)
			}
			staged[name] = string(data)
		}
		checkout = fixtureCommandCheckout(t, origin, staged, repo)
	}
	run := func(args ...string) (string, error) {
		t.Helper()
		out, _, err := runTextCommandWithCheckout(t, append([]string{"tools", "--directory", repo, "knowledge"}, args...), "", checkout)
		return out, err
	}
	uri := "okf://source-project/guide"
	if integration {
		path := toolsLegacyExportFixture(t, filepath.Join(root, "source.sqlite"))
		db, err := sql.Open("sqlite", path)
		if err != nil {
			t.Fatal(err)
		}
		_, err = db.Exec(`UPDATE resources SET external_id='source-id',title='Imported service',kind='Service',origin_id='bundle' WHERE id=1; INSERT INTO edges(id,src_resource_id,dst_ref,relation,confidence,extractor,source_resource_id,source_version_id,content_hash) VALUES(21,1,'https://example.invalid/opaque','cites','extracted','okf/0.2',1,102,'edge-hash')`)
		if err != nil {
			t.Fatal(err)
		}
		if err = db.Close(); err != nil {
			t.Fatal(err)
		}
		source, err := tools.ReadKnowledgeSource(t.Context(), path)
		if err != nil {
			t.Fatal(err)
		}
		if err = tools.ImportKnowledgeGit(t.Context(), source, tools.KnowledgeGitImport{SourceNamespace: "agent-tools", SourceProject: "source-project", DestinationProject: "target", Checkout: repo, Directory: "knowledge/import"}); err != nil {
			t.Fatal(err)
		}

		out, err := run("--project", "target", "--import-directory", "knowledge/import", "get", uri)
		if err != nil || !strings.Contains(out, "uri: "+uri) || !strings.Contains(out, "current private body") {
			t.Fatalf("import get=%q %v", out, err)
		}
		out, err = run("--import-directory", "knowledge/import", "get", uri)
		if err != nil || !strings.Contains(out, "uri: "+uri) || !strings.Contains(out, "current private body") {
			t.Fatalf("local import get=%q %v", out, err)
		}
		out, err = run("--project", "target", "--import-directory", "knowledge/import", "graph", uri)
		if err != nil || !strings.Contains(out, "cites "+uri+" -> ?https://example.invalid/opaque") {
			t.Fatalf("import graph=%q %v", out, err)
		}
		out, err = run("--project", "target", "--import-directory", "knowledge/import", "graph", "--depth", "0", uri)
		if err != nil || !strings.Contains(out, "No matching relationships") {
			t.Fatalf("zero-depth graph=%q %v", out, err)
		}
		for _, args := range [][]string{{"--project", "wrong", "--import-directory", "knowledge/import", "get", uri}, {"--project", "target", "--import-directory", "knowledge/import", "get", "missing"}, {"--project", "target", "--import-directory", "../escape", "get", uri}, {"--project", "", "--import-directory", "knowledge/import", "get", uri}} {
			if out, err := run(args...); err == nil {
				t.Fatalf("accepted %v: %q", args, out)
			}
		}
		for _, args := range [][]string{{"--project", "target", "--import-directory", "knowledge/import", "graph", "--direction", "bad", uri}, {"--project", "target", "--import-directory", "knowledge/import", "graph", "--depth", "-1", uri}, {"--project", "target", "--import-directory", "knowledge/import", "get"}} {
			if out, err := run(args...); err == nil {
				t.Fatalf("accepted invalid args %v: %q", args, out)
			}
		}
	}
	store, err := storage.Open(t.Context(), filepath.Join(root, "gateway.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	remote := "github.com/example/fixture"
	if err = store.InsertProject(t.Context(), storage.Project{Ident: "target", ChannelName: "target", Kind: "repo", CanonicalRemote: &remote}); err != nil {
		t.Fatal(err)
	}
	handler, err := gateway.NewHandler(store, "fixture-key")
	if err != nil {
		t.Fatal(err)
	}
	host := httptest.NewServer(handler)
	defer host.Close()
	defer handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())
	t.Setenv("AMUX_KNOWLEDGE_TEST_KEY", "fixture-key")
	if err = config.SaveClient(filepath.Join(root, "home/.amux/config.yaml"), config.Client{GatewayEndpoint: host.URL, APIKeyEnv: "AMUX_KNOWLEDGE_TEST_KEY"}); err != nil {
		t.Fatal(err)
	}
	out, err := run("--project", "target", "get", "Alpha service")
	if err != nil || !strings.Contains(out, "uri: okf://") || !strings.Contains(out, "Alpha service") {
		t.Fatalf("authored get=%q %v", out, err)
	}
	if integration {
		out, err = run("--project", "target", "get", uri)
		if err != nil || !strings.Contains(out, "current private body") {
			t.Fatalf("composed imported get=%q %v", out, err)
		}
	}
	out, err = run("--project", "target", "graph", "Alpha service")
	if err != nil || !strings.Contains(out, "links_to") || !strings.Contains(out, "b.md") {
		t.Fatalf("authored graph=%q %v", out, err)
	}
	if out, err = run("--project", "target", "get", "absent resource"); err == nil {
		t.Fatalf("unknown authored resource accepted: %q", out)
	}
	// Without --project the bound worker and the registered checkout reach the
	// same gateway project as the explicit flag.
	// Each gateway read raises the access count, so compare without it.
	card := func(out string) string { return regexp.MustCompile(`accesses: \d+`).ReplaceAllString(out, "") }
	explicit, err := run("--project", "target", "get", "Alpha service")
	if err != nil || !strings.Contains(explicit, "accesses: ") {
		t.Fatalf("explicit get=%q %v", explicit, err)
	}
	t.Setenv("AMUX_GATEWAY_PROJECT", "target")
	if out, err = run("get", "Alpha service"); err != nil || out == explicit || card(out) != card(explicit) {
		t.Fatalf("bound worker get=%q %v", out, err)
	}
	t.Setenv("AMUX_GATEWAY_PROJECT", "unregistered")
	if out, err = run("get", "Alpha service"); err == nil {
		t.Fatalf("bound worker used a local snapshot: %q", out)
	}
	t.Setenv("AMUX_GATEWAY_PROJECT", "")
	if err = config.SaveClient(filepath.Join(root, "home/.amux/config.yaml"), config.Client{GatewayEndpoint: host.URL, APIKeyEnv: "AMUX_KNOWLEDGE_TEST_KEY", Projects: map[string]string{"target": repo}}); err != nil {
		t.Fatal(err)
	}
	t.Chdir(repo)
	if out, err = run("get", "Alpha service"); err != nil || out == explicit || card(out) != card(explicit) {
		t.Fatalf("registered checkout get=%q %v", out, err)
	}
}

func TestToolsLocalIndexAndSearchCLI(t *testing.T) {
	ctx := t.Context()
	home, root := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("AMUX_LOCAL_INDEX_KEY", "local-cli-key")
	if err := os.WriteFile(filepath.Join(root, "local.go"), []byte("package fixture\nfunc LocalNeedle() {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, ".agents", "knowledge"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".agents", "knowledge", "guide.md"), []byte("---\ntype: Guide\ntitle: Local guide\n---\n# Local guide\nfixture needle\n"), 0600); err != nil {
		t.Fatal(err)
	}
	store, err := storage.Open(ctx, filepath.Join(t.TempDir(), "gateway.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err = store.InsertProject(ctx, storage.Project{Ident: "local", ChannelName: "local", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	handler, err := gateway.NewHandler(store, "local-cli-key")
	if err != nil {
		t.Fatal(err)
	}
	host := httptest.NewServer(handler)
	defer host.Close()
	defer handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())
	if err = config.SaveClient(filepath.Join(home, ".amux", "config.yaml"), config.Client{GatewayEndpoint: host.URL, APIKeyEnv: "AMUX_LOCAL_INDEX_KEY"}); err != nil {
		t.Fatal(err)
	}
	var checkout tools.CheckoutTools
	if os.Getenv("AMUX_INTEGRATION") != "1" {
		checkout = fixtureCommandCheckout(t, "", nil)
	}
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"tools", "--directory", root, "index", "--project", "local"}, "Indexed 1 files"},
		{[]string{"tools", "--directory", root, "search", "--project", "local", "LocalNeedle"}, "LocalNeedle"},
		{[]string{"tools", "--directory", root, "search", "--project", "local", "--kind", "fn", "LocalNeedle"}, "LocalNeedle"},
		{[]string{"tools", "--directory", root, "search", "--project", "local", "--type", "knowledge", "--kind", "Guide", "fixture AND needle"}, "guide.md"},
		{[]string{"tools", "--directory", root, "search", "--project", "local", "--type", "all", "LocalNeedle"}, "symbol"},
		{[]string{"tools", "--directory", root, "find-files", "--extension", "go", "--limit", "1"}, "local.go"},
		{[]string{"tools", "--directory", root, "search", "--project", "local", "--type", "file", "local.go"}, "local.go"},
		{[]string{"tools", "--directory", root, "symbol", "--project", "local", "LocalNeedle"}, "func LocalNeedle()"},
	} {
		out, stderr, err := runTextCommandWithCheckout(t, tc.args, "", checkout)
		if err != nil || stderr != "" || !strings.Contains(out, tc.want) {
			t.Fatalf("%v stdout=%q stderr=%q err=%v", tc.args, out, stderr, err)
		}
	}
	out, stderr, err := runTextCommandWithCheckout(t, []string{"tools", "--directory", root, "search", "--project", "local", "--kind", "struct", "LocalNeedle"}, "", checkout)
	if err != nil || stderr != "" || out != "" {
		t.Fatalf("wrong kind stdout=%q stderr=%q err=%v", out, stderr, err)
	}
	out, stderr, err = runTextCommandWithCheckout(t, []string{"tools", "--directory", root, "search", "--project", "local", "--type", "knowledge", `"unfinished`}, "", checkout)
	if err == nil {
		t.Fatalf("invalid MATCH accepted: stdout=%q stderr=%q", out, stderr)
	}
	out, stderr, err = runTextCommandWithCheckout(t, []string{"tools", "--directory", root, "search", "--project", "local", "--type", "knowledge", "--limit", "0", "needle"}, "", checkout)
	if err != nil || stderr != "" || out != "" {
		t.Fatalf("zero knowledge limit stdout=%q stderr=%q err=%v", out, stderr, err)
	}
}

func TestToolsLocalCLIWithoutGatewayOrHelpers(t *testing.T) {
	t.Setenv("AMUX_GATEWAY_PROJECT", "")
	home, root, helpers := t.TempDir(), t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("AMUX_BUNDLED_DIR", helpers)
	marker := filepath.Join(t.TempDir(), "helper-ran")
	t.Setenv("AMUX_LOCAL_HELPER_MARKER", marker)
	if runtime.GOOS != "windows" {
		if err := os.WriteFile(filepath.Join(helpers, "agent-tools"), []byte("#!/bin/sh\nprintf ran > \"$AMUX_LOCAL_HELPER_MARKER\"\n"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	const origin = "https://github.com/example/demo"
	const initial = "package demo\nfunc Foo() { Bar() }\nfunc Bar() {}\n"
	if err := os.WriteFile(filepath.Join(root, "main.go"), []byte(initial), 0600); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(t.TempDir(), "other")
	var checkout tools.CheckoutTools
	if os.Getenv("AMUX_INTEGRATION") == "1" {
		toolsFixtureGit(t, root, "init", "-q")
		toolsFixtureGit(t, root, "config", "user.name", "Fixture")
		toolsFixtureGit(t, root, "config", "user.email", "fixture@example.invalid")
		toolsFixtureGit(t, root, "remote", "add", "origin", origin)
		toolsFixtureGit(t, root, "add", "main.go")
		toolsFixtureGit(t, root, "commit", "-qm", "fixture")
		toolsFixtureGit(t, root, "worktree", "add", "-q", "-b", "other", other)
	} else {
		if err := os.Mkdir(other, 0700); err != nil {
			t.Fatal(err)
		}
		checkout = fixtureCommandCheckout(t, origin, map[string]string{"main.go": initial}, root, other)
	}
	for _, tc := range []struct{ dir, title string }{{root, "Primary Guide"}, {other, "Other Guide"}} {
		dir := filepath.Join(tc.dir, ".agents/knowledge")
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "guide.md"), []byte("---\ntype: Guide\ntitle: "+tc.title+"\n---\n# "+tc.title+"\n\n## Steps\nlocal needle\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(other, "main.go"), []byte("package demo\nfunc OtherOnly() {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	run := func(dir string, args ...string) (string, error) {
		t.Helper()
		out, _, err := runTextCommandWithCheckout(t, append([]string{"tools", "--directory", dir}, args...), "", checkout)
		return out, err
	}
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"index"}, "local checkout"},
		{[]string{"search", "Foo"}, "Foo"},
		{[]string{"search", "--type", "file", "main"}, "main.go"},
		{[]string{"search", "--type", "knowledge", "needle"}, "guide.md"},
		{[]string{"search", "--type", "all", "Foo"}, "Foo"},
		{[]string{"symbol", "Foo"}, "func Foo"},
		{[]string{"graph", "symbol://github.com/example/demo/main.go#Foo:fn"}, "calls"},
		{[]string{"refs", "symbol://github.com/example/demo/main.go#Foo:fn"}, "calls"},
		{[]string{"imports", "symbol://github.com/example/demo/main.go#Foo:fn"}, "No matching"},
		{[]string{"impls", "symbol://github.com/example/demo/main.go#Foo:fn"}, "No inheritance"},
		{[]string{"knowledge", "get", "Primary Guide"}, "Primary Guide"},
		{[]string{"knowledge", "graph", "Primary Guide"}, "No matching"},
		{[]string{"read", "Primary Guide"}, "local needle"},
		{[]string{"doc", "outline", "Primary Guide"}, "Steps"},
		{[]string{"doc", "section", "Primary Guide", "Steps"}, "local needle"},
	} {
		out, err := run(root, tc.args...)
		if err != nil || !strings.Contains(out, tc.want) {
			t.Fatalf("%v=%q err=%v want=%q", tc.args, out, err, tc.want)
		}
	}
	out, err := run(other, "search", "OtherOnly")
	if err != nil || !strings.Contains(out, "OtherOnly") {
		t.Fatalf("other=%q %v", out, err)
	}
	out, err = run(other, "knowledge", "get", "Primary Guide")
	if err == nil {
		t.Fatalf("foreign guide leaked=%q", out)
	}
	if err := os.WriteFile(filepath.Join(root, "Primary Guide"), []byte("physical priority\n"), 0600); err != nil {
		t.Fatal(err)
	}
	out, err = run(root, "read", "Primary Guide")
	if err != nil || out != "physical priority\n" {
		t.Fatalf("physical=%q %v", out, err)
	}
	if err := os.WriteFile(filepath.Join(root, "main.go"), []byte("package demo\nfunc Changed() {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	out, err = run(root, "search", "Changed")
	if err != nil || !strings.Contains(out, "Changed") {
		t.Fatalf("edited=%q %v", out, err)
	}
	out, err = run(other, "search", "Changed")
	if err != nil || strings.Contains(out, "Changed") {
		t.Fatalf("foreign edit=%q %v", out, err)
	}
	for _, args := range [][]string{{"search", "--project=", "Changed"}, {"index", "--project="}, {"symbol", "--project=", "Changed"}, {"read", "--project=", "Primary Guide"}, {"graph", "--project=", "Changed"}, {"knowledge", "--project=", "get", "Primary Guide"}, {"okf", "export", "--project=", "--destination", "invalid"}, {"search", "--project", "bound", "Changed"}} {
		if out, err := run(root, args...); err == nil {
			t.Fatalf("accepted %v=%q", args, out)
		}
	}
	out, err = run(root, "okf", "export", "--destination", "output")
	if err != nil || !strings.Contains(out, "Exported") {
		t.Fatalf("local export=%q %v", out, err)
	}
	if _, err := os.Stat(filepath.Join(root, "output", "code", "main.go.md")); err != nil {
		t.Fatalf("synthesized export: %v", err)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("helper executed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(home, ".amux")); !os.IsNotExist(err) {
		t.Fatalf("gateway config created: %v", err)
	}
}

func TestToolsLocalCLINoGitOrConfiguration(t *testing.T) {
	t.Setenv("AMUX_GATEWAY_PROJECT", "")
	home, root := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("AMUX_BUNDLED_DIR", t.TempDir())
	if err := os.WriteFile(filepath.Join(root, "plain.go"), []byte("package local\nfunc LocalOnly() {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, ".agents/knowledge"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".agents/knowledge/local.md"), []byte("---\ntype: Guide\ntitle: Local manual\n---\n# Local manual\n"), 0600); err != nil {
		t.Fatal(err)
	}
	var checkout tools.CheckoutTools
	if os.Getenv("AMUX_INTEGRATION") != "1" {
		checkout = fixtureCommandCheckout(t, "", nil)
	}
	for _, tc := range []struct {
		args []string
		want string
	}{{[]string{"search", "LocalOnly"}, "LocalOnly"}, {[]string{"knowledge", "get", "Local manual"}, "Local manual"}, {[]string{"read", "Local manual"}, "# Local manual"}} {
		out, _, err := runTextCommandWithCheckout(t, append([]string{"tools", "--directory", root}, tc.args...), "", checkout)
		if err != nil || !strings.Contains(out, tc.want) {
			t.Fatalf("%v=%q err=%v", tc.args, out, err)
		}
	}
}

func TestToolsOKFExportCLIPrivateGateway(t *testing.T) {
	ctx := t.Context()
	home, root := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("AMUX_EXPORT_KEY", "private-key")
	if err := os.WriteFile(filepath.Join(root, "service.go"), []byte("package fixture\nfunc Exported() {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	store, err := storage.Open(ctx, filepath.Join(t.TempDir(), "gateway.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.InsertProject(ctx, storage.Project{Ident: "local", ChannelName: "local", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	handler, err := gateway.NewHandler(store, "private-key")
	if err != nil {
		t.Fatal(err)
	}
	host := httptest.NewServer(handler)
	defer host.Close()
	defer handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())
	if err := config.SaveClient(filepath.Join(home, ".amux/config.yaml"), config.Client{GatewayEndpoint: host.URL, APIKeyEnv: "AMUX_EXPORT_KEY"}); err != nil {
		t.Fatal(err)
	}
	args := []string{"tools", "--directory", root, "okf", "export", "--project", "local", "--destination", "export", "--with-index"}
	var checkout tools.CheckoutTools
	if os.Getenv("AMUX_INTEGRATION") != "1" {
		checkout = fixtureCommandCheckout(t, "", nil)
	}
	out, stderr, err := runTextCommandWithCheckout(t, args, "", checkout)
	if err != nil || stderr != "" || !strings.Contains(out, "Exported 2 concepts") {
		t.Fatalf("out=%q stderr=%q err=%v", out, stderr, err)
	}
	for _, name := range []string{"index.md", "code/service.go.md"} {
		if _, err := os.Stat(filepath.Join(root, "export", filepath.FromSlash(name))); err != nil {
			t.Fatal(err)
		}
	}
}

func TestToolsOKFExportCLIBundleOffline(t *testing.T) {
	home, root := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	if err := os.Mkdir(filepath.Join(root, "bundle"), 0700); err != nil {
		t.Fatal(err)
	}
	doc := "---\ntype: Guide\ntitle: Offline\n---\nbody\n"
	if err := os.WriteFile(filepath.Join(root, "bundle", "guide.md"), []byte(doc), 0600); err != nil {
		t.Fatal(err)
	}
	args := []string{"tools", "--directory", root, "okf", "export", "bundle", "--destination", "out"}
	out, stderr, err := runTextCommand(t, args, "")
	if err != nil || stderr != "" || !strings.Contains(out, "Exported 1 concepts") {
		t.Fatalf("out=%q stderr=%q err=%v", out, stderr, err)
	}
	if _, err := os.Stat(filepath.Join(root, "out", "guide.md")); err != nil {
		t.Fatal(err)
	}
}

func TestToolsOKFImportCLIPrivateGateway(t *testing.T) {
	ctx := t.Context()
	home, root, source := t.TempDir(), t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("AMUX_IMPORT_KEY", "private-key")
	const origin = "https://github.com/example/demo"
	if err := os.WriteFile(filepath.Join(root, "seed"), []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	var checkout tools.CheckoutTools
	if os.Getenv("AMUX_INTEGRATION") == "1" {
		toolsFixtureGit(t, root, "init", "-q")
		toolsFixtureGit(t, root, "config", "user.name", "Fixture")
		toolsFixtureGit(t, root, "config", "user.email", "fixture@example.invalid")
		toolsFixtureGit(t, root, "remote", "add", "origin", origin)
		toolsFixtureGit(t, root, "add", "seed")
		toolsFixtureGit(t, root, "commit", "-qm", "fixture")
	} else {
		checkout = fixtureCommandCheckout(t, origin, map[string]string{"seed": "fixture"}, root)
		checkout.CheckIgnored = func(ctx context.Context, directory string, paths []string) error {
			want, err := projectid.CanonicalDirectory(root)
			if err != nil {
				return err
			}
			if directory != want || !slices.Equal(paths, []string{filepath.Join(".agents", "knowledge", "guide.md")}) {
				return fmt.Errorf("unexpected ignored-path check in %q: %q", directory, paths)
			}
			return ctx.Err()
		}
	}
	document := "---\ntype: Guide\ntitle: Imported CLI\nx-exact: 9007199254740993\n---\n# Imported CLI\n"
	if err := os.WriteFile(filepath.Join(source, "guide.md"), []byte(document), 0600); err != nil {
		t.Fatal(err)
	}
	store, err := storage.Open(ctx, filepath.Join(t.TempDir(), "gateway.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	remote := "github.com/example/demo"
	if err := store.InsertProject(ctx, storage.Project{Ident: "demo", ChannelName: "demo", Kind: "repo", CanonicalRemote: &remote}); err != nil {
		t.Fatal(err)
	}
	handler, err := gateway.NewHandler(store, "private-key")
	if err != nil {
		t.Fatal(err)
	}
	var mutations atomic.Int64
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			mutations.Add(1)
		}
		handler.ServeHTTP(w, r)
	}))
	defer host.Close()
	defer handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())
	if err := config.SaveClient(filepath.Join(home, ".amux/config.yaml"), config.Client{GatewayEndpoint: host.URL, APIKeyEnv: "AMUX_IMPORT_KEY"}); err != nil {
		t.Fatal(err)
	}
	args := []string{"tools", "--directory", root, "okf", "import", "--project", "demo", source}
	out, stderr, err := runTextCommandWithCheckout(t, args, "", checkout)
	if err != nil || stderr != "" || !strings.Contains(out, "okf://github.com/example/demo/.agents/knowledge/guide.md") || mutations.Load() != 0 {
		t.Fatalf("preview=%q stderr=%q err=%v writes=%d", out, stderr, err, mutations.Load())
	}
	if _, err := os.Stat(filepath.Join(root, ".agents")); !os.IsNotExist(err) {
		t.Fatalf("preview created files: %v", err)
	}
	args = append(args, "--apply")
	out, stderr, err = runTextCommandWithCheckout(t, args, "", checkout)
	if err != nil || stderr != "" || !strings.Contains(out, "Imported 1 concepts") || mutations.Load() != 0 {
		t.Fatalf("apply=%q stderr=%q err=%v writes=%d", out, stderr, err, mutations.Load())
	}
	data, err := os.ReadFile(filepath.Join(root, ".agents/knowledge/guide.md"))
	if err != nil || string(data) != document {
		t.Fatalf("document=%q err=%v", data, err)
	}
}

func TestToolsOKFValidateWithoutGateway(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "note.md"), []byte("---\ntype: Service\n---\n# Note\n"), 0600); err != nil {
		t.Fatal(err)
	}
	stdout, stderr, err := runTextCommand(t, []string{"tools", "--directory", root, "okf", "validate", "."}, "")
	if err != nil || stderr != "" || stdout != "OKF 0.2: 1 concepts, 0 diagnostics\n" {
		t.Fatalf("stdout=%q stderr=%q err=%v", stdout, stderr, err)
	}
	stdout, stderr, err = runTextCommand(t, []string{"tools", "--directory", root, "okf", "validate", ""}, "")
	if code, ok := textExitCode(err); !ok || code != 2 || stdout != "" || !strings.Contains(stderr, "OKF bundle path is required") {
		t.Fatalf("empty path stdout=%q stderr=%q err=%v", stdout, stderr, err)
	}
	if err := os.WriteFile(filepath.Join(root, "note.md"), []byte("invalid"), 0600); err != nil {
		t.Fatal(err)
	}
	stdout, stderr, err = runTextCommand(t, []string{"tools", "--directory", root, "okf", "validate", "."}, "")
	if code, ok := textExitCode(err); !ok || code != 2 || stdout != "" || !strings.Contains(stderr, "invalid OKF bundle: OKF concept must begin with YAML frontmatter") {
		t.Fatalf("invalid stdout=%q stderr=%q err=%v", stdout, stderr, err)
	}
}

func TestToolsPatternCatalogRealGateway(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("AMUX_PATTERN_KEY", "fixture-key")
	t.Setenv("AMUX_GATEWAY_PROJECT", "demo")
	t.Setenv("AMUX_AGENT_SESSION_ID", "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa")
	t.Setenv("AMUX_AGENT_INSTANCE_ID", "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb")
	t.Setenv("AMUX_AGENT_PROVIDER", "codex")
	t.Setenv("AMUX_AGENT_OS", "linux")
	store, err := storage.Open(t.Context(), filepath.Join(t.TempDir(), "gateway.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err = store.InsertProject(t.Context(), storage.Project{Ident: "demo", ChannelName: "demo", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	handler, err := gateway.NewHandler(store, "fixture-key")
	if err != nil {
		t.Fatal(err)
	}
	defer handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())
	var calls atomic.Int32
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1); handler.ServeHTTP(w, r) }))
	defer host.Close()
	if err = config.SaveClient(filepath.Join(home, ".amux", "config.yaml"), config.Client{GatewayEndpoint: host.URL, APIKeyEnv: "AMUX_PATTERN_KEY"}); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	if err = os.WriteFile(filepath.Join(root, "body.md"), []byte("pattern body"), 0600); err != nil {
		t.Fatal(err)
	}
	body := "body.md"
	if runtime.GOOS != "windows" {
		if err = os.Mkdir(filepath.Join(root, "child"), 0700); err != nil {
			t.Fatal(err)
		}
		if err = os.Symlink(filepath.Join(root, "child"), filepath.Join(root, "link")); err != nil {
			t.Fatal(err)
		}
		body = "link/../body.md"
	}
	run := func(args ...string) (string, error) {
		out, _, e := runTextCommand(t, append([]string{"tools", "--directory", root, "patterns"}, args...), "")
		return out, e
	}
	out, err := run("create", "--title", "Pattern One", "--slug", "pattern-one", "--body-file", body, "--version", "latest", "--label", "go", "--category", "design")
	if err != nil {
		t.Fatalf("create %q: %v", out, err)
	}
	pattern, err := store.GetPattern(t.Context(), "pattern-one")
	if err != nil || pattern == nil || pattern.Author != "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa" {
		t.Fatalf("stored pattern %+v %v", pattern, err)
	}
	if out, err = run("create", "--title", "Draft Example", "--slug", "draft-example", "--body-file", body); err != nil {
		t.Fatalf("create default pattern %q: %v", out, err)
	}
	draft, err := store.GetPattern(t.Context(), "draft-example")
	if err != nil || draft == nil || draft.Version != "draft" || draft.State != "active" {
		t.Fatalf("default pattern %+v: %v", draft, err)
	}
	out, err = run("list")
	if err != nil || strings.Contains(out, "Draft Example") {
		t.Fatalf("default list %q: %v", out, err)
	}
	out, err = run("search", "Draft Example")
	if err != nil || !strings.Contains(out, "Draft Example") {
		t.Fatalf("unfiltered search %q: %v", out, err)
	}
	for _, args := range [][]string{{"list", "--category", "design"}, {"search", "Pattern", "--label", "go", "--category", "design"}, {"get", "pattern-one"}} {
		out, err = run(args...)
		if err != nil || !strings.Contains(out, "Pattern One") {
			t.Fatalf("%v: %q %v", args, out, err)
		}
	}
	out, err = run("update", "--title", "Revised", "pattern-one")
	if err != nil || !strings.Contains(out, "updated pattern") {
		t.Fatalf("update %q: %v", out, err)
	}
	updated, err := store.GetPattern(t.Context(), "pattern-one")
	if err != nil || updated.Body != "pattern body" || len(updated.Labels) != 2 {
		t.Fatalf("update preserved fields %+v: %v", updated, err)
	}
	for i := 0; i < 2; i++ {
		if out, err = run("comment", "pattern-one", "same message"); err != nil {
			t.Fatalf("comment %q: %v", out, err)
		}
	}
	out, err = run("comments", "pattern-one")
	if err != nil || strings.Count(out, "same message") != 2 {
		t.Fatalf("comments %q: %v", out, err)
	}
	before := calls.Load()
	if _, err = run("get", "--agent-id", "cccccccc-cccc-4ccc-8ccc-cccccccccccc", "pattern-one"); err == nil || calls.Load() != before {
		t.Fatalf("identity mismatch %v calls %d", err, calls.Load()-before)
	}
	if _, err = run("create", "--title", "x", "--body-file", "missing"); err == nil || calls.Load() != before {
		t.Fatalf("missing body %v calls %d", err, calls.Load()-before)
	}
	t.Setenv("AMUX_PATTERN_KEY", "wrong-key")
	if _, err = run("get", "pattern-one"); err == nil || !strings.Contains(err.Error(), "401") {
		t.Fatalf("invalid gateway credentials: %v", err)
	}
	t.Setenv("AMUX_PATTERN_KEY", "fixture-key")
	out, err = run("delete", "pattern-one")
	if err != nil || !strings.Contains(out, "deleted pattern pattern-one") {
		t.Fatalf("delete %q: %v", out, err)
	}
	out, err = run("list")
	if err != nil || out != "(no patterns)\n" {
		t.Fatalf("empty list %q: %v", out, err)
	}
}

func TestStandalonePatternCommandsRealGateway(t *testing.T) {
	clearWorkerBinding(t)
	const boundSession, boundInstance, boundConversation = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb", "cccccccc-cccc-4ccc-8ccc-cccccccccccc"
	var bound atomic.Bool
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("AMUX_PATTERN_CLI_KEY", "private-key")
	store, err := storage.Open(t.Context(), filepath.Join(t.TempDir(), "gateway.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	handler, err := gateway.NewHandler(store, "private-key")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())
	})
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer private-key" {
			t.Error("missing gateway credential")
		}
		for name, value := range map[string]string{
			"X-Agent-Id": boundSession, "X-Agent-Session-Id": boundSession, "X-Agent-Instance-Id": boundInstance,
			"X-Agent-Provider": "claude", "X-Agent-OS": "linux", "X-Agent-Conversation-Id": boundConversation,
		} {
			if !bound.Load() {
				value = ""
			}
			if r.Header.Get(name) != value {
				t.Errorf("%s = %q, want %q", name, r.Header.Get(name), value)
			}
		}
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(host.Close)
	path, err := config.DefaultClientPath()
	if err != nil {
		t.Fatal(err)
	}
	if err = config.SaveClient(path, config.Client{GatewayEndpoint: host.URL, APIKeyEnv: "AMUX_PATTERN_CLI_KEY"}); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	input := `{"patterns":[{"title":"Authored","slug":"authored","body":"one","author":"local author"},{"title":"Default","slug":"default","body":"two"}]}`
	if err = os.WriteFile(filepath.Join(dir, "catalog.json"), []byte(input), 0600); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) (string, error) {
		return runMemoryCLI(t.Context(), append([]string{"tools", "--directory", dir, "patterns"}, args...)...)
	}
	output, err := run("publish", "--file", "catalog.json")
	var result tools.PatternPublishResult
	if err != nil || json.Unmarshal([]byte(output), &result) != nil || result.Created != 2 || result.Items[0].Pattern.Author != "local author" || result.Items[1].Pattern.Author != "user" {
		t.Fatalf("publish=%q %v", output, err)
	}
	output, err = run("publish", "--file", "catalog.json")
	if err != nil || json.Unmarshal([]byte(output), &result) != nil || result.Updated != 2 {
		t.Fatalf("update=%q %v", output, err)
	}
	output, err = run("use", "--path", `src\main.go`, "authored")
	var usage tools.PatternUsage
	if err != nil || json.Unmarshal([]byte(output), &usage) != nil || usage.ID != result.Items[0].Pattern.ID || len(usage.Paths) != 1 || usage.Paths[0] != "src/main.go" {
		t.Fatalf("use=%q %v", output, err)
	}
	output, err = run("check")
	var checks []tools.PatternCheck
	if err != nil || json.Unmarshal([]byte(output), &checks) != nil || len(checks) != 1 || checks[0].Usage.ID != usage.ID || checks[0].Status != "active" {
		t.Fatalf("check=%q %v", output, err)
	}
	if _, err = run("use"); err == nil {
		t.Fatal("missing pattern id accepted")
	}
	partial := `[{"title":"Confirmed","slug":"confirmed","body":"ok"},{"title":"Rejected","slug":"rejected","body":"bad","version":"invalid"}]`
	if err = os.WriteFile(filepath.Join(dir, "partial.json"), []byte(partial), 0600); err != nil {
		t.Fatal(err)
	}
	output, err = run("publish", "--file", "partial.json")
	if err == nil || json.Unmarshal([]byte(output), &result) != nil || result.Created != 1 || !strings.Contains(err.Error(), "inspect") {
		t.Fatalf("partial=%q %v", output, err)
	}

	// A bound worker carries its complete caller, conversation included, on
	// every pattern request, and authors what it publishes.
	for key, value := range map[string]string{
		"AMUX_AGENT_SESSION_ID": boundSession, "AMUX_AGENT_INSTANCE_ID": boundInstance, "AMUX_AGENT_PROVIDER": "claude",
		"AMUX_AGENT_OS": "linux", "AMUX_AGENT_CONVERSATION_ID": boundConversation,
	} {
		t.Setenv(key, value)
	}
	bound.Store(true)
	if err = os.WriteFile(filepath.Join(dir, "bound.json"), []byte(`[{"title":"Bound","slug":"bound","body":"three"}]`), 0600); err != nil {
		t.Fatal(err)
	}
	output, err = run("publish", "--file", "bound.json")
	if err != nil || json.Unmarshal([]byte(output), &result) != nil || result.Created != 1 || result.Items[0].Pattern.Author != boundSession {
		t.Fatalf("bound publish=%q %v", output, err)
	}
	if _, err = run("use", "bound"); err != nil {
		t.Fatalf("bound use: %v", err)
	}
	if _, err = run("check"); err != nil {
		t.Fatalf("bound check: %v", err)
	}
}

func TestToolsPatternsOfflineCommands(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "pattern.yaml"), []byte("title: Example\nbody: text\ncategories: [local]\n"), 0600); err != nil {
		t.Fatal(err)
	}
	output, err := runMemoryCLI(t.Context(), "tools", "--directory", dir, "patterns", "validate", "--file", "pattern.yaml")
	if err != nil || output != "valid pattern publish file: 1 pattern(s)\n" {
		t.Fatalf("validate=%q %v", output, err)
	}
	output, err = runMemoryCLI(t.Context(), "tools", "--directory", dir, "patterns", "preview", "--file", "pattern.yaml", "--title", "New", "--category", "other")
	if err != nil || !strings.Contains(output, `"title": "New"`) || !strings.Contains(output, `"other"`) {
		t.Fatalf("preview=%q %v", output, err)
	}
}

func TestToolsReviewsRealGateway(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("AMUX_REVIEWS_KEY", "fixture-key")
	t.Setenv("AMUX_GATEWAY_PROJECT", "demo")
	t.Setenv("AMUX_AGENT_SESSION_ID", "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa")
	t.Setenv("AMUX_AGENT_INSTANCE_ID", "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb")
	t.Setenv("AMUX_AGENT_PROVIDER", "codex")
	t.Setenv("AMUX_AGENT_OS", "linux")
	store, err := storage.Open(t.Context(), filepath.Join(t.TempDir(), "gateway.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err = store.InsertProject(t.Context(), storage.Project{Ident: "demo", ChannelName: "demo", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	handler, err := gateway.NewHandler(store, "fixture-key")
	if err != nil {
		t.Fatal(err)
	}
	defer handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())
	var calls atomic.Int32
	var malformed atomic.Bool
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if malformed.Load() {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":{},"provenance":{}}`))
			return
		}
		handler.ServeHTTP(w, r)
	}))
	defer host.Close()
	if err = config.SaveClient(filepath.Join(home, ".amux", "config.yaml"), config.Client{GatewayEndpoint: host.URL, APIKeyEnv: "AMUX_REVIEWS_KEY"}); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	if err = os.WriteFile(filepath.Join(root, "body.md"), []byte("# Design"), 0600); err != nil {
		t.Fatal(err)
	}
	bodyPath := "body.md"
	if runtime.GOOS != "windows" {
		if err := os.Mkdir(filepath.Join(root, "child"), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(root, "child"), filepath.Join(root, "link")); err != nil {
			t.Fatal(err)
		}
		bodyPath = "link/../body.md"
	}
	run := func(args ...string) (string, error) {
		out, _, e := runTextCommand(t, append([]string{"tools", "--directory", root, "reviews"}, args...), "")
		return out, e
	}
	decode := func(out string, v any) {
		t.Helper()
		_, raw, ok := strings.Cut(out, "data:\n")
		if !ok {
			t.Fatalf("missing data: %s", out)
		}
		if e := json.Unmarshal([]byte(raw), v); e != nil {
			t.Fatal(e)
		}
	}
	out, err := run("create", "--title", "Review", "--body-file", bodyPath, "--actor-display-name", "Reviewer", "--idempotency-key", "create")
	if err != nil {
		t.Fatalf("create %s: %v", out, err)
	}
	var created client.ReviewCreated
	decode(out, &created)
	if created.Version == nil || !strings.Contains(out, `"display_name":"Reviewer"`) {
		t.Fatalf("create %s", out)
	}
	firstCreate, err := run("create", "--title", "No body", "--idempotency-key", "no-dedup")
	if err != nil {
		t.Fatal(err)
	}
	secondCreate, err := run("create", "--title", "No body", "--idempotency-key", "no-dedup")
	if err != nil {
		t.Fatal(err)
	}
	var firstEmpty, secondEmpty client.ReviewCreated
	decode(firstCreate, &firstEmpty)
	decode(secondCreate, &secondEmpty)
	if firstEmpty.Version != nil || secondEmpty.Version != nil || firstEmpty.Artifact.ArtifactID == secondEmpty.Artifact.ArtifactID {
		t.Fatalf("create unexpectedly reused or created version: %+v %+v", firstEmpty, secondEmpty)
	}
	id, version := created.Artifact.ArtifactID, created.Version.ArtifactVersionID
	out, err = run("start-round", "--source-artifact-version-id", version, "--round-id", "round-a", "--read-set", `{"large":9007199254740993}`, id)
	if err != nil {
		t.Fatalf("round %s: %v", out, err)
	}
	var round client.ReviewRound
	decode(out, &round)
	runID := round.WorkflowRun.WorkflowRunID
	out, err = run("contribute", "--phase", "pass_1", "--body", "Review text", "--idempotency-key", "pass", id, runID)
	if err != nil {
		t.Fatalf("contribute %s: %v", out, err)
	}
	var contribution storage.ArtifactContribution
	decode(out, &contribution)
	for _, input := range []string{`["alpha",9007199254740993]`, `9007199254740993`, `null`} {
		out, err = run("contribute", "--phase", "pass_1", "--body", "value", "--read-set", input, id, runID)
		if err != nil {
			t.Fatalf("read-set %s: %s: %v", input, out, err)
		}
		var record storage.ArtifactContribution
		decode(out, &record)
		var compact bytes.Buffer
		if err := json.Compact(&compact, record.ReadSet); err != nil {
			t.Fatal(err)
		}
		if input != "null" && compact.String() != input {
			t.Fatalf("read-set %s changed to %s", input, record.ReadSet)
		}
		if input == "null" && !strings.Contains(string(record.ReadSet), version) {
			t.Fatalf("null read-set did not use gateway default: %s", record.ReadSet)
		}
	}
	readset := fmt.Sprintf(`{"contributions":[%q],"large":9007199254740993}`, contribution.ContributionID)
	if err = os.WriteFile(filepath.Join(root, "set.json"), []byte(readset), 0600); err != nil {
		t.Fatal(err)
	}
	out, err = run("contributions", "--round-id", "round-a", id)
	if err != nil || !strings.Contains(out, contribution.ContributionID) {
		t.Fatalf("list %s: %v", out, err)
	}
	out, err = run("synthesize", "--body", "Synthesis", "--read-set-file", "set.json", "--no-create-version", id, runID)
	if err != nil {
		t.Fatalf("synthesis %s: %v", out, err)
	}
	var synthesis client.ReviewSynthesis
	decode(out, &synthesis)
	if synthesis.Version != nil || !strings.Contains(out, "9007199254740993") {
		t.Fatalf("synthesis %s", out)
	}
	out, err = run("state", "--review-state", "accepted", "--idempotency-key", "state", id)
	if err != nil {
		t.Fatalf("state %s: %v", out, err)
	}
	out, err = run("state", "--review-state", "rejected", "--idempotency-key", "state", id)
	if err != nil {
		t.Fatalf("state key reuse %s: %v", out, err)
	}
	current, err := store.Artifact(t.Context(), "demo", id)
	if err != nil || current.ReviewState != "rejected" {
		t.Fatalf("state key reuse: %+v %v", current, err)
	}
	before := calls.Load()
	for _, args := range [][]string{{"create", "--title", "x", "--body", ""}, {"create", "--title", "x", "--body", "x", "--body-file", "body.md"}, {"start-round", "--source-artifact-version-id", version, "--read-set", "[", id}, {"synthesize", "--body", "x", id, runID}, {"synthesize", "--body", "x", "--read-set", "{}", "--read-set-file", "set.json", id, runID}, {"state", "--project", "other", "--review-state", "approved", id}, {"state", "--agent-id", "cccccccc-cccc-4ccc-8ccc-cccccccccccc", "--review-state", "approved", id}} {
		if _, e := run(args...); e == nil {
			t.Fatalf("accepted invalid args %v", args)
		}
	}
	if calls.Load() != before {
		t.Fatal("invalid request reached gateway")
	}
	malformed.Store(true)
	before = calls.Load()
	if _, err = run("create", "--title", "uncertain"); err == nil || !strings.Contains(err.Error(), "uncertain") || calls.Load() != before+1 {
		t.Fatalf("malformed receipt: %v, calls=%d", err, calls.Load()-before)
	}
}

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

func TestSplitToolsShortValues(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"amux tools grep -C1 needle", "amux tools grep -C 1 needle"},
		{"amux tools grep -iC1 needle", "amux tools grep -iC 1 needle"},
		{"amux tools grep -il needle", "amux tools grep -il needle"},
		{"amux tools refs -l5 Area", "amux tools refs -l 5 Area"},
		{"amux tools tree -d1 -m5", "amux tools tree -d 1 -m 5"},
		{"amux tools graph -dout -D2 Area", "amux tools graph -d out -D 2 Area"},
		{"amux tools symbol -fshape.go Area", "amux tools symbol -f shape.go Area"},
		{"amux tools tree -depth 2", "amux tools tree -depth 2"},
		{"amux tools sed -n 5,10p file", "amux tools sed -n 5,10p file"},
		{"amux tools sed --replace -C1 --regex a file", "amux tools sed --replace -C1 --regex a file"},
		{"amux tools grep -- -C1", "amux tools grep -- -C1"},
		{"amux tools grep -Z1 needle", "amux tools grep -Z1 needle"},
		{"amux memory search -l5 query", "amux memory search -l5 query"},
	} {
		got := splitToolsShortValues(newCommand(), strings.Fields(tc.in))
		if !slices.Equal(got, strings.Fields(tc.want)) {
			t.Errorf("%q: got %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestToolsSpecsRealGateway(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("AMUX_SPECS_KEY", "fixture-key")
	t.Setenv("AMUX_GATEWAY_PROJECT", "demo")
	t.Setenv("AMUX_AGENT_SESSION_ID", "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa")
	t.Setenv("AMUX_AGENT_INSTANCE_ID", "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb")
	t.Setenv("AMUX_AGENT_PROVIDER", "codex")
	t.Setenv("AMUX_AGENT_OS", "linux")
	store, err := storage.Open(t.Context(), filepath.Join(t.TempDir(), "gateway.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err = store.InsertProject(t.Context(), storage.Project{Ident: "demo", ChannelName: "demo", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	handler, err := gateway.NewHandler(store, "fixture-key")
	if err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1); handler.ServeHTTP(w, r) }))
	defer host.Close()
	defer handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())
	if err = config.SaveClient(filepath.Join(home, ".amux", "config.yaml"), config.Client{GatewayEndpoint: host.URL, APIKeyEnv: "AMUX_SPECS_KEY"}); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	anchor := filepath.Join(root, "anchor")
	bundle := filepath.Join(anchor, "bundle")
	if err = os.MkdirAll(filepath.Join(anchor, "child"), 0700); err != nil {
		t.Fatal(err)
	}
	if err = os.Mkdir(bundle, 0700); err != nil {
		t.Fatal(err)
	}
	manifest := `{"metadata":{"title":"Feature"},"large":9007199254740993,"items":[{"manifest_item_id":"item-1","title":"One","spec_file":"one.md"}]}`
	for name, body := range map[string]string{"manifest.json": manifest, "one.md": "file content"} {
		if err = os.WriteFile(filepath.Join(bundle, name), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err = os.WriteFile(filepath.Join(anchor, "body.md"), []byte("override body"), 0600); err != nil {
		t.Fatal(err)
	}
	source := filepath.Join("anchor", "bundle")
	if runtime.GOOS != "windows" {
		if err = os.Symlink(filepath.Join(anchor, "child"), filepath.Join(root, "link")); err != nil {
			t.Fatal(err)
		}
		source = "link/../bundle"
	}
	run := func(args ...string) (string, error) {
		out, _, e := runTextCommand(t, append([]string{"tools", "--directory", root, "specs"}, args...), "")
		return out, e
	}
	data := func(output string, target any) {
		t.Helper()
		_, body, ok := strings.Cut(output, "data:\n")
		if !ok {
			t.Fatalf("missing data: %q", output)
		}
		if err := json.Unmarshal([]byte(body), target); err != nil {
			t.Fatalf("data %q: %v", body, err)
		}
	}
	output, err := run("import", "--title", "Named", "--label", "test", "--body-file", "anchor/body.md", "--source-doc", "doc.md", "--actor-display-name", "Fixture Author", "--idempotency-key", "import-key", source)
	if err != nil || !strings.Contains(output, "imported spec\nprovenance:") || !strings.Contains(output, `"display_name":"Fixture Author"`) {
		t.Fatalf("import=%q %v", output, err)
	}
	var created client.SpecImportData
	data(output, &created)
	id, first := created.Artifact.ArtifactID, created.Version.ArtifactVersionID
	if id == "" || first == "" || created.Version.Body == nil || *created.Version.Body != "override body" {
		t.Fatalf("created=%+v", created)
	}
	workflow, err := store.StartWorkflowRun(t.Context(), storage.WorkflowRunInsert{ArtifactID: id, WorkflowKind: "spec_iteration", CoordinatorActorID: created.Artifact.CreatedByActorID})
	if err != nil {
		t.Fatal(err)
	}
	args := []string{"version", "--parent-version-id", first, "--version-label", "next", "--body", "second body", "--actor-display-name", "Fixture Author", "--idempotency-key", "version-key", "--workflow-run-id", workflow.Record.WorkflowRunID, id, source}
	output, err = run(args...)
	if err != nil {
		t.Fatalf("version=%q %v", output, err)
	}
	var version storage.ArtifactVersion
	data(output, &version)
	if version.ArtifactID != id || version.Body == nil || *version.Body != "second body" {
		t.Fatalf("version=%+v", version)
	}
	output, err = run(args...)
	if err != nil || !strings.Contains(output, "replay: true") {
		t.Fatalf("replay=%q %v", output, err)
	}
	var replay storage.ArtifactVersion
	data(output, &replay)
	if replay.ArtifactVersionID != version.ArtifactVersionID {
		t.Fatalf("replay changed version: %+v", replay)
	}
	output, err = run("accept", "--actor-display-name", "Fixture Acceptor", "--idempotency-key", "accept-key", id, version.ArtifactVersionID)
	if err != nil || !strings.Contains(output, "accepted spec version") || !strings.Contains(output, `"display_name":"Fixture Acceptor"`) {
		t.Fatalf("accept=%q %v", output, err)
	}
	beforeConflict := calls.Load()
	_, err = run("accept", "--actor-display-name", "Fixture Acceptor", "--idempotency-key", "accept-key", id, first)
	var responseErr *client.HTTPError
	if !errors.As(err, &responseErr) || responseErr.Status != http.StatusInternalServerError || calls.Load() != beforeConflict+1 {
		t.Fatalf("conflicting acceptance was not rejected once: %v", err)
	}
	output, err = run("manifest", id)
	if err != nil || !strings.Contains(output, "chunking_status:") || !strings.Contains(output, "9007199254740993") || !strings.Contains(output, "file content") {
		t.Fatalf("manifest=%q %v", output, err)
	}
	output, err = run("manifest-item", "--version-id", version.ArtifactVersionID, id, "item-1")
	if err != nil || !strings.Contains(output, "spec manifest item:") || !strings.Contains(output, "file content") {
		t.Fatalf("item=%q %v", output, err)
	}
	previous := calls.Load()
	if _, err = run("import", "--project", "other", source); err == nil {
		t.Fatal("cross-project binding accepted")
	}
	if _, err = run("import", "--body", "x", "--body-file", "anchor/body.md", source); err == nil {
		t.Fatal("conflicting bodies accepted")
	}
	if _, err = run("import", "--agent-id", "cccccccc-cccc-4ccc-8ccc-cccccccccccc", source); err == nil {
		t.Fatal("other identity accepted")
	}
	if calls.Load() != previous {
		t.Fatal("invalid requests reached gateway")
	}
	if _, err = run("generate-tasks", id); err == nil {
		t.Fatal("retired command exposed")
	}
}

func TestToolsSyncCLIRealGateway(t *testing.T) {
	home, dir := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("AMUX_SYNC_CLI_KEY", "fixture-key")
	store, err := storage.Open(t.Context(), filepath.Join(t.TempDir(), "gateway.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	handler, err := gateway.NewHandler(store, "fixture-key")
	if err != nil {
		t.Fatal(err)
	}
	host := httptest.NewServer(handler)
	defer host.Close()
	defer handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())
	path, err := config.DefaultClientPath()
	if err != nil {
		t.Fatal(err)
	}
	if err = config.SaveClient(path, config.Client{GatewayEndpoint: host.URL, APIKeyEnv: "AMUX_SYNC_CLI_KEY"}); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(dir, "agent.md"), []byte("body"), 0600); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) (string, error) {
		return runMemoryCLI(t.Context(), append([]string{"tools", "--directory", dir, "sync"}, args...)...)
	}
	if out, err := run("push", "--kind", "agent", "agent.md"); err != nil || !strings.Contains(out, "agent") {
		t.Fatalf("push=%q %v", out, err)
	}
	if out, err := run("list", "--kind", "agent"); err != nil || !strings.Contains(out, `"name":"agent"`) {
		t.Fatalf("list=%q %v", out, err)
	}
	if _, err := run("pull", "--destination", "download", "agent"); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(filepath.Join(dir, "download", "agent.md")); err != nil || string(data) != "body" {
		t.Fatalf("download=%q %v", data, err)
	}
	if out, err := run("all"); err != nil || !strings.Contains(out, "Sync complete") {
		t.Fatalf("all=%q %v", out, err)
	}
	if _, err := run("delete", "agent"); err != nil {
		t.Fatal(err)
	}
}

func TestToolsSyncAllRelativeDirectoryPullsToSelectedCheckout(t *testing.T) {
	home, parent := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("AMUX_SYNC_CLI_KEY", "fixture-key")
	t.Chdir(parent)
	if err := os.Mkdir("checkout", 0700); err != nil {
		t.Fatal(err)
	}
	store, err := storage.Open(t.Context(), filepath.Join(t.TempDir(), "gateway.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	handler, err := gateway.NewHandler(store, "fixture-key")
	if err != nil {
		t.Fatal(err)
	}
	host := httptest.NewServer(handler)
	defer host.Close()
	defer handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())
	path, err := config.DefaultClientPath()
	if err != nil {
		t.Fatal(err)
	}
	if err = config.SaveClient(path, config.Client{GatewayEndpoint: host.URL, APIKeyEnv: "AMUX_SYNC_CLI_KEY"}); err != nil {
		t.Fatal(err)
	}
	content := "remote only"
	if err = store.UpsertSkill(t.Context(), storage.SkillRecord{Name: "remote", Kind: "command", ZipData: []byte{}, Content: &content, Size: int64(len(content)), Checksum: "fixture"}); err != nil {
		t.Fatal(err)
	}
	out, err := runMemoryCLI(t.Context(), "tools", "--directory", "checkout", "sync", "all")
	if err != nil {
		t.Fatalf("sync=%q %v", out, err)
	}
	data, err := os.ReadFile(filepath.Join(parent, "checkout", "remote.md"))
	if err != nil || string(data) != content {
		t.Fatalf("selected checkout data=%q err=%v", data, err)
	}
	if _, err = os.Stat(filepath.Join(parent, "checkout", "checkout")); !os.IsNotExist(err) {
		t.Fatalf("nested checkout created: %v", err)
	}
}

type commandCheckoutGit struct {
	roots  map[string]bool
	origin string
	staged map[string]string
}

func fixtureCommandCheckout(t *testing.T, origin string, staged map[string]string, roots ...string) tools.CheckoutTools {
	t.Helper()
	git := commandCheckoutGit{origin: origin, staged: staged, roots: make(map[string]bool)}
	for _, path := range roots {
		root, err := projectid.CanonicalDirectory(path)
		if err != nil {
			t.Fatal(err)
		}
		git.roots[root] = true
	}
	return tools.CheckoutTools{Git: git}
}

func (git commandCheckoutGit) Resolve(ctx context.Context, directory string) (projectid.Identity, error) {
	if err := ctx.Err(); err != nil {
		return projectid.Identity{}, err
	}
	root, err := projectid.CanonicalDirectory(directory)
	if err != nil {
		return projectid.Identity{}, err
	}
	if !git.roots[root] {
		return projectid.Identity{}, fmt.Errorf("no Git fixture at %q", directory)
	}
	return projectid.FromParts(root, git.origin)
}

func (git commandCheckoutGit) Observe(ctx context.Context, directory string, args ...string) (string, error) {
	if _, err := git.Resolve(ctx, directory); err != nil {
		return "", err
	}
	switch strings.Join(args, " ") {
	case "remote get-url origin":
		return git.origin + "\n", nil
	case "rev-parse HEAD":
		return strings.Repeat("a", 40) + "\n", nil
	default:
		return "", fmt.Errorf("unexpected Git observation %q", args)
	}
}

func (git commandCheckoutGit) ReadIndex(ctx context.Context, directory string, args ...string) ([]byte, error) {
	if len(git.roots) == 0 && slices.Equal(args, []string{"ls-files", "-z", "--cached", "--", "."}) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return nil, &exec.ExitError{Stderr: []byte("fatal: not a git repository")}
	}
	if _, err := git.Resolve(ctx, directory); err != nil {
		return nil, err
	}
	if slices.Equal(args, []string{"ls-files", "-z", "--cached", "--", "."}) {
		names := make([]string, 0, len(git.staged))
		for name := range git.staged {
			names = append(names, name+"\x00")
		}
		slices.Sort(names)
		return []byte(strings.Join(names, "")), nil
	}
	if len(args) == 2 && args[0] == "show" {
		for _, prefix := range []string{":./", "HEAD:./"} {
			if name, ok := strings.CutPrefix(args[1], prefix); ok {
				if body, ok := git.staged[name]; ok {
					return []byte(body), nil
				}
			}
		}
	}
	return nil, fmt.Errorf("unexpected Git index read %q", args)
}

func runTextCommand(t *testing.T, args []string, stdin string) (string, string, error) {
	t.Helper()
	return runTextCommandWithCheckout(t, args, stdin, tools.CheckoutTools{})
}

func runTextCommandWithCheckout(t *testing.T, args []string, stdin string, checkout tools.CheckoutTools) (string, string, error) {
	t.Helper()
	command := newCommandWithCheckout(checkout)
	var stdout, stderr bytes.Buffer
	command.Writer = &stdout
	command.ErrWriter = &stderr
	command.Reader = strings.NewReader(stdin)
	command.ExitErrHandler = func(context.Context, *cli.Command, error) {}
	err := command.Run(context.Background(), append([]string{"amux"}, args...))
	return stdout.String(), stderr.String(), err
}

func textExitCode(err error) (int, bool) {
	var exit cli.ExitCoder
	if !errors.As(err, &exit) {
		return 0, false
	}
	return exit.ExitCode(), true
}

func TestToolsGrepWiresFiltersModesAndExitCodes(t *testing.T) {
	directory := t.TempDir()
	if err := os.WriteFile(filepath.Join(directory, "match.txt"), []byte("foo foo\nbar\n"), 0600); err != nil {
		t.Fatal(err)
	}
	stdout, stderr, err := runTextCommand(t, []string{
		"tools", "--directory", directory, "grep", "--fixed", "--count",
		"foo", "match.txt", "--include", "*.txt", "--glob", "match*",
	}, "")
	if err != nil || stderr != "" || stdout != "count: match.txt: 2\n" {
		t.Fatalf("grep output=%q stderr=%q err=%v", stdout, stderr, err)
	}
	if err := os.WriteFile(filepath.Join(directory, "alpha,beta"), []byte("comma literal\n"), 0600); err != nil {
		t.Fatal(err)
	}
	stdout, stderr, err = runTextCommand(t, []string{
		"tools", "--directory", directory, "grep", "comma", "alpha,beta", "--include", "alpha,beta",
	}, "")
	if err != nil || stderr != "" || stdout != "match: alpha,beta:1:1: comma literal\n" {
		t.Fatalf("comma glob output=%q stderr=%q err=%v", stdout, stderr, err)
	}

	stdout, stderr, err = runTextCommand(t, []string{"tools", "--directory", directory, "grep", "missing", "match.txt"}, "")
	if code, ok := textExitCode(err); !ok || code != 1 || stderr != "" || stdout != "" {
		t.Fatalf("no-match stdout=%q stderr=%q err=%v code=%d", stdout, stderr, err, code)
	}

	stdout, stderr, err = runTextCommand(t, []string{"tools", "--directory", directory, "grep", "[", "match.txt"}, "")
	if code, ok := textExitCode(err); !ok || code != 2 || stdout != "" || !strings.Contains(stderr, "invalid-expression") {
		t.Fatalf("invalid regex stdout=%q stderr=%q err=%v code=%d", stdout, stderr, err, code)
	}
}

func TestToolsGrepReadsStdinAndContextFlags(t *testing.T) {
	directory := t.TempDir()
	stdout, stderr, err := runTextCommand(t, []string{"tools", "--directory", directory, "grep", "needle", "-"}, "before\nneedle here\nafter\n")
	if err != nil || stderr != "" || stdout != "match: <stdin>:2:1: needle here\n" {
		t.Fatalf("stdin grep output=%q stderr=%q err=%v", stdout, stderr, err)
	}

	if err := os.WriteFile(filepath.Join(directory, "context.txt"), []byte("first\nneedle\nlast\n"), 0600); err != nil {
		t.Fatal(err)
	}
	stdout, stderr, err = runTextCommand(t, []string{"tools", "--directory", directory, "grep", "needle", "context.txt", "-C", "1"}, "")
	if err != nil || stderr != "" || !strings.Contains(stdout, "context-before: context.txt:1: first\n") || !strings.Contains(stdout, "context-after: context.txt:3: last\n") {
		t.Fatalf("context grep output=%q stderr=%q err=%v", stdout, stderr, err)
	}
}

func TestToolsGrepProjectCountingFailureDoesNotLoseResult(t *testing.T) {
	directory, home := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	if err := os.WriteFile(filepath.Join(directory, "match.txt"), []byte("needle\n"), 0600); err != nil {
		t.Fatal(err)
	}
	stdout, stderr, err := runTextCommand(t, []string{"tools", "--directory", directory, "grep", "--project", "local", "needle", "match.txt"}, "")
	if err != nil || stderr != "" || stdout != "match: match.txt:1:1: needle\n" {
		t.Fatalf("grep output=%q stderr=%q err=%v", stdout, stderr, err)
	}
}

func TestToolsSedPreviewWriteAndReadonlyLineForms(t *testing.T) {
	directory := t.TempDir()
	path := filepath.Join(directory, "edit.txt")
	original := []byte("foo foo\r\nsecond line\nthird line")
	if err := os.WriteFile(path, original, 0600); err != nil {
		t.Fatal(err)
	}

	stdout, stderr, err := runTextCommand(t, []string{"tools", "--directory", directory, "sed", `s/foo/bar/g`, "edit.txt"}, "")
	if err != nil || stderr != "" || strings.Count(stdout, "preview:") != 2 || !strings.Contains(stdout, "summary:") {
		t.Fatalf("preview output=%q stderr=%q err=%v", stdout, stderr, err)
	}
	data, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(data, original) {
		t.Fatalf("default preview mutated input: %q %v", data, err)
	}

	stdout, stderr, err = runTextCommand(t, []string{"tools", "--directory", directory, "sed", "--fixed", "foo", "bar", "edit.txt", "--write"}, "")
	if err != nil || stderr != "" || !strings.Contains(stdout, "write:") {
		t.Fatalf("write output=%q stderr=%q err=%v", stdout, stderr, err)
	}
	data, err = os.ReadFile(path)
	if err != nil || string(data) != "bar foo\r\nsecond line\nthird line" {
		t.Fatalf("fixed write data=%q err=%v", data, err)
	}

	stdout, stderr, err = runTextCommand(t, []string{"tools", "--directory", directory, "sed", "-n", "2,3p", "edit.txt"}, "")
	if err != nil || stderr != "" || stdout != "second line\nthird line" {
		t.Fatalf("sed print output=%q stderr=%q err=%v", stdout, stderr, err)
	}
	stdout, stderr, err = runTextCommand(t, []string{"tools", "--directory", directory, "sed", "--line", "1:1", "edit.txt"}, "")
	if err != nil || stderr != "" || stdout != "bar foo\r\n" {
		t.Fatalf("sed read output=%q stderr=%q err=%v", stdout, stderr, err)
	}
}

func TestToolsSedLineModeClassifiesUnicodeNamesAndInvalidDelimiters(t *testing.T) {
	directory := t.TempDir()
	unicodeName := "sλ-not-an-expression.txt"
	if err := os.WriteFile(filepath.Join(directory, unicodeName), []byte("Unicode path\nsecond line\n"), 0600); err != nil {
		t.Fatal(err)
	}
	stdout, stderr, err := runTextCommand(t, []string{"tools", "--directory", directory, "sed", "--line", "1:1", unicodeName}, "")
	if err != nil || stderr != "" || stdout != "Unicode path\n" {
		t.Fatalf("Unicode filename read output=%q stderr=%q err=%v", stdout, stderr, err)
	}

	stdout, stderr, err = runTextCommand(t, []string{"tools", "--directory", directory, "sed", `sλ/foo/`, unicodeName}, "")
	if code, ok := textExitCode(err); !ok || code != 2 || stdout != "" || !strings.Contains(stderr, "invalid-expression: delimiter `λ`") {
		t.Fatalf("invalid delimiter stdout=%q stderr=%q err=%v code=%d", stdout, stderr, err, code)
	}
}

func TestToolsTextHelpDocumentsRegexLimits(t *testing.T) {
	for _, name := range []string{"grep", "sed"} {
		stdout, _, err := runTextCommand(t, []string{"tools", name, "--help"}, "")
		if err != nil || !strings.Contains(stdout, "Nested classes") || !strings.Contains(stdout, "set-operation classes") || !strings.Contains(stdout, "negated Unicode classes") || !strings.Contains(stdout, "Unicode word boundaries") || !strings.Contains(stdout, "unsupported") || strings.Contains(stdout, "look-around") || strings.Contains(stdout, "backreferences") || strings.Contains(stdout, "RE2") {
			t.Fatalf("%s help missing regex limitations: output=%q err=%v", name, stdout, err)
		}
	}
}

func TestToolsTextPinnedCLIParity(t *testing.T) {
	binary := os.Getenv("AMUX_REFERENCE_AGENT_TOOLS")
	if binary == "" {
		t.Skip("AMUX_REFERENCE_AGENT_TOOLS not set")
	}
	directory := t.TempDir()
	for name, contents := range map[string]string{
		"match.txt":  "foo foo\nbar\n",
		"alpha,beta": "comma literal\n",
		"edit.txt":   "foo foo\r\nsecond line\nthird line",
	} {
		if err := os.WriteFile(filepath.Join(directory, name), []byte(contents), 0600); err != nil {
			t.Fatal(err)
		}
	}
	checks := []struct {
		name      string
		reference []string
		native    []string
	}{
		{
			name:      "grep count",
			reference: []string{"grep", "--fixed", "--count", "foo", "match.txt"},
			native:    []string{"tools", "grep", "--fixed", "--count", "foo", "match.txt"},
		},
		{
			name:      "grep no match exit",
			reference: []string{"grep", "missing", "match.txt"},
			native:    []string{"tools", "grep", "missing", "match.txt"},
		},
		{
			name:      "literal comma include glob",
			reference: []string{"grep", "comma", "alpha,beta", "--include", "alpha,beta"},
			native:    []string{"tools", "grep", "comma", "alpha,beta", "--include", "alpha,beta"},
		},
		{
			name:      "sed preview",
			reference: []string{"sed", `s/foo/bar/g`, "edit.txt"},
			native:    []string{"tools", "sed", `s/foo/bar/g`, "edit.txt"},
		},
		{
			name:      "sed readonly print",
			reference: []string{"sed", "-n", "2,3p", "edit.txt"},
			native:    []string{"tools", "sed", "-n", "2,3p", "edit.txt"},
		},
	}
	for _, check := range checks {
		t.Run(check.name, func(t *testing.T) {
			refOut, refErr, refCode := runPinnedAgentTools(t, binary, directory, check.reference)
			nativeArgs := append([]string{check.native[0], "--directory", directory}, check.native[1:]...)
			nativeOut, nativeErr, nativeRunErr := runTextCommand(t, nativeArgs, "")
			nativeCode := 0
			if nativeRunErr != nil {
				var exit cli.ExitCoder
				if !errors.As(nativeRunErr, &exit) {
					t.Fatalf("native command error %v", nativeRunErr)
				}
				nativeCode = exit.ExitCode()
			}
			if nativeOut != refOut || nativeErr != refErr || nativeCode != refCode {
				t.Fatalf("native=(%q,%q,%d), pinned=(%q,%q,%d)", nativeOut, nativeErr, nativeCode, refOut, refErr, refCode)
			}
		})
	}
}

func runPinnedAgentTools(t *testing.T, binary, directory string, args []string) (string, string, int) {
	t.Helper()
	absoluteBinary, err := filepath.Abs(binary)
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	home := filepath.Join(root, "home")
	state := filepath.Join(root, "agent-tools-state")
	values := map[string]string{
		"HOME": home, "USERPROFILE": home,
		"XDG_DATA_HOME":         filepath.Join(root, "xdg-data"),
		"XDG_CONFIG_HOME":       filepath.Join(root, "xdg-config"),
		"XDG_CACHE_HOME":        filepath.Join(root, "xdg-cache"),
		"AGENT_TOOLS_STATE_DIR": state, "AGENT_TOOLS_NO_UPDATE": "1",
		"AGENT_MEMORY_NO_UPDATE": "1", "GIT_CONFIG_NOSYSTEM": "1",
	}
	env := make([]string, 0, len(os.Environ())+len(values))
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		replaced := false
		for selected := range values {
			replaced = replaced || strings.EqualFold(key, selected)
		}
		if !replaced {
			env = append(env, entry)
		}
	}
	for _, key := range []string{"HOME", "USERPROFILE", "XDG_DATA_HOME", "XDG_CONFIG_HOME", "XDG_CACHE_HOME", "AGENT_TOOLS_STATE_DIR", "AGENT_TOOLS_NO_UPDATE", "AGENT_MEMORY_NO_UPDATE", "GIT_CONFIG_NOSYSTEM"} {
		value := values[key]
		env = append(env, key+"="+value)
	}
	command := exec.CommandContext(t.Context(), absoluteBinary, args...)
	command.Dir = directory
	command.Env = env
	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	code := 0
	if err := command.Run(); err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) {
			t.Fatalf("run pinned agent-tools: %v", err)
		}
		code = exit.ExitCode()
	}
	return stdout.String(), stderr.String(), code
}

func TestToolsTextPayloadFilesAndDeferredStdin(t *testing.T) {
	dir := t.TempDir()
	for name, value := range map[string][]byte{"p": []byte("cat"), "r": []byte("dog\nnext"), "data.txt": []byte("cat cat\n"), "bad": {0xff}} {
		if err := os.WriteFile(filepath.Join(dir, name), value, 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name     string
		args     []string
		contains string
		fail     bool
	}{
		{"grep file", []string{"grep", "--pattern-file", "p", "--include", "data.txt"}, "cat cat", false},
		{"sed files", []string{"sed", "--pattern-file", "p", "--replacement-file", "r", "data.txt"}, "cat => dog", false},
		{"regex replacement file", []string{"sed", "--regex", "cat", "--replacement-file", "r", "data.txt"}, "cat => dog", false},
		{"invalid utf8", []string{"sed", "--pattern-file", "bad", "--replace", "x", "data.txt"}, "stream did not contain valid UTF-8", true},
		{"missing grep file", []string{"grep", "--pattern-file", "missing"}, "pattern-file is not valid UTF-8: missing", true},
		{"missing replacement", []string{"sed", "--pattern-file", "p", "data.txt"}, "--pattern-file requires --replace or --replacement-file", true},
		{"deferred grep", []string{"grep", "--pattern-stdin"}, "stdin payload modes are deferred", true},
		{"deferred sed", []string{"sed", "--replacement-stdin", "data.txt"}, "stdin payload modes are deferred", true},
		{"write stdin precedence", []string{"sed", "--replacement-stdin", "--write", "s/a/b/", "-"}, "--write cannot target stdin", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := append([]string{"tools", "--directory", dir}, tc.args...)
			out, stderr, err := runTextCommand(t, args, "stdin must not be consumed")
			if tc.fail {
				if code, ok := textExitCode(err); !ok || code != 2 || out != "" || !strings.Contains(stderr, tc.contains) {
					t.Fatalf("got %q %q %v", out, stderr, err)
				}
			} else if err != nil || stderr != "" || !strings.Contains(out, tc.contains) {
				t.Fatalf("got %q %q %v", out, stderr, err)
			}
		})
	}
}

func TestToolsTextPayloadPinnedParity(t *testing.T) {
	binary := os.Getenv("AMUX_REFERENCE_AGENT_TOOLS")
	if binary == "" {
		t.Skip("AMUX_REFERENCE_AGENT_TOOLS not set")
	}
	dir := t.TempDir()
	for name, value := range map[string][]byte{"p": []byte("cat"), "r": []byte("dog\nnext"), "data.txt": []byte("cat cat\n"), "bad": {0xff}} {
		if err := os.WriteFile(filepath.Join(dir, name), value, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(dir, "directory"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"grep", "--pattern-file", "p", "--include", "data.txt"},
		{"grep", "--pattern-file", "p", "data.txt"},
		{"grep", "--pattern-file", "bad"},
		{"grep", "--pattern-file", "missing"},
		{"grep", "--pattern-file", "directory", "data.txt"},
		{"grep", "--pattern-stdin", "cat", "data.txt"},
		{"sed", "--pattern-file", "p", "--replacement-file", "r", "data.txt"},
		{"sed", "--regex", "cat", "--replacement-file", "r", "data.txt"},
		{"sed", "--pattern-file", "p", "--replace", "dog", "data.txt"},
		{"sed", "--pattern-file", "bad", "--replace", "dog", "data.txt"},
		{"sed", "--pattern-file", "missing", "--replace", "dog", "data.txt"},
		{"sed", "--pattern-file", "directory", "--replace", "dog", "data.txt"},
		{"sed", "--pattern-file", "p", "data.txt"},
		{"sed", "--pattern-file", "p", "--regex", "cat", "--replace", "dog", "data.txt"},
		{"sed", "--regex", "cat", "--pattern-file", "p", "--replacement-file", "missing", "data.txt"},
		{"sed", "--regex", "cat", "--replacement-file", "directory", "data.txt"},
		{"sed", "--fixed", "cat", "dog", "--pattern-file", "p", "data.txt"},
		{"sed", "--replacement-file", "r", "s/cat/dog/", "data.txt"},
		{"sed", "--fixed", "-", "dog", "--write", "data.txt"},
		{"sed", "--pattern-stdin", "data.txt"},
		{"sed", "--replacement-stdin", "data.txt"},
		{"sed", "--replacement-stdin", "--write", "s/a/b/", "-"},
		{"sed", "--replacement-stdin", "--line", "1:1", "data.txt"},
		{"sed", "--pattern-file", "p", "--replace", "dog", "--replacement-file", "r", "data.txt"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			wantOut, wantErr, wantCode := runPinnedAgentTools(t, binary, dir, args)
			wantErr = normalizeReferenceTextUsage(wantErr, args[0])
			native := append([]string{"tools", "--directory", dir}, args...)
			out, stderr, err := runTextCommand(t, native, "")
			code := 0
			if err != nil {
				var ok bool
				code, ok = textExitCode(err)
				if !ok {
					t.Fatal(err)
				}
			}
			if out != wantOut || stderr != wantErr || code != wantCode {
				t.Fatalf("native=(%q,%q,%d) reference=(%q,%q,%d)", out, stderr, code, wantOut, wantErr, wantCode)
			}
		})
	}
}

func normalizeReferenceTextUsage(stderr, command string) string {
	for _, executable := range []string{"agent-tools", "agent-tools.exe"} {
		stderr = strings.Replace(stderr, "\nUsage: "+executable+" "+command+" ", "\nUsage: amux tools "+command+" ", 1)
	}
	return stderr
}

func TestToolsSedPayloadWritePinnedParity(t *testing.T) {
	binary := os.Getenv("AMUX_REFERENCE_AGENT_TOOLS")
	if binary == "" {
		t.Skip("AMUX_REFERENCE_AGENT_TOOLS not set")
	}
	dir := t.TempDir()
	for name, content := range map[string]string{"p": "cat", "r": "dog\r\nnext", "data": "cat cat\r\nunchanged\n"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	args := []string{"sed", "--pattern-file", "p", "--replacement-file", "r", "--write", "--global", "data"}
	out, stderr, code := runPinnedAgentTools(t, binary, dir, args)
	reference, err := os.ReadFile(filepath.Join(dir, "data"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "data"), []byte("cat cat\r\nunchanged\n"), 0600); err != nil {
		t.Fatal(err)
	}
	nativeArgs := append([]string{"tools", "--directory", dir}, args...)
	actualOut, actualErr, runErr := runTextCommand(t, nativeArgs, "")
	actualCode := 0
	if runErr != nil {
		var ok bool
		actualCode, ok = textExitCode(runErr)
		if !ok {
			t.Fatal(runErr)
		}
	}
	actual, err := os.ReadFile(filepath.Join(dir, "data"))
	if err != nil {
		t.Fatal(err)
	}
	if out != actualOut || stderr != actualErr || code != actualCode || !bytes.Equal(reference, actual) {
		t.Fatalf("reference (%q,%q,%d,%q), native (%q,%q,%d,%q)", out, stderr, code, reference, actualOut, actualErr, actualCode, actual)
	}
}

func TestToolsTextConflictUsageNamesNativeCommand(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"tools", "grep", "--pattern-file", "p", "data"}, "\nUsage: amux tools grep --pattern-file <FILE> [PATTERN] [PATHS]...\n"},
		{[]string{"tools", "sed", "--regex", "cat", "--replace", "dog", "--replacement-file", "r", "data"}, "\nUsage: amux tools sed --regex <PATTERN> --replace <REPLACEMENT> <EXPRESSION> [PATHS]...\n"},
	} {
		out, stderr, err := runTextCommand(t, tc.args, "")
		if code, ok := textExitCode(err); !ok || code != 2 || out != "" || !strings.Contains(stderr, tc.want) || strings.Contains(stderr, "Usage: agent-tools") {
			t.Fatalf("%v: stdout=%q stderr=%q error=%v", tc.args, out, stderr, err)
		}
	}
}

func TestReferenceTextUsageNormalizationIsLimitedToUsageLine(t *testing.T) {
	for _, executable := range []string{"agent-tools", "agent-tools.exe"} {
		raw := "error: " + executable + " remains literal\n\nUsage: " + executable + " grep --pattern-file <FILE> [PATTERN] [PATHS]...\n"
		want := "error: " + executable + " remains literal\n\nUsage: amux tools grep --pattern-file <FILE> [PATTERN] [PATHS]...\n"
		if got := normalizeReferenceTextUsage(raw, "grep"); got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	}
}

func toolsLegacyExportFixture(t *testing.T, path string) string {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	schema := `
CREATE TABLE schema_migrations(version INTEGER,applied_at INTEGER);
CREATE TABLE resources(id INTEGER,project_id TEXT,namespace TEXT,external_id TEXT,canonical_uri TEXT,kind TEXT,title TEXT,description TEXT,origin_kind TEXT,origin_id TEXT,authority TEXT,status TEXT,stale_after TEXT,current_version_id INTEGER,created_at INTEGER,updated_at INTEGER,metadata_json TEXT);
CREATE TABLE resource_versions(id INTEGER,resource_id INTEGER,revision TEXT,source_format TEXT,media_type TEXT,body,raw_metadata TEXT,content_hash TEXT,generated_by TEXT,generated_at TEXT,indexed_at INTEGER);
CREATE TABLE content_segments(id INTEGER,resource_version_id INTEGER,ordinal INTEGER,title TEXT,heading_path TEXT,text TEXT,start_line INTEGER,end_line INTEGER,start_byte INTEGER,end_byte INTEGER,token_count INTEGER,content_hash TEXT,metadata_json TEXT);
CREATE TABLE edges(id INTEGER,src_resource_id INTEGER,dst_resource_id INTEGER,dst_ref TEXT,relation TEXT,confidence TEXT,extractor TEXT,source_resource_id INTEGER,source_version_id INTEGER,start_line INTEGER,end_line INTEGER,start_byte INTEGER,end_byte INTEGER,content_hash TEXT,metadata_json TEXT);
CREATE TABLE tags(resource_id INTEGER,tag TEXT);
CREATE TABLE provenance(id INTEGER,resource_version_id INTEGER,source_resource_id INTEGER,source_ref TEXT,author TEXT,usage_count INTEGER,last_modified TEXT,metadata_json TEXT);
CREATE TABLE verifications(id INTEGER,resource_version_id INTEGER,actor_resource_id INTEGER,verified_at TEXT,verification_kind TEXT,metadata_json TEXT);
CREATE TABLE resource_aliases(id INTEGER,project_id INTEGER,resource_id INTEGER,alias_uri TEXT,reason TEXT);
CREATE TABLE resource_access(resource_id INTEGER,tool TEXT,access_count INTEGER,first_access INTEGER,last_access INTEGER);
INSERT INTO schema_migrations VALUES(1,1),(2,2);
PRAGMA user_version=2;
INSERT INTO resources(id,project_id,namespace,canonical_uri,origin_kind,authority,status,current_version_id) VALUES
 (1,'source-project','okf','okf://source-project/guide','repository','repository','stable',102),
 (2,'source-project','symbol','symbol://source-project/Guide','local-derived','derived','stable',NULL);
UPDATE resources SET external_id='fixture',kind='document',title='Fixture',origin_id='fixture';
INSERT INTO resource_versions(id,resource_id,revision,source_format,body,content_hash,indexed_at) VALUES
 (101,1,'1','markdown','historical private body','source-hash-1',1),
 (102,1,'2','markdown','current private body','source-hash-2',2);
INSERT INTO content_segments(id,resource_version_id,ordinal,text) VALUES(501,101,0,'historical segment'),(502,102,0,'current segment');
INSERT INTO tags(resource_id,tag) VALUES(1,'authored');`
	if _, err := db.Exec(schema); err != nil {
		_ = db.Close()
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

func toolsFixtureGit(t *testing.T, directory string, args ...string) string {
	t.Helper()
	if err := os.MkdirAll(directory, 0755); err != nil {
		t.Fatal(err)
	}
	command := exec.Command("git", append([]string{"-C", directory}, args...)...)
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, output)
	}
	return strings.TrimSpace(string(output))
}
