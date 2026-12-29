package codex

import (
	"context"
	"github.com/nitecon/amux/desktop/wizards/startup"
	"github.com/nitecon/amux/memory"
	"os"
	"path/filepath"
	"strings"
)

// DeveloperInstructions supplies Amux guidance when the user has no existing instructions.
func DeveloperInstructions(ctx context.Context, directory, project string, transport memory.RetrievalTransport, managed bool) string {
	if _, present := os.LookupEnv("AMUX_DESKTOP_GUIDANCE"); present || codexConfigHasDeveloperInstructions(directory) {
		return ""
	}
	memories := ""
	if !managed {
		memories = memory.StartupRecall(ctx, transport, project)
	}

	gatewayTools := (transport != nil || managed) && project != ""
	return startup.ContextForCheckout(directory, startup.Tools{
		Code:     true,
		Search:   true,
		Files:    true,
		Memory:   gatewayTools,
		Patterns: gatewayTools,
		Messages: gatewayTools,
	}, memories)
}

func codexConfigHasDeveloperInstructions(project string) bool {
	paths := []string{}
	configHome := os.Getenv("CODEX_HOME")
	if configHome == "" {
		if home, err := os.UserHomeDir(); err == nil {
			configHome = filepath.Join(home, ".codex")
		}
	}
	if configHome != "" {
		paths = append(paths, filepath.Join(configHome, "config.toml"))
	}
	for directory := project; directory != ""; directory = filepath.Dir(directory) {
		paths = append(paths, filepath.Join(directory, ".codex", "config.toml"))
		parent := filepath.Dir(directory)
		if parent == directory {
			break
		}
	}
	for _, path := range paths {
		contents, err := os.ReadFile(path)
		if err == nil && strings.Contains(string(contents), "developer_instructions") {
			return true
		}
	}
	return false
}
