//go:build windows

package tools

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCheckoutPathWindowsRootsAndDrives(t *testing.T) {
	directory := t.TempDir()
	volume := filepath.VolumeName(directory)
	if len(volume) != 2 || volume[1] != ':' {
		t.Skip("fixture is not on a drive-letter volume")
	}
	rooted, err := checkoutPath(directory, `\rooted\..\file`)
	if err != nil || rooted != volume+`\rooted\..\file` {
		t.Fatalf("rooted=%q err=%v", rooted, err)
	}
	relative, err := checkoutPath(directory, volume+`relative\..\file`)
	if err != nil || relative != directory+string(os.PathSeparator)+`relative\..\file` {
		t.Fatalf("drive relative=%q err=%v", relative, err)
	}
	other := "Z:"
	if strings.EqualFold(volume, other) {
		other = "Y:"
	}
	if _, err := checkoutPath(directory, other+`relative`); err == nil {
		t.Fatal("different-drive relative path accepted")
	}
	if !CheckoutTargetExists(directory, other+`relative`) {
		t.Fatal("different-drive error could route to helper")
	}
}
