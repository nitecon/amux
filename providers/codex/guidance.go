package codex

import (
	"context"
	"os"
	"path/filepath"
	"strings"

	"github.com/nitecon/amux/bundledtools"
	"github.com/nitecon/amux/memory"
	"github.com/nitecon/amux/startupguidance"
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
	_, memoryTools := bundledtools.Path("", os.Getenv("AMUX_BUNDLED_DIR"), "memory")
	memoryTools = memoryTools || (transport != nil && project != "")
	return startupguidance.ContextForCheckout(directory, startupguidance.Tools{Code: true, Search: true, Memory: memoryTools}, memories)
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
