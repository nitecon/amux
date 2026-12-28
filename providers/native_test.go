package providers

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nitecon/amux/providers/process"
)

func TestCodexInstructionsRequireManagedAmuxMCP(t *testing.T) {
	project := t.TempDir()
	t.Setenv("CODEX_HOME", filepath.Join(project, "codex"))
	t.Setenv("AMUX_BUNDLED_DIR", filepath.Join(project, "no-helpers"))
	t.Setenv("AMUX_DESKTOP_GUIDANCE", "")
	if err := os.Unsetenv("AMUX_DESKTOP_GUIDANCE"); err != nil {
		t.Fatal(err)
	}
	for _, mcp := range []*process.MCPConfig{nil, {Command: "other-mcp"}, {Env: map[string]string{process.ManagedMCPEnv: "0"}}} {
		if got := codexInstructions(context.Background(), StartOptions{Directory: project, MCP: mcp}); got != "" {
			t.Fatalf("unmanaged MCP got Amux guidance: %q", got)
		}
	}
	mcp := &process.MCPConfig{Env: map[string]string{process.ManagedMCPEnv: "1"}}
	if got := codexInstructions(context.Background(), StartOptions{Directory: project, MCP: mcp}); !strings.Contains(got, "code_search") || !strings.Contains(got, "code_symbols") {
		t.Fatalf("managed MCP missing native tool guidance: %q", got)
	}
}
