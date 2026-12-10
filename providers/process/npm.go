package process

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// npmCommand runs the provider's npm entry point directly. npm's Windows
// launchers are batch scripts and cannot be launched by CreateProcess.
func npmCommand(path string, args, directories []string) (string, []string) {
	resolved, err := exec.LookPath(path)
	if err != nil || !strings.EqualFold(filepath.Ext(resolved), ".cmd") {
		return path, args
	}
	provider := strings.ToLower(strings.TrimSuffix(filepath.Base(resolved), filepath.Ext(resolved)))
	var scope, name string
	switch provider {
	case "codex":
		scope, name = "@openai", "codex"
	case "claude":
		scope, name = "@anthropic-ai", "claude-code"
	default:
		return path, args
	}
	bin := filepath.Dir(resolved)
	root := filepath.Join(bin, "node_modules", scope, name)
	raw, err := os.ReadFile(filepath.Join(root, "package.json"))
	if err != nil {
		return path, args
	}
	var pkg struct {
		Bin json.RawMessage `json:"bin"`
	}
	if json.Unmarshal(raw, &pkg) != nil {
		return path, args
	}
	var entry string
	if json.Unmarshal(pkg.Bin, &entry) != nil {
		var bins map[string]string
		_ = json.Unmarshal(pkg.Bin, &bins)
		entry = bins[provider]
	}
	if !filepath.IsLocal(entry) {
		return path, args
	}
	entry = filepath.Join(root, entry)
	if strings.EqualFold(filepath.Ext(entry), ".exe") {
		return entry, args
	}
	node, err := exec.LookPath(filepath.Join(bin, "node.exe"))
	if err != nil {
		node = executable("node.exe", directories)
	}
	return node, append([]string{entry}, args...)
}
