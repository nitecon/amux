package worker

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"time"

	"github.com/nitecon/amux/conversation"
	"github.com/nitecon/amux/hidewindow"
	"github.com/nitecon/amux/identity/agent"
	"github.com/nitecon/amux/storage"
)

// ProviderExecutable checks the user-local binary directory used by desktop
// launches that do not inherit an interactive shell's PATH.
func ProviderExecutable(name string) string {
	if _, err := exec.LookPath(name); err == nil {
		return name
	}
	if home, err := os.UserHomeDir(); err == nil {
		file := name
		if runtime.GOOS == "windows" {
			file += ".exe"
		}
		if path, err := exec.LookPath(filepath.Join(home, ".local", "bin", file)); err == nil {
			return path
		}
	}
	return name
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
