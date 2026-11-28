package startupguidance

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestMemoryQueryUsesProjectBasename(t *testing.T) {
	query, ok := MemoryQuery("/work/checkouts/amux-go")
	if !ok || query != "amux-go project decisions and conventions" {
		t.Fatalf("query=%q ok=%v", query, ok)
	}
	if _, ok := MemoryQuery(string(filepath.Separator)); ok {
		t.Fatal("filesystem root produced a project memory query")
	}
}

func TestCheckoutInstructionOmitsOrdinaryCheckout(t *testing.T) {
	if text := CheckoutInstruction(t.TempDir()); strings.Contains(text, "another worktree") {
		t.Fatalf("ordinary directory received managed-worktree guidance: %q", text)
	}
}
