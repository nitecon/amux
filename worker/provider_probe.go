package worker

import (
	"context"
	"encoding/json"
	"os/exec"
	"time"

	"github.com/nitecon/amux/desktop/hidewindow"
	"github.com/nitecon/amux/providers/process"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/worker/conversation"
	"github.com/nitecon/amux/worker/identity/agent"
)

// ProviderExecutable checks the user-local binary directory used by desktop
// launches that do not inherit an interactive shell's PATH.
func ProviderExecutable(name string) string {
	return process.Executable(name)
}

func ProviderAvailable(parent context.Context, provider, directory string) bool {
	ctx, cancel := context.WithTimeout(parent, 10*time.Second)
	defer cancel()
	switch provider {
	case "claude":
		command := exec.CommandContext(ctx, ProviderExecutable("claude"), "auth", "status", "--json")
		hidewindow.Apply(command)
		data, err := command.Output()
		var status struct {
			LoggedIn bool `json:"loggedIn"`
		}
		return err == nil && json.Unmarshal(data, &status) == nil && status.LoggedIn
	case "codex":
		command := exec.CommandContext(ctx, ProviderExecutable("codex"), "login", "status")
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
