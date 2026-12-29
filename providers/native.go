package providers

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	gatewayclient "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/memory"
	"github.com/nitecon/amux/providers/acp"
	"github.com/nitecon/amux/providers/claude"
	"github.com/nitecon/amux/providers/codex"
	"github.com/nitecon/amux/providers/process"
	"github.com/nitecon/amux/worker/conversation"
)

func antigravityCommand(prefs Preferences) ([]string, error) {
	if prefs != (Preferences{}) {
		return nil, fmt.Errorf("this ACP provider does not expose model or persona preferences")
	}
	return nil, nil
}

func claudeCommand(prefs Preferences) ([]string, error) {
	command := []string{"claude"}
	if prefs.Model != "" {
		command = append(command, "--model", prefs.Model)
	}
	if prefs.Persona != "" {
		command = append(command, "--agent", prefs.Persona)
	}
	if prefs.Effort != "" {
		command = append(command, "--effort", prefs.Effort)
	}
	return command, nil
}

func codexCommand(prefs Preferences) ([]string, error) {
	if prefs.Persona != "" {
		return nil, fmt.Errorf("Codex app-server does not expose an agent persona option")
	}
	// --no-daemon keeps Codex off its shared background server, which opens a
	// terminal window for every task.
	command := []string{"codex", "--no-daemon", "app-server", "--listen", "stdio://"}
	if prefs.Model != "" {
		command = append(command, "--config", "model="+strconv.Quote(prefs.Model))
	}
	if prefs.Effort != "" {
		command = append(command, "--config", "model_reasoning_effort="+strconv.Quote(prefs.Effort))
	}
	return command, nil
}

func startAntigravity(ctx context.Context, options StartOptions, sink conversation.Sink) (Session, error) {
	config := acp.Config{
		Command: options.Command, Directory: options.Directory, ResumeID: options.ResumeID, Env: options.Env,
	}
	if mcp := options.MCP; mcp != nil {
		env := make([]acp.EnvVar, 0, len(mcp.Env))
		for _, name := range slices.Sorted(maps.Keys(mcp.Env)) {
			env = append(env, acp.EnvVar{Name: name, Value: mcp.Env[name]})
		}
		config.MCPServers = []acp.MCPServer{{Name: "amux", Command: mcp.Command, Args: mcp.Args, Env: env}}
		// Projects on the gateway are trusted, so their agents run every tool.
		config.AutoApproveTool = func(string) bool { return true }
	}
	session, err := acp.Start(ctx, config, sink)
	if err != nil {
		return nil, err
	}
	return session, nil
}

func startClaude(ctx context.Context, options StartOptions, sink conversation.Sink) (Session, error) {
	session, err := claude.Start(ctx, claude.Config{
		Command: options.Command, Directory: options.Directory, ResumeID: options.ResumeID, Env: options.Env, MCP: options.MCP,
	}, sink)
	if err != nil {
		return nil, err
	}
	return session, nil
}

func startCodex(ctx context.Context, options StartOptions, sink conversation.Sink) (Session, error) {
	config := codex.Config{
		Command: options.Command, Directory: options.Directory, ResumeID: options.ResumeID, Env: options.Env, MCP: options.MCP,
	}
	config.DeveloperInstructions = codexInstructions(ctx, options)
	session, err := codex.Start(ctx, config, sink)
	if err != nil {
		return nil, err
	}
	return session, nil
}

func codexInstructions(ctx context.Context, options StartOptions) string {
	if options.MCP == nil || options.MCP.Env[process.ManagedMCPEnv] != "1" {
		return ""
	}
	var transport memory.RetrievalTransport
	if client, err := gatewayclient.FromConfig(); err == nil {
		transport = client
	}
	project := options.MCP.Env["AMUX_GATEWAY_PROJECT"]
	if project == "" {
		project = envValue(options.Env, "AMUX_GATEWAY_PROJECT")
	}
	return codex.DeveloperInstructions(ctx, options.Directory, project, transport, true)
}

func envValue(env []string, key string) string {
	prefix := key + "="
	for i := len(env) - 1; i >= 0; i-- {
		if value, ok := strings.CutPrefix(env[i], prefix); ok {
			return value
		}
	}
	return ""
}
