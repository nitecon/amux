package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestToolsOKFValidateWithoutGateway(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "note.md"), []byte("---\ntype: Service\n---\n# Note\n"), 0600); err != nil {
		t.Fatal(err)
	}
	stdout, stderr, err := runTextCommand(t, []string{"tools", "--directory", root, "okf", "validate", "."}, "")
	if err != nil || stderr != "" || stdout != "OKF 0.2: 1 concepts, 0 diagnostics\n" {
		t.Fatalf("stdout=%q stderr=%q err=%v", stdout, stderr, err)
	}
	stdout, stderr, err = runTextCommand(t, []string{"tools", "--directory", root, "okf", "validate", ""}, "")
	if code, ok := textExitCode(err); !ok || code != 2 || stdout != "" || !strings.Contains(stderr, "OKF bundle path is required") {
		t.Fatalf("empty path stdout=%q stderr=%q err=%v", stdout, stderr, err)
	}
	if err := os.WriteFile(filepath.Join(root, "note.md"), []byte("invalid"), 0600); err != nil {
		t.Fatal(err)
	}
	stdout, stderr, err = runTextCommand(t, []string{"tools", "--directory", root, "okf", "validate", "."}, "")
	if code, ok := textExitCode(err); !ok || code != 2 || stdout != "" || !strings.Contains(stderr, "invalid OKF bundle: OKF concept must begin with YAML frontmatter") {
		t.Fatalf("invalid stdout=%q stderr=%q err=%v", stdout, stderr, err)
	}
}
