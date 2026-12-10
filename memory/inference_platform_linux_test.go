package memory

import (
	"os"
	"strings"
	"testing"
)

// Run in a separately built static test executable to verify the loader guard
// without attempting to initialize the known-crashing native runtime.
func TestInferenceStaticUnsupported(t *testing.T) {
	if os.Getenv("AMUX_TEST_STATIC_INFERENCE") != "1" {
		t.Skip("requires a statically linked test executable")
	}
	_, err := inferencePrepareLibrary("unused")
	if err == nil || !strings.Contains(err.Error(), "dynamically linked") {
		t.Fatalf("static executable: %v", err)
	}
}
