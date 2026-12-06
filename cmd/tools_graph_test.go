package main

import (
	"bytes"
	"context"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nitecon/amux/config"
	"github.com/nitecon/amux/gateway"
	"github.com/nitecon/amux/storage"
)

func TestToolsCodeGraphCommands(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git unavailable")
	}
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
	git("init", "-q")
	git("remote", "add", "origin", "https://github.com/example/demo")
	for name, body := range map[string]string{
		"main.go":    "package demo\nimport \"./helper\"\nfunc Foo() { Bar(); Missing() }\n",
		"helper.go":  "package demo\nfunc Bar() {}\n",
		"service.ts": "interface ITask {}\nclass Worker implements ITask {}\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	git("add", ".")
	git("commit", "-qm", "fixture")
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
			command := newCommand()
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
			for _, args := range [][]string{{name, foo}, {name, "--project", "demo"}, {name, "--project", "demo", foo, "extra"}} {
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
			if !strings.Contains(output.String(), "canonical repo:// or symbol://") || !strings.Contains(output.String(), "Knowledge resources and name lookup are not yet supported") {
				t.Fatalf("help=%q", output.String())
			}
		})
	}
}
