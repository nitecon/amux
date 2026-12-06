package startupguidance

import (
	"strings"
	"testing"
)

func TestCheckoutInstructionOmitsOrdinaryCheckout(t *testing.T) {
	if text := CheckoutInstruction(t.TempDir()); strings.Contains(text, "another worktree") {
		t.Fatalf("ordinary directory received managed-worktree guidance: %q", text)
	}
}
