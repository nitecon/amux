package mcp

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	gatewayclient "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/memory"
	"github.com/nitecon/amux/providers/process"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/worker"
	"github.com/nitecon/amux/worker/identity/agent"
)

type startupRecallFixture func(context.Context, string, memory.RetrievalRequest) (*memory.RetrievalResponse, error)

func (f startupRecallFixture) RetrieveMemories(ctx context.Context, project string, request memory.RetrievalRequest) (*memory.RetrievalResponse, error) {
	return f(ctx, project, request)
}

func TestMCPStartupUsesBoundProjectForNativeRecall(t *testing.T) {
	project := "gateway-project"
	called := false
	recall := startupRecallFixture(func(_ context.Context, scope string, req memory.RetrievalRequest) (*memory.RetrievalResponse, error) {
		called = true
		if scope != project || req.Limit != 5 {
			t.Fatalf("scope %q request %+v", scope, req)
		}
		return &memory.RetrievalResponse{Results: []memory.RetrievalResult{{Memory: storage.GatewayMemory{ProjectIdent: scope, Content: "gateway recall"}}}}, nil
	})
	directory := t.TempDir()
	got := nativeMCPStartupInstructions(t.Context(), directory, false, nil, recall, project)
	if !called || !strings.Contains(got, "[bound project: gateway-project] gateway recall") {
		t.Fatalf("startup instructions: %q", got)
	}
}

func TestManagedMCPGuidanceSkipsStartupRecall(t *testing.T) {
	t.Setenv(process.ManagedMCPEnv, "1")
	t.Setenv("AMUX_DESKTOP_GUIDANCE", "")
	if err := os.Unsetenv("AMUX_DESKTOP_GUIDANCE"); err != nil {
		t.Fatal(err)
	}
	called := false
	recall := startupRecallFixture(func(context.Context, string, memory.RetrievalRequest) (*memory.RetrievalResponse, error) {
		called = true
		return nil, nil
	})
	got := mcpStartupInstructionsFor(t.Context(), "claude", "", t.TempDir(), false, []storage.TaskTool{{Name: "memory_get"}, {Name: "memory_store"}, {Name: "memory_update"}, {Name: "memory_search"}}, recall, "project")
	if called || !strings.Contains(got, "memory_get") {
		t.Fatalf("managed startup: called=%v guidance=%q", called, got)
	}
}

func TestMCPStartupInstructionsRespectCodexAndDesktopPrecedence(t *testing.T) {
	key := "AMUX_DESKTOP_GUIDANCE"
	prior, hadPrior := os.LookupEnv(key)
	defer func() {
		if hadPrior {
			_ = os.Setenv(key, prior)
		} else {
			_ = os.Unsetenv(key)
		}
	}()
	directory := t.TempDir()

	_ = os.Unsetenv(key)
	if got := mcpStartupInstructionsFor(context.Background(), "", "codex", directory, false, nil, nil, ""); got != "" {
		t.Fatalf("standalone Codex got duplicate MCP instructions: %q", got)
	}
	if got := mcpStartupInstructionsFor(context.Background(), "claude", "codex", directory, false, nil, nil, ""); !strings.Contains(got, "complete_work") {
		t.Fatal("explicit native provider did not take precedence over inherited provider")
	}
	if err := os.Setenv(key, ""); err != nil {
		t.Fatal(err)
	}
	if got := mcpStartupInstructionsFor(context.Background(), "claude", "", directory, false, nil, nil, ""); got != "" {
		t.Fatalf("present empty desktop guidance did not suppress MCP instructions: %q", got)
	}
}

func TestMCPStartupGuidanceMatchesHelperFreeCatalog(t *testing.T) {
	project := t.TempDir()
	t.Setenv("AMUX_BUNDLED_DIR", filepath.Join(project, "no-helpers"))
	t.Setenv("AMUX_DESKTOP_GUIDANCE", "")
	if err := os.Unsetenv("AMUX_DESKTOP_GUIDANCE"); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name         string
		provider     string
		client       *gatewayclient.Client
		standalone   bool
		wantEmpty    bool
		wantContains []string
		wantAbsent   []string
		wantBefore   string
		wantAfter    string
	}{
		{
			name:       "unbound local catalog omits gateway-only tools",
			provider:   "claude",
			client:     nil,
			standalone: true,
			wantContains: []string{
				"- Use Amux MCP tools first for project file operations. Use shell commands only when the built-in tools cannot perform the required operation.",
				"- Explore code before reading entire files: use code_search, code_symbols, and code_symbol; use code_read for specific files or line ranges.",
				"- Search and edit files with grep, sed, and file_ops. Preview substitutions before applying writes.",
				"- Read Markdown documentation with doc_outline, then doc_section for the relevant headings.",
				"- Consult existing knowledge with memory_context, memory_search, and memory_get; use memory_okf_list for OKF documents.",
				"- Keep shell use focused on builds, tests, Git, and operations unsupported by Amux MCP.",
			},
			wantAbsent: []string{"task_claim", "task_create", "complete_work", "pattern_search", "authorized project communication"},
			wantBefore: "- Use Amux MCP tools first for project file operations.",
			wantAfter:  "Explore the selected checkout with the available tools.",
		},
		{
			name:       "claude gateway task session includes full tools-first block near top",
			provider:   "claude",
			client:     &gatewayclient.Client{},
			standalone: false,
			wantContains: []string{
				"- Use Amux MCP tools first for project file operations. Use shell commands only when the built-in tools cannot perform the required operation.",
				"- Explore code before reading entire files: use code_search, code_symbols, and code_symbol; use code_read for specific files or line ranges.",
				"- Search and edit files with grep, sed, and file_ops. Preview substitutions before applying writes.",
				"- Read Markdown documentation with doc_outline, then doc_section for the relevant headings.",
				"- Consult existing knowledge with memory_context, memory_search, and memory_get; use memory_okf_list for OKF documents and pattern_search for established patterns.",
				"- Keep shell use focused on builds, tests, Git, and operations unsupported by Amux MCP.",
				"complete_work",
				"authorized project communication",
			},
			wantBefore: "- Use Amux MCP tools first for project file operations.",
			wantAfter:  "Use the configured amux MCP server for task tracking.",
		},
		{
			name:       "antigravity gateway task session includes full tools-first block near top",
			provider:   "antigravity",
			client:     &gatewayclient.Client{},
			standalone: false,
			wantContains: []string{
				"- Use Amux MCP tools first for project file operations. Use shell commands only when the built-in tools cannot perform the required operation.",
				"- Search and edit files with grep, sed, and file_ops. Preview substitutions before applying writes.",
				"- Consult existing knowledge with memory_context, memory_search, and memory_get; use memory_okf_list for OKF documents and pattern_search for established patterns.",
				"complete_work",
			},
			wantBefore: "- Use Amux MCP tools first for project file operations.",
			wantAfter:  "Use the configured amux MCP server for task tracking.",
		},
		{
			name:       "standalone local conversation includes full tools-first block near top",
			provider:   "claude",
			client:     &gatewayclient.Client{},
			standalone: true,
			wantContains: []string{
				"- Use Amux MCP tools first for project file operations. Use shell commands only when the built-in tools cannot perform the required operation.",
				"- Consult existing knowledge with memory_context, memory_search, and memory_get; use memory_okf_list for OKF documents and pattern_search for established patterns.",
				"Local conversations can inspect tasks",
			},
			wantBefore: "- Use Amux MCP tools first for project file operations.",
			wantAfter:  "Local conversations can inspect tasks",
		},
		{
			name:       "codex suppresses duplicate MCP startup instructions",
			provider:   "codex",
			client:     &gatewayclient.Client{},
			standalone: false,
			wantEmpty:  true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("AMUX_AGENT_PROVIDER", tt.provider)
			binding := worker.HandoffBinding{Directory: project, Owner: agent.Origin{Provider: tt.provider}}
			catalog := mcpTools(context.Background(), tt.client, binding, project, nil, tt.standalone)
			if tt.wantEmpty {
				if catalog.instructions != "" {
					t.Errorf("mcpTools(%s).instructions\n Recv: %#v\n Want %#v", tt.provider, catalog.instructions, "")
				}
				return
			}
			for _, want := range tt.wantContains {
				if !strings.Contains(catalog.instructions, want) {
					t.Errorf("missing %q in %q", want, catalog.instructions)
				}
			}
			for _, absent := range tt.wantAbsent {
				if strings.Contains(catalog.instructions, absent) {
					t.Errorf("unexpected %q in %q", absent, catalog.instructions)
				}
			}
			if tt.wantBefore != "" && tt.wantAfter != "" {
				before := strings.Index(catalog.instructions, tt.wantBefore)
				after := strings.Index(catalog.instructions, tt.wantAfter)
				if before < 0 || after < 0 || before >= after {
					t.Errorf("ordering mismatch: %q (%d) should precede %q (%d) in %q", tt.wantBefore, before, tt.wantAfter, after, catalog.instructions)
				}
			}
		})
	}
}

func TestMCPStartupGuidanceIsNotSuppressedByMemoryHookConfiguration(t *testing.T) {
	project := t.TempDir()
	configDirectory := filepath.Join(project, ".claude")
	t.Setenv("CLAUDE_CONFIG_DIR", configDirectory)
	if err := os.MkdirAll(configDirectory, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configDirectory, "settings.json"), []byte(`{"hooks":["memory hook --agent claude"]}`), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AMUX_BUNDLED_DIR", filepath.Join(t.TempDir(), "missing"))
	t.Setenv("AMUX_DESKTOP_GUIDANCE", "")
	if err := os.Unsetenv("AMUX_DESKTOP_GUIDANCE"); err != nil {
		t.Fatal(err)
	}
	got := nativeMCPStartupInstructions(context.Background(), project, false, nil, nil, "")
	if !strings.Contains(got, "[Amux session guidance]") {
		t.Fatalf("hook config suppressed Amux startup guidance: %q", got)
	}
}
