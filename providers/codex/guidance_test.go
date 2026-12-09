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
	bundle := filepath.Join(project, "old-helpers")
	if err := os.Mkdir(bundle, 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"memory", "memory.exe"} {
		if err := os.WriteFile(filepath.Join(bundle, name), []byte("legacy"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("AMUX_BUNDLED_DIR", bundle)
	t.Setenv("AMUX_DESKTOP_GUIDANCE", "")
	if err := os.Unsetenv("AMUX_DESKTOP_GUIDANCE"); err != nil {
		t.Fatal(err)
	}
	got := DeveloperInstructions(context.Background(), project, "", nil, false)
	if !strings.Contains(got, "code_symbols") || !strings.Contains(got, "code_search") {
		t.Fatalf("missing native checkout guidance: %q", got)
	}
	if strings.Contains(got, "memory_search") {
		t.Fatalf("advertised native memory without a gateway: %q", got)
	}
}
