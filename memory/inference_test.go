package memory

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInferenceMissingAssetsAndCancellation(t *testing.T) {
	root := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := openInference(ctx, root); err != context.Canceled {
		t.Fatalf("canceled open: %v", err)
	}
	if _, err := openInference(context.Background(), root); err == nil || !strings.Contains(err.Error(), "inference asset") {
		t.Fatalf("missing assets: %v", err)
	}
	corrupt := filepath.Join(root, "corrupt")
	if err := os.WriteFile(corrupt, []byte("wrong"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := inferenceVerify(context.Background(), corrupt, inferenceAsset{Size: 5, SHA256: strings.Repeat("0", 64)}); err == nil || !strings.Contains(err.Error(), "verification") {
		t.Fatalf("corrupt asset accepted: %v", err)
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	path, err := InferenceAssetDirectory()
	if err != nil || path != filepath.Join(home, ".amux", "inference") {
		t.Fatalf("asset directory %q: %v", path, err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("opening did not leave missing directory alone: %v", err)
	}
}
