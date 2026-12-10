package tools

import (
	"archive/zip"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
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

func TestSyncPullPreservesDanglingDestinationLink(t *testing.T) {
	dir := t.TempDir()
	alias := filepath.Join(dir, "item.md")
	if err := os.Symlink("missing.md", alias); err != nil {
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
	if body, err := os.ReadFile(filepath.Join(dir, "missing.md")); err != nil || string(body) != "after" {
		t.Fatalf("dangling target=%q err=%v", body, err)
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

func TestSyncPullDanglingArchiveEntry(t *testing.T) {
	dir := t.TempDir()
	skill := filepath.Join(dir, "item")
	if err := os.Mkdir(skill, 0700); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(skill, "SKILL.md")
	if err := os.Symlink("backing.md", alias); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	archive := fixtureArchive(t, map[string]string{"SKILL.md": "new content"}, zip.Store)
	g := &syncFixture{data: map[string][]byte{"item": archive}, kinds: map[string]string{"item": "skill"}}
	if _, err := SyncPull(t.Context(), g, dir, "item", ""); err != nil {
		t.Fatal(err)
	}
	info, err := os.Lstat(alias)
	if err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("link replaced: %v %v", info, err)
	}
	body, err := os.ReadFile(filepath.Join(skill, "backing.md"))
	if err != nil || string(body) != "new content" {
		t.Fatalf("target=%q %v", body, err)
	}
}
func TestSyncPullDanglingLinkChain(t *testing.T) {
	dir := t.TempDir()
	for name, target := range map[string]string{"item.md": "second.md", "second.md": "missing.md"} {
		if err := os.Symlink(target, filepath.Join(dir, name)); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
	}
	g := &syncFixture{data: map[string][]byte{"item": []byte("after")}, kinds: map[string]string{"item": "command"}}
	if _, err := SyncPull(t.Context(), g, dir, "item", ""); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"item.md", "second.md"} {
		info, err := os.Lstat(filepath.Join(dir, name))
		if err != nil || info.Mode()&os.ModeSymlink == 0 {
			t.Fatalf("%s link replaced: %v %v", name, info, err)
		}
	}
	body, err := os.ReadFile(filepath.Join(dir, "missing.md"))
	if err != nil || string(body) != "after" {
		t.Fatalf("target=%q %v", body, err)
	}
}
func TestSyncPullRejectsUnsafeDanglingLinks(t *testing.T) {
	for _, tc := range []struct{ name, target string }{{"missing-parent", "missing/target.md"}, {"trailing-slash", "missing/"}, {"dot", "."}, {"dotdot", ".."}, {"relative-escape", "../escape.md"}, {"cycle", "item.md"}} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := t.TempDir()
			dir := filepath.Join(fixture, "inside")
			if err := os.Mkdir(dir, 0700); err != nil {
				t.Fatal(err)
			}
			alias := filepath.Join(dir, "item.md")
			if err := os.Symlink(tc.target, alias); err != nil {
				t.Skipf("symlinks unavailable: %v", err)
			}
			g := &syncFixture{data: map[string][]byte{"item": []byte("after")}, kinds: map[string]string{"item": "command"}}
			if _, err := SyncPull(t.Context(), g, dir, "item", ""); err == nil {
				t.Fatal("accepted unsafe destination link")
			}
			info, err := os.Lstat(alias)
			if err != nil || info.Mode()&os.ModeSymlink == 0 {
				t.Fatalf("link replaced: %v %v", info, err)
			}
			if _, err := os.Stat(filepath.Join(dir, "missing")); !os.IsNotExist(err) {
				t.Fatalf("unexpected referent directory: %v", err)
			}
			if _, err := os.Stat(filepath.Join(fixture, "escape.md")); !os.IsNotExist(err) {
				t.Fatalf("outside target created: %v", err)
			}
		})
	}
}
func TestSyncPullRejectsMissingAbsoluteOutsideTarget(t *testing.T) {
	dir, outside := t.TempDir(), t.TempDir()
	target := filepath.Join(outside, "not-created.md")
	if err := os.Symlink(target, filepath.Join(dir, "item.md")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	g := &syncFixture{data: map[string][]byte{"item": []byte("after")}, kinds: map[string]string{"item": "command"}}
	if _, err := SyncPull(t.Context(), g, dir, "item", ""); err == nil {
		t.Fatal("accepted outside dangling target")
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatalf("outside target created: %v", err)
	}
}
func TestSyncPullDanglingParentLinkDotDot(t *testing.T) {
	dir := t.TempDir()
	nested := filepath.Join(dir, "actual", "nested")
	if err := os.MkdirAll(nested, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(nested, filepath.Join(dir, "link")); err != nil {
		t.Skipf("directory symlinks unavailable: %v", err)
	}
	linkTarget := "link" + string(os.PathSeparator) + ".." + string(os.PathSeparator) + "created.md"
	if err := os.Symlink(linkTarget, filepath.Join(dir, "item.md")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	g := &syncFixture{data: map[string][]byte{"item": []byte("after")}, kinds: map[string]string{"item": "command"}}
	if _, err := SyncPull(t.Context(), g, dir, "item", ""); err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(dir, "actual", "created.md")
	if runtime.GOOS == "windows" {
		want = filepath.Join(dir, "created.md")
	}
	body, err := os.ReadFile(want)
	if err != nil || string(body) != "after" {
		t.Fatalf("target=%q body=%q err=%v", want, body, err)
	}
}
func TestSyncWriteRejectsRetargetedDanglingLink(t *testing.T) {
	dir := t.TempDir()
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
		if _, err = os.Stat(filepath.Join(dir, name)); !os.IsNotExist(err) {
			t.Fatalf("target %s created: %v", name, err)
		}
	}
}

func TestSyncPullFinalLinkHopLimit(t *testing.T) {
	for _, count := range []int{40, 41} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			dir := t.TempDir()
			for i := 0; i < count; i++ {
				name := "item.md"
				if i > 0 {
					name = fmt.Sprintf("link-%d", i)
				}
				target := "created.md"
				if i+1 < count {
					target = fmt.Sprintf("link-%d", i+1)
				}
				if err := os.Symlink(target, filepath.Join(dir, name)); err != nil {
					t.Skipf("symlinks unavailable: %v", err)
				}
			}
			g := &syncFixture{data: map[string][]byte{"item": []byte("after")}, kinds: map[string]string{"item": "command"}}
			_, err := SyncPull(t.Context(), g, dir, "item", "")
			if count == 40 {
				body, readErr := os.ReadFile(filepath.Join(dir, "created.md"))
				if err != nil || readErr != nil || string(body) != "after" {
					t.Fatalf("40 links: err=%v target=%q %v", err, body, readErr)
				}
			} else {
				if err == nil {
					t.Fatal("41 links accepted")
				}
				if _, err := os.Stat(filepath.Join(dir, "created.md")); !os.IsNotExist(err) {
					t.Fatalf("target created: %v", err)
				}
			}
		})
	}
}
