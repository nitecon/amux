package mcp

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	gatewayclient "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/identity/agent"
	"github.com/nitecon/amux/memory"
	"github.com/nitecon/amux/providers/process"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/worker"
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
	runner := bundledToolRunner{Directory: t.TempDir()}
	got := nativeMCPStartupInstructions(t.Context(), runner, false, nil, recall, project)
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
	got := mcpStartupInstructionsFor(t.Context(), "claude", "", bundledToolRunner{Directory: t.TempDir()}, false, []storage.TaskTool{{Name: "memory_get"}, {Name: "memory_store"}, {Name: "memory_update"}, {Name: "memory_search"}}, recall, "project")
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
	runner := bundledToolRunner{Executable: filepath.Join(t.TempDir(), "amux")}

	_ = os.Unsetenv(key)
	if got := mcpStartupInstructionsFor(context.Background(), "", "codex", runner, false, nil, nil, ""); got != "" {
		t.Fatalf("standalone Codex got duplicate MCP instructions: %q", got)
	}
	if got := mcpStartupInstructionsFor(context.Background(), "claude", "codex", runner, false, nil, nil, ""); !strings.Contains(got, "submit_work") {
		t.Fatal("explicit native provider did not take precedence over inherited provider")
	}
	if err := os.Setenv(key, ""); err != nil {
		t.Fatal(err)
	}
	if got := mcpStartupInstructionsFor(context.Background(), "claude", "", runner, false, nil, nil, ""); got != "" {
		t.Fatalf("present empty desktop guidance did not suppress MCP instructions: %q", got)
	}
}

func TestMCPStartupGuidanceMatchesHelperFreeCatalog(t *testing.T) {
	project := t.TempDir()
	t.Setenv("AMUX_BUNDLED_DIR", filepath.Join(project, "no-helpers"))
	t.Setenv("AMUX_AGENT_PROVIDER", "claude")
	t.Setenv("AMUX_DESKTOP_GUIDANCE", "")
	if err := os.Unsetenv("AMUX_DESKTOP_GUIDANCE"); err != nil {
		t.Fatal(err)
	}
	binding := worker.HandoffBinding{Directory: project, Owner: agent.Origin{Provider: "claude"}}
	for _, tc := range []struct {
		name       string
		client     *gatewayclient.Client
		wantSearch bool
	}{
		{"local", nil, true}, {"gateway", &gatewayclient.Client{}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			catalog := mcpTools(context.Background(), tc.client, binding, project, "", nil, tc.client == nil)
			if !strings.Contains(catalog.instructions, "code_symbols") || !strings.Contains(catalog.instructions, "doc_outline") {
				t.Fatalf("missing native checkout hints: %q", catalog.instructions)
			}
			if got := strings.Contains(catalog.instructions, "code_search"); got != tc.wantSearch {
				t.Fatalf("search hint=%v, want %v: %q", got, tc.wantSearch, catalog.instructions)
			}
			if got := strings.Contains(catalog.instructions, "memory_get"); !got {
				t.Fatalf("native memory guidance=%v, client=%v: %q", got, tc.client != nil, catalog.instructions)
			}
			if tc.client == nil && (strings.Contains(catalog.instructions, "task_claim") || strings.Contains(catalog.instructions, "task_create") || strings.Contains(catalog.instructions, "submit_work")) {
				t.Fatalf("unbound instructions mention unavailable task mutations: %q", catalog.instructions)
			}
			if got := strings.Contains(catalog.instructions, "authorized project communication"); got != (tc.client != nil) {
				t.Fatalf("message guidance=%v, client=%v: %q", got, tc.client != nil, catalog.instructions)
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
	got := nativeMCPStartupInstructions(context.Background(), bundledToolRunner{Directory: project, Executable: filepath.Join(project, "amux")}, false, nil, nil, "")
	if !strings.Contains(got, "[Amux session guidance]") {
		t.Fatalf("hook config suppressed Amux startup guidance: %q", got)
	}
}
