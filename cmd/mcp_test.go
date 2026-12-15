package main

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/nitecon/amux/config"
	"github.com/nitecon/amux/providers/process"
)

func TestMCPCommandRejectsClientConfigurationFlags(t *testing.T) {
	for _, name := range []string{"config", "server", "enrolled-profile", "api-key-env", "work-preferences"} {
		t.Run(name, func(t *testing.T) {
			cmd := newMCPCommand(nil)
			cmd.Writer, cmd.ErrWriter = io.Discard, io.Discard
			if err := cmd.Run(context.Background(), []string{"amux", "--" + name, "example"}); err == nil {
				t.Fatalf("accepted removed flag --%s", name)
			}
		})
	}
}

func TestMCPCommandStopsCleanlyWhenInputIsIdle(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	if err := config.SaveClient(filepath.Join(home, ".amux", "config.yaml"), config.Client{
		GatewayEndpoint: "http://127.0.0.1:7913",
		APIKeyEnv:       "GATEWAY_API_KEY",
	}); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	input, writer := io.Pipe()
	defer input.Close()
	defer writer.Close()
	done := make(chan error, 1)
	go func() {
		cmd := newMCPCommand(&sdk.IOTransport{Reader: input, Writer: nopWriteCloser{io.Discard}})
		done <- cmd.Run(ctx, []string{"amux"})
	}()
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("MCP command did not stop")
	}
}

type nopWriteCloser struct{ io.Writer }

func (nopWriteCloser) Close() error { return nil }

func TestManagedMCPUsesSDKStdioAndScopesAgentIdentity(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	const identity = "a0000000-0000-4000-8000-000000000001"
	dir := t.TempDir()
	if err := config.SaveClient(filepath.Join(dir, ".amux", "config.yaml"), config.Client{GatewayEndpoint: "http://127.0.0.1:1", APIKeyEnv: "GATEWAY_API_KEY"}); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestAmuxProcessHelper$", "--",
		"--project", "example", "--conversation", "b0000000-0000-4000-8000-000000000001",
		"--session", identity, "--instance", "c0000000-0000-4000-8000-000000000001",
		"--provider", "codex", "--os", "linux", "--directory", t.TempDir())
	cmd.Env = append(os.Environ(), process.ManagedMCPEnv+"=1", "AMUX_GO_CLI_TEST=1", "GATEWAY_API_KEY=test-key", "HOME="+dir, "USERPROFILE="+dir)
	client := sdk.NewClient(&sdk.Implementation{Name: "amux-test", Version: "1"}, nil)
	session, err := client.Connect(ctx, &sdk.CommandTransport{Command: cmd}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	result, err := session.CallTool(ctx, &sdk.CallToolParams{Name: "agent_identity"})
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError || len(result.Content) != 1 {
		t.Fatalf("unexpected agent identity result: %+v", result)
	}
	content, ok := result.Content[0].(*sdk.TextContent)
	if !ok || !strings.Contains(content.Text, identity) {
		t.Fatalf("wrong agent identity: %+v", result.Content[0])
	}
}
