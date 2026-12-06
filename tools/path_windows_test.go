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
	if err := os.Mkdir(filepath.Join(directory, "relative"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "file"), []byte("selected checkout"), 0600); err != nil {
		t.Fatal(err)
	}
	rooted, err := checkoutPath(directory, `\rooted\..\file`)
	if err != nil || rooted != volume+`\rooted\..\file` {
		t.Fatalf("rooted=%q err=%v", rooted, err)
	}
	relative, err := checkoutPath(directory, volume+`relative\..\file`)
	if err != nil || !strings.HasSuffix(relative, `\relative\..\file`) {
		t.Fatalf("drive relative=%q err=%v", relative, err)
	}
	actual, err := os.Stat(relative)
	if err != nil {
		t.Fatal(err)
	}
	expected, err := os.Stat(filepath.Join(directory, "file"))
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(actual, expected) {
		t.Fatalf("drive relative=%q does not select directory %q", relative, directory)
	}
	other := "Z:"
	if strings.EqualFold(volume, other) {
		other = "Y:"
	}
	base, err := driveRelativeBase(other, os.Environ())
	if err != nil {
		t.Fatal(err)
	}
	got, err := checkoutPath(directory, other+`relative`)
	if err != nil || !strings.EqualFold(got, filepath.Join(base, "relative")) {
		t.Fatalf("different drive path = %q, error = %v", got, err)
	}
}
