package worker

import (
	"context"
	"encoding/json"
	"time"

	"github.com/nitecon/amux/conversation"
	"github.com/nitecon/amux/hidewindow"
	"github.com/nitecon/amux/identity/agent"
	"github.com/nitecon/amux/providers/process"
	"github.com/nitecon/amux/storage"
)

// ProviderExecutable resolves provider commands for desktop and headless clients.
func ProviderExecutable(name string) string {
	return process.Executable(name)
}

func ProviderAvailable(parent context.Context, provider, directory string) bool {
	ctx, cancel := context.WithTimeout(parent, 10*time.Second)
	defer cancel()
	switch provider {
	case "claude":
		command := process.CommandContext(ctx, "claude", "auth", "status", "--json")
		hidewindow.Apply(command)
		data, err := command.Output()
		var status struct {
			LoggedIn bool `json:"loggedIn"`
		}
		return err == nil && json.Unmarshal(data, &status) == nil && status.LoggedIn
	case "codex":
		command := process.CommandContext(ctx, "codex", "login", "status")
		hidewindow.Apply(command)
		return command.Run() == nil
	case "antigravity":
		session, err := OpenNative(ctx, storage.WorkerRun{
			Directory: directory, Owner: agent.Origin{Provider: provider},
			Command: []string{ProviderExecutable("agy"), "acp", "--stdio"},
		}, func(context.Context, conversation.Event) error { return nil })
		if err != nil {
			return false
		}
		_ = session.Close()
		return true
	default:
		return false
	}
}
