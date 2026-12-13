package tools

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestSourceToolsPathReferenceParity(t *testing.T) {
	binary := os.Getenv("AMUX_REFERENCE_AGENT_TOOLS")
	if binary == "" {
		t.Skip("AMUX_REFERENCE_AGENT_TOOLS not set")
	}
	binary, err := filepath.Abs(binary)
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "branch", "nested"), 0700); err != nil {
		t.Fatal(err)
	}
	for name, contents := range map[string]string{
		"code.go":         "package fixture\nfunc Root() {}\n",
		"branch/code.go":  "package fixture\nfunc Target() {}\n",
		"root.md":         "---\ntype: Service\ntitle: Root\n---\nroot\n",
		"branch/index.md": "---\nokf_version: '0.2'\ntype: Index\ntitle: Target\n---\ntarget\n",
	} {
		if err := os.WriteFile(filepath.Join(root, filepath.FromSlash(name)), []byte(contents), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join("branch", "nested"), filepath.Join(root, "alias")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	for _, tc := range []struct {
		name string
		args []string
		call func() (string, error)
	}{
		{"symbols", []string{"symbols", "alias/../code.go"}, func() (string, error) { return Symbols(t.Context(), root, "alias/../code.go", "") }},
		{"symbol", []string{"symbol", "Target", "--file", "alias/../code.go"}, func() (string, error) { return Symbol(t.Context(), root, "Target", "alias/../code.go", "") }},
		{"bundle", []string{"okf", "validate", "alias/.."}, func() (string, error) { return ValidateKnowledgeBundle(t.Context(), root, "alias/..") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := exec.CommandContext(t.Context(), binary, tc.args...)
			cmd.Dir, cmd.Env = root, referenceAgentToolsEnv(t)
			want, refErr := cmd.Output()
			got, err := tc.call()
			if (refErr != nil) != (err != nil) || err == nil && got != string(want) {
				t.Fatalf("native=%q err=%v reference=%q err=%v", got, err, want, refErr)
			}
		})
	}
}
