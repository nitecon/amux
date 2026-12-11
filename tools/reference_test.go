package tools

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// referenceAgentToolsEnv confines all pinned agent-tools state and user
// configuration to a temporary directory for one parity test.
func referenceAgentToolsEnv(t *testing.T, overrides ...string) []string {
	t.Helper()
	root := t.TempDir()
	values := map[string]string{
		"HOME":                   filepath.Join(root, "home"),
		"USERPROFILE":            filepath.Join(root, "home"),
		"XDG_DATA_HOME":          filepath.Join(root, "xdg-data"),
		"XDG_CONFIG_HOME":        filepath.Join(root, "xdg-config"),
		"XDG_CACHE_HOME":         filepath.Join(root, "xdg-cache"),
		"AGENT_TOOLS_STATE_DIR":  filepath.Join(root, "agent-tools-state"),
		"AGENT_TOOLS_NO_UPDATE":  "1",
		"AGENT_MEMORY_NO_UPDATE": "1",
		"GIT_CONFIG_NOSYSTEM":    "1",
	}
	for _, override := range overrides {
		key, value, ok := strings.Cut(override, "=")
		if !ok || key == "" {
			t.Fatalf("invalid reference environment override %q", override)
		}
		for existing := range values {
			if strings.EqualFold(existing, key) {
				key = existing
				break
			}
		}
		values[key] = value
	}
	env := make([]string, 0, len(os.Environ())+len(values))
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		replaced := false
		for selected := range values {
			if strings.EqualFold(selected, key) {
				replaced = true
				break
			}
		}
		if !replaced {
			env = append(env, entry)
		}
	}
	for _, key := range []string{"HOME", "USERPROFILE", "XDG_DATA_HOME", "XDG_CONFIG_HOME", "XDG_CACHE_HOME", "AGENT_TOOLS_STATE_DIR", "AGENT_TOOLS_NO_UPDATE", "AGENT_MEMORY_NO_UPDATE", "GIT_CONFIG_NOSYSTEM"} {
		if value, ok := values[key]; ok {
			env = append(env, key+"="+value)
			delete(values, key)
		}
	}
	for key, value := range values {
		env = append(env, key+"="+value)
	}
	return env
}
