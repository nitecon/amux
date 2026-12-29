package codex

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nitecon/amux/memory"
	"github.com/nitecon/amux/storage"
)

type testRecall func(context.Context, string, memory.RetrievalRequest) (*memory.RetrievalResponse, error)

func (f testRecall) RetrieveMemories(ctx context.Context, project string, request memory.RetrievalRequest) (*memory.RetrievalResponse, error) {
	return f(ctx, project, request)
}

func TestDeveloperInstructionsRecallUsesBoundProject(t *testing.T) {
	directory := t.TempDir()
	t.Setenv("CODEX_HOME", filepath.Join(directory, "empty"))
	t.Setenv("AMUX_DESKTOP_GUIDANCE", "")
	if err := os.Unsetenv("AMUX_DESKTOP_GUIDANCE"); err != nil {
		t.Fatal(err)
	}
	called := false
	recall := testRecall(func(_ context.Context, project string, request memory.RetrievalRequest) (*memory.RetrievalResponse, error) {
		called = true
		if project != "bound-project" || request.Limit != 5 {
			t.Fatalf("wrong scope: %q %+v", project, request)
		}
		return &memory.RetrievalResponse{Results: []memory.RetrievalResult{{Memory: storage.GatewayMemory{ProjectIdent: project, Content: "bound guidance fact"}}}}, nil
	})
	got := DeveloperInstructions(t.Context(), directory, "bound-project", recall, false)
	if !called || !strings.Contains(got, "[bound project: bound-project] bound guidance fact") {
		t.Fatalf("guidance: %q", got)
	}
	called = false
	got = DeveloperInstructions(t.Context(), directory, "bound-project", recall, true)
	if called || strings.Contains(got, "bound guidance fact") || !strings.Contains(got, "memory_get") {
		t.Fatalf("managed guidance lost tools or performed startup recall: %q", got)
	}
}

func TestCodexDeveloperInstructionsPreserveUserAndAncestorConfiguration(t *testing.T) {
	root := t.TempDir()
	project := filepath.Join(root, "repo", "nested")
	if err := os.MkdirAll(project, 0700); err != nil {
		t.Fatal(err)
	}
	configHome := filepath.Join(root, "codex-home")
	t.Setenv("CODEX_HOME", configHome)
	t.Setenv("AMUX_BUNDLED_DIR", filepath.Join(root, "no-bundles"))
	t.Setenv("AMUX_DESKTOP_GUIDANCE", "")
	if got := DeveloperInstructions(context.Background(), project, "", nil, false); got != "" {
		t.Fatalf("present desktop guidance should suppress launch injection: %q", got)
	}
	if err := os.Unsetenv("AMUX_DESKTOP_GUIDANCE"); err != nil {
		t.Fatal(err)
	}
	if got := DeveloperInstructions(context.Background(), project, "", nil, false); !strings.Contains(got, "[Amux session guidance]") {
		t.Fatalf("missing default Amux launch guidance: %q", got)
	}

	if err := os.MkdirAll(configHome, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configHome, "config.toml"), []byte("[profiles.work]\ndeveloper_instructions = 'keep mine'\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if got := DeveloperInstructions(context.Background(), project, "", nil, false); got != "" {
		t.Fatalf("user profile developer instructions were replaced: %q", got)
	}
	if err := os.Remove(filepath.Join(configHome, "config.toml")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configHome, "config.toml"), []byte("developer_instructions = 'preserve direct user instructions'\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if got := DeveloperInstructions(context.Background(), project, "", nil, false); got != "" {
		t.Fatalf("direct user developer instructions were replaced: %q", got)
	}
	if err := os.Remove(filepath.Join(configHome, "config.toml")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(configHome, 0700); err != nil {
		t.Fatal(err)
	}
	hookConfig := filepath.Join(configHome, "config.toml")
	if err := os.WriteFile(hookConfig, []byte("[[hooks.UserPromptSubmit]]\ncommand = 'memory hook --agent codex'\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if got := DeveloperInstructions(context.Background(), project, "", nil, false); !strings.Contains(got, "[Amux session guidance]") {
		t.Fatalf("memory hook config suppressed source-required Codex startup context: %q", got)
	}
	if err := os.Remove(hookConfig); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "repo", ".codex"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "repo", ".codex", "config.toml"), []byte("developer_instructions = 'project instruction'\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if got := DeveloperInstructions(context.Background(), project, "", nil, false); got != "" {
		t.Fatalf("ancestor project developer instructions were replaced: %q", got)
	}
}

func TestDeveloperInstructionsAdvertiseAvailableNativeTools(t *testing.T) {
	project := t.TempDir()
	t.Setenv("CODEX_HOME", filepath.Join(project, "codex"))
	t.Setenv("AMUX_BUNDLED_DIR", filepath.Join(project, "no-helpers"))
	t.Setenv("AMUX_DESKTOP_GUIDANCE", "")
	if err := os.Unsetenv("AMUX_DESKTOP_GUIDANCE"); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name         string
		projectID    string
		managed      bool
		wantContains []string
		wantAbsent   []string
	}{
		{
			name:      "unmanaged without gateway project advertises checkout tools only",
			projectID: "",
			managed:   false,
			wantContains: []string{
				"- Use Amux MCP tools first for project file operations. Use shell commands only when the built-in tools cannot perform the required operation.",
				"- Explore code before reading entire files: use code_search, code_symbols, and code_symbol; use code_read for specific files or line ranges.",
				"- Search and edit files with grep, sed, and file_ops. Preview substitutions before applying writes.",
				"- Read Markdown documentation with doc_outline, then doc_section for the relevant headings.",
				"- Keep shell use focused on builds, tests, Git, and operations unsupported by Amux MCP.",
				"Use the configured amux MCP server for task tracking.",
			},
			wantAbsent: []string{"memory_search", "memory_context", "memory_okf_list", "pattern_search"},
		},
		{
			name:      "managed bound project advertises full tools-first block near top",
			projectID: "bound-project",
			managed:   true,
			wantContains: []string{
				"- Use Amux MCP tools first for project file operations. Use shell commands only when the built-in tools cannot perform the required operation.",
				"- Explore code before reading entire files: use code_search, code_symbols, and code_symbol; use code_read for specific files or line ranges.",
				"- Search and edit files with grep, sed, and file_ops. Preview substitutions before applying writes.",
				"- Read Markdown documentation with doc_outline, then doc_section for the relevant headings.",
				"- Consult existing knowledge with memory_context, memory_search, and memory_get; use memory_okf_list for OKF documents and pattern_search for established patterns.",
				"- Keep shell use focused on builds, tests, Git, and operations unsupported by Amux MCP.",
				"Use the configured amux MCP server for task tracking.",
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := DeveloperInstructions(context.Background(), project, tt.projectID, nil, tt.managed)
			for _, want := range tt.wantContains {
				if !strings.Contains(got, want) {
					t.Errorf("DeveloperInstructions(%q, %v) missing %q in %q", tt.projectID, tt.managed, want, got)
				}
			}
			for _, absent := range tt.wantAbsent {
				if strings.Contains(got, absent) {
					t.Errorf("DeveloperInstructions(%q, %v) unexpectedly contained %q in %q", tt.projectID, tt.managed, absent, got)
				}
			}
			if toolsIdx, coordIdx := strings.Index(got, "- Use Amux MCP tools first"), strings.Index(got, "Use the configured amux MCP server for task tracking."); toolsIdx < 0 || coordIdx < 0 || toolsIdx >= coordIdx {
				t.Errorf("tools-first block (%d) should precede coordination guidance (%d) in %q", toolsIdx, coordIdx, got)
			}
		})
	}
}
