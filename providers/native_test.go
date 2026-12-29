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
	tests := []struct {
		name         string
		options      StartOptions
		wantEmpty    bool
		wantContains []string
		wantAbsent   []string
	}{
		{
			name:      "nil MCP receives no guidance",
			options:   StartOptions{Directory: project},
			wantEmpty: true,
		},
		{
			name:      "unmanaged MCP command receives no guidance",
			options:   StartOptions{Directory: project, MCP: &process.MCPConfig{Command: "other-mcp"}},
			wantEmpty: true,
		},
		{
			name:      "disabled managed flag receives no guidance",
			options:   StartOptions{Directory: project, MCP: &process.MCPConfig{Env: map[string]string{process.ManagedMCPEnv: "0"}}},
			wantEmpty: true,
		},
		{
			name:    "managed MCP without project advertises checkout tools-first guidance",
			options: StartOptions{Directory: project, MCP: &process.MCPConfig{Env: map[string]string{process.ManagedMCPEnv: "1"}}},
			wantContains: []string{
				"- Use Amux MCP tools first for project file operations.",
				"code_search",
				"code_symbols",
				"grep, sed, and file_ops",
			},
			wantAbsent: []string{"memory_search", "pattern_search"},
		},
		{
			name: "managed MCP with worker env project advertises full tools-first guidance",
			options: StartOptions{
				Directory: project,
				Env:       []string{"AMUX_GATEWAY_PROJECT=amux"},
				MCP:       &process.MCPConfig{Env: map[string]string{process.ManagedMCPEnv: "1"}},
			},
			wantContains: []string{
				"- Use Amux MCP tools first for project file operations. Use shell commands only when the built-in tools cannot perform the required operation.",
				"- Explore code before reading entire files: use code_search, code_symbols, and code_symbol; use code_read for specific files or line ranges.",
				"- Search and edit files with grep, sed, and file_ops. Preview substitutions before applying writes.",
				"- Read Markdown documentation with doc_outline, then doc_section for the relevant headings.",
				"- Consult existing knowledge with memory_context, memory_search, and memory_get; use memory_okf_list for OKF documents and pattern_search for established patterns.",
				"- Keep shell use focused on builds, tests, Git, and operations unsupported by Amux MCP.",
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := codexInstructions(context.Background(), tt.options)
			if tt.wantEmpty {
				if got != "" {
					t.Errorf("codexInstructions()\n Recv: %#v\n Want %#v", got, "")
				}
				return
			}
			for _, want := range tt.wantContains {
				if !strings.Contains(got, want) {
					t.Errorf("codexInstructions() missing %q in %q", want, got)
				}
			}
			for _, absent := range tt.wantAbsent {
				if strings.Contains(got, absent) {
					t.Errorf("codexInstructions() unexpectedly contained %q in %q", absent, got)
				}
			}
		})
	}
}
