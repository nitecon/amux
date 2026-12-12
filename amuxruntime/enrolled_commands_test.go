package amuxruntime

import (
	"bytes"
	"context"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
	gatewayclient "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/storage"
)

func TestEnrolledProfileConsoleCommands(t *testing.T) {
	profile := t.TempDir()
	_, stop := startServerCommand(t, "--profile", profile, "--profile-tls-name", "127.0.0.1",
		"--secure-instance-id", uuid.NewString(), "--listen", "127.0.0.1:0", "--discovery-bind", "127.0.0.1:0")
	defer stop()
	manifest := filepath.Join(profile, "local-client.json")
	store, err := storage.Open(context.Background(), filepath.Join(profile, "application.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.InsertProject(context.Background(), storage.Project{Ident: "demo", ChannelName: "demo", Kind: "adhoc"}); err != nil {
		store.Close()
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	getenv := func(name string) string {
		if name == "GATEWAY_API_KEY" || name == "AMUX_GATEWAY_KEY" {
			return "bearer-must-not-be-used"
		}
		return ""
	}
	ctx := context.Background()

	client, _, err := gatewayclient.NewForProfile("", manifest, "")
	if err != nil {
		t.Fatal(err)
	}
	tasks, err := client.TaskList(ctx, "demo", gatewayclient.TaskListOptions{}, nil, nil)
	if err != nil || len(tasks) != 0 {
		t.Fatalf("task list through enrolled profile: %v, %v", tasks, err)
	}

	var output, stderr bytes.Buffer
	if err := runMessages(ctx, []string{"--project", "demo", "--enrolled-profile", manifest, "list"}, &output, &stderr, func(name string) string {
		if name == "AMUX_GATEWAY_URL" {
			return ""
		}
		return getenv(name)
	}); err != nil {
		t.Fatalf("messages list through enrolled profile: %v (%s)", err, stderr.String())
	}

	repo := t.TempDir()
	if out, err := exec.Command("git", "init", repo).CombinedOutput(); err != nil {
		t.Fatalf("init fixture checkout: %v: %s", err, out)
	}
	output.Reset()
	stderr.Reset()
	err = runSubmitWorkAlias(ctx, []string{
		"--enrolled-profile", manifest, "--project", "demo", "--directory", repo,
		"--session", uuid.NewString(), "--instance", uuid.NewString(), "--provider", "codex", "--os", "linux",
		uuid.NewString(), "fixture submission",
	}, &output, &stderr, getenv)
	if err == nil || !strings.Contains(err.Error(), "verify task ownership before reading paths") || !strings.Contains(err.Error(), "HTTP 404") {
		t.Fatalf("submit-work did not reach enrolled task ownership verification: %v", err)
	}
}
