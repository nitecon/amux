package startup

import (
	"strings"
	"testing"
)

func TestCheckoutInstructionOmitsOrdinaryCheckout(t *testing.T) {
	if text := CheckoutInstruction(t.TempDir()); strings.Contains(text, "another worktree") {
		t.Fatalf("ordinary directory received managed-worktree guidance: %q", text)
	}
}

func TestContextPlacesToolsFirstBlockNearTopWithoutDuplication(t *testing.T) {
	fullTools := Tools{Code: true, Search: true, Files: true, Memory: true, Patterns: true, Messages: true}
	fullBlock := strings.Join([]string{
		"- Use Amux MCP tools first for project file operations. Use shell commands only when the built-in tools cannot perform the required operation.",
		"- Explore code before reading entire files: use code_search, code_symbols, and code_symbol; use code_read for specific files or line ranges.",
		"- Search and edit files with grep, sed, and file_ops. Preview substitutions before applying writes.",
		"- Read Markdown documentation with doc_outline, then doc_section for the relevant headings.",
		"- Consult existing knowledge with memory_context, memory_search, and memory_get; use memory_okf_list for OKF documents and pattern_search for established patterns.",
		"- Keep shell use focused on builds, tests, Git, and operations unsupported by Amux MCP.",
	}, "\n")

	tests := []struct {
		name           string
		render         func() string
		wantPrefix     string
		wantContains   []string
		wantAbsent     []string
		wantSingleOnce []string
	}{
		{
			name: "task session with full catalog",
			render: func() string {
				return Context(fullTools, "")
			},
			wantPrefix: sessionGuidanceHeader + "\n" + fullBlock + "\n\nUse the configured amux MCP server for task tracking.",
			wantContains: []string{
				"complete_work",
				"Asking the user is the last resort.",
				"memory_store",
				"memory_update",
				"authorized project communication",
			},
			wantSingleOnce: []string{"code_search", "code_symbols", "code_read", "grep, sed, and file_ops", "doc_outline", "doc_section", "memory_context", "memory_search", "memory_get", "memory_okf_list", "pattern_search"},
		},
		{
			name: "local conversation with full catalog",
			render: func() string {
				return LocalConversationContext(fullTools, "")
			},
			wantPrefix: sessionGuidanceHeader + "\n" + fullBlock + "\n\nLocal conversations can inspect tasks",
			wantContains: []string{
				"task_delegate",
				"memory_store",
				"authorized project communication",
			},
			wantSingleOnce: []string{"code_search", "grep", "doc_outline", "memory_search", "pattern_search"},
		},
		{
			name: "unbound session omits gateway-only patterns and messages",
			render: func() string {
				return UnboundContext(Tools{Code: true, Search: true, Files: true, Memory: true})
			},
			wantPrefix: sessionGuidanceHeader + "\n- Use Amux MCP tools first for project file operations.",
			wantContains: []string{
				"- Search and edit files with grep, sed, and file_ops. Preview substitutions before applying writes.",
				"- Consult existing knowledge with memory_context, memory_search, and memory_get; use memory_okf_list for OKF documents.",
				"Explore the selected checkout with the available tools.",
			},
			wantAbsent: []string{"pattern_search", "authorized project communication", "complete_work"},
		},
		{
			name: "checkout-only tools omit memory and pattern bullets",
			render: func() string {
				return Context(Tools{Code: true, Search: true, Files: true}, "")
			},
			wantPrefix: sessionGuidanceHeader + "\n- Use Amux MCP tools first for project file operations.",
			wantContains: []string{
				"- Explore code before reading entire files: use code_search, code_symbols, and code_symbol; use code_read for specific files or line ranges.",
				"- Search and edit files with grep, sed, and file_ops. Preview substitutions before applying writes.",
				"- Read Markdown documentation with doc_outline, then doc_section for the relevant headings.",
				"- Keep shell use focused on builds, tests, Git, and operations unsupported by Amux MCP.",
			},
			wantAbsent: []string{"memory_search", "memory_context", "memory_okf_list", "pattern_search", "memory_store"},
		},
		{
			name: "empty tools keeps session coordination guidance intact",
			render: func() string {
				return Context(Tools{}, "")
			},
			wantPrefix:   SessionGuidance + "\n",
			wantContains: []string{"complete_work", "Asking the user is the last resort."},
			wantAbsent:   []string{"Use Amux MCP tools first"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := tt.render()
			if !strings.HasPrefix(got, tt.wantPrefix) {
				t.Errorf("prefix mismatch\n Recv: %q\n Want prefix: %q", got, tt.wantPrefix)
			}
			for _, want := range tt.wantContains {
				if !strings.Contains(got, want) {
					t.Errorf("missing %q in %q", want, got)
				}
			}
			for _, absent := range tt.wantAbsent {
				if strings.Contains(got, absent) {
					t.Errorf("unexpected %q in %q", absent, got)
				}
			}
			for _, once := range tt.wantSingleOnce {
				if count := strings.Count(got, once); count != 1 {
					t.Errorf("strings.Count(got, %q)\n Recv: %#v\n Want %#v", once, count, 1)
				}
			}
		})
	}
}
