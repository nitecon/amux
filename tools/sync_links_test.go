package tools

import (
	"archive/zip"
	"os"
	"path/filepath"
	"testing"
)

func TestSyncPullPreservesContainedDestinationLink(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "backing.md")
	if err := os.WriteFile(target, []byte("before"), 0600); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(dir, "item.md")
	if err := os.Symlink("backing.md", alias); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	gateway := &syncFixture{data: map[string][]byte{"item": []byte("after")}, kinds: map[string]string{"item": "command"}}
	if _, err := SyncPull(t.Context(), gateway, dir, "item", "."); err != nil {
		t.Fatal(err)
	}
	info, err := os.Lstat(alias)
	if err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Errorf("destination link was replaced: info=%v err=%v", info, err)
	}
	body, err := os.ReadFile(target)
	if err != nil || string(body) != "after" {
		t.Errorf("linked target=%q err=%v", body, err)
	}
}

func TestSyncPullPreservesContainedArchiveEntryLink(t *testing.T) {
	dir := t.TempDir()
	skill := filepath.Join(dir, "item")
	if err := os.Mkdir(skill, 0700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(skill, "backing.md")
	if err := os.WriteFile(target, []byte("before"), 0600); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(skill, "SKILL.md")
	if err := os.Symlink("backing.md", alias); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	archive := fixtureArchive(t, map[string]string{"SKILL.md": "after"}, zip.Store)
	g := &syncFixture{data: map[string][]byte{"item": archive}, kinds: map[string]string{"item": "skill"}}
	if _, err := SyncPull(t.Context(), g, dir, "item", ""); err != nil {
		t.Fatal(err)
	}
	info, err := os.Lstat(alias)
	if err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("link replaced: %v %v", info, err)
	}
	body, err := os.ReadFile(target)
	if err != nil || string(body) != "after" {
		t.Fatalf("target=%q err=%v", body, err)
	}
}
func TestSyncPullRejectsEscapingFinalLink(t *testing.T) {
	dir, outside := t.TempDir(), t.TempDir()
	target := filepath.Join(outside, "target.md")
	if err := os.WriteFile(target, []byte("before"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(dir, "item.md")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	g := &syncFixture{data: map[string][]byte{"item": []byte("after")}, kinds: map[string]string{"item": "command"}}
	if _, err := SyncPull(t.Context(), g, dir, "item", ""); err == nil {
		t.Fatal("accepted escaping final symlink")
	}
	body, err := os.ReadFile(target)
	if err != nil || string(body) != "before" {
		t.Fatalf("outside=%q err=%v", body, err)
	}
}

func TestSyncPullPreservesAbsoluteContainedLink(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "backing.md")
	if err := os.WriteFile(target, []byte("before"), 0600); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(dir, "item.md")
	if err := os.Symlink(target, alias); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	g := &syncFixture{data: map[string][]byte{"item": []byte("after")}, kinds: map[string]string{"item": "command"}}
	if _, err := SyncPull(t.Context(), g, dir, "item", ""); err != nil {
		t.Fatal(err)
	}
	info, err := os.Lstat(alias)
	if err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("link replaced: %v %v", info, err)
	}
	body, err := os.ReadFile(target)
	if err != nil || string(body) != "after" {
		t.Fatalf("target=%q err=%v", body, err)
	}
}

func TestSyncPullRejectsDanglingDestinationLink(t *testing.T) {
	dir := t.TempDir()
	alias := filepath.Join(dir, "item.md")
	if err := os.Symlink("missing.md", alias); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	g := &syncFixture{data: map[string][]byte{"item": []byte("after")}, kinds: map[string]string{"item": "command"}}
	if _, err := SyncPull(t.Context(), g, dir, "item", ""); err == nil {
		t.Fatal("accepted dangling destination symlink")
	}
	info, err := os.Lstat(alias)
	if err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("link replaced: %v %v", info, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "missing.md")); !os.IsNotExist(err) {
		t.Fatalf("dangling target created: %v", err)
	}
}

func TestSyncWriteRejectsRetargetedDestinationLink(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"first.md", "second.md"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("before"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	alias := filepath.Join(dir, "item.md")
	if err := os.Symlink("first.md", alias); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	target, err := syncWriteTarget(root, "item.md")
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Remove(alias); err != nil {
		t.Fatal(err)
	}
	if err = os.Symlink("second.md", alias); err != nil {
		t.Fatal(err)
	}
	if err = syncWrite(root, "item.md", target, []byte("after")); err == nil {
		t.Fatal("accepted retargeted link")
	}
	for _, name := range []string{"first.md", "second.md"} {
		body, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil || string(body) != "before" {
			t.Fatalf("%s=%q err=%v", name, body, err)
		}
	}
}
