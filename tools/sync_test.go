package tools

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/nitecon/amux/storage"
)

type syncFixture struct {
	data     map[string][]byte
	kinds    map[string]string
	uploads  int
	fail     string
	onUpload func(string)
}

func (f *syncFixture) ListSkills(context.Context) ([]storage.SkillMeta, error) {
	var out []storage.SkillMeta
	for name, data := range f.data {
		out = append(out, storage.SkillMeta{Name: name, Kind: f.kinds[name], Checksum: syncDigest(data)})
	}
	return out, nil
}
func (f *syncFixture) DownloadSkill(_ context.Context, name string) (string, []byte, error) {
	if name == f.fail {
		return "", nil, errors.New("fixture failure")
	}
	return f.kinds[name], f.data[name], nil
}
func (f *syncFixture) UploadSkill(_ context.Context, name, kind string, data []byte) error {
	if name == f.fail {
		return errors.New("fixture failure")
	}
	f.uploads++
	f.data[name] = append([]byte(nil), data...)
	f.kinds[name] = kind
	if f.onUpload != nil {
		f.onUpload(name)
	}
	return nil
}
func (f *syncFixture) DeleteSkill(_ context.Context, name string) error {
	delete(f.data, name)
	delete(f.kinds, name)
	return nil
}
func fixtureArchive(t *testing.T, files map[string]string, method uint16) []byte {
	t.Helper()
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	for name, text := range files {
		f, err := w.CreateHeader(&zip.FileHeader{Name: name, Method: method})
		if err != nil {
			t.Fatal(err)
		}
		if _, err = f.Write([]byte(text)); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}
func TestSyncAllPreservesEquivalentArchiveAndTracksEdits(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	dir := t.TempDir()
	skill := filepath.Join(dir, "My Skill")
	if err := os.Mkdir(skill, 0700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(skill, "SKILL.md")
	if err := os.WriteFile(file, []byte("fixture\n"), 0600); err != nil {
		t.Fatal(err)
	}
	old := fixtureArchive(t, map[string]string{"SKILL.md": "fixture\n"}, zip.Store)
	f := &syncFixture{data: map[string][]byte{"my-skill": old, "remote": []byte("remote text")}, kinds: map[string]string{"my-skill": "skill", "remote": "command"}}
	out, err := SyncAll(t.Context(), f, dir, "")
	if err != nil || f.uploads != 0 || !bytes.Equal(f.data["my-skill"], old) || !strings.Contains(out, "1 pulled") {
		t.Fatalf("out=%q uploads=%d err=%v", out, f.uploads, err)
	}
	if got, err := os.ReadFile(filepath.Join(dir, "remote.md")); err != nil || string(got) != "remote text" {
		t.Fatalf("pull %q %v", got, err)
	}
	if err := os.WriteFile(file, []byte("changed\n"), 0600); err != nil {
		t.Fatal(err)
	}
	_, err = SyncAll(t.Context(), f, dir, "")
	if err != nil || f.uploads != 1 {
		t.Fatalf("changed uploads=%d err=%v", f.uploads, err)
	}
}
func TestSyncPullRejectsUnsafeArchivesBeforeWrites(t *testing.T) {
	for _, name := range []string{"../escape", "/absolute", "a/../../escape", `C:\escape`, "a/../b"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			archive := fixtureArchive(t, map[string]string{"safe.txt": "must not write", name: "bad"}, zip.Store)
			f := &syncFixture{data: map[string][]byte{"thing": archive}, kinds: map[string]string{"thing": "skill"}}
			if _, err := SyncPull(t.Context(), f, dir, "thing", ""); err == nil {
				t.Fatal("accepted unsafe archive")
			}
			if _, err := os.Stat(filepath.Join(dir, "thing")); !os.IsNotExist(err) {
				t.Fatalf("wrote before validation: %v", err)
			}
		})
	}
}
func TestSyncPullRejectsSymlinkEscapeAndPreservesTarget(t *testing.T) {
	dir, outside := t.TempDir(), t.TempDir()
	victim := filepath.Join(outside, "target")
	if err := os.WriteFile(victim, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "thing")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	archive := fixtureArchive(t, map[string]string{"target": "modified"}, zip.Store)
	f := &syncFixture{data: map[string][]byte{"thing": archive}, kinds: map[string]string{"thing": "skill"}}
	if _, err := SyncPull(t.Context(), f, dir, "thing", ""); err == nil {
		t.Fatal("followed escaping destination symlink")
	}
	got, err := os.ReadFile(victim)
	if err != nil || string(got) != "original" {
		t.Fatalf("target %q %v", got, err)
	}
}
func TestSyncAllReportsPartialFailure(t *testing.T) {
	home, dir := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	for _, name := range []string{"a.md", "b.md"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(name), 0600); err != nil {
			t.Fatal(err)
		}
	}
	f := &syncFixture{data: map[string][]byte{}, kinds: map[string]string{}, fail: "a"}
	out, err := SyncAll(t.Context(), f, dir, "")
	if err == nil || f.uploads != 1 || !strings.Contains(out, "1 pushed") {
		t.Fatalf("out=%q uploads=%d err=%v", out, f.uploads, err)
	}
}

func TestSyncAllRejectsSameKindNameCollisionBeforeWrites(t *testing.T) {
	home, dir := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	for _, name := range []string{"same!.md", "same@.md"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(name), 0600); err != nil {
			t.Fatal(err)
		}
	}
	f := &syncFixture{data: map[string][]byte{}, kinds: map[string]string{}}
	if _, err := SyncAll(t.Context(), f, dir, ""); err == nil || f.uploads != 0 {
		t.Fatalf("collision err=%v uploads=%d", err, f.uploads)
	}
}
func TestSyncPullRejectsSymlinkArchiveEntries(t *testing.T) {
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	h := &zip.FileHeader{Name: "link"}
	h.SetMode(os.ModeSymlink | 0777)
	f, err := w.CreateHeader(h)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.Write([]byte("../../outside")); err != nil {
		t.Fatal(err)
	}
	if err = w.Close(); err != nil {
		t.Fatal(err)
	}
	gateway := &syncFixture{data: map[string][]byte{"item": buf.Bytes()}, kinds: map[string]string{"item": "skill"}}
	dir := t.TempDir()
	if _, err := SyncPull(t.Context(), gateway, dir, "item", ""); err == nil {
		t.Fatal("accepted symlink archive")
	}
}

func TestSyncNameUsesFullUnicodeLowercase(t *testing.T) {
	if got := syncName("aİb"); got != "ai-b" {
		t.Fatalf("name=%q", got)
	}
}
func TestSyncPullOpaqueKindAndEmptyArchive(t *testing.T) {
	dir := t.TempDir()
	f := &syncFixture{data: map[string][]byte{"Opaque Name": fixtureArchive(t, map[string]string{}, zip.Store), "doc": []byte("text")}, kinds: map[string]string{"Opaque Name": "future-format", "doc": "agent"}}
	if _, err := SyncPull(t.Context(), f, dir, "Opaque Name", ""); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(dir, "Opaque Name"))
	if err != nil || !info.IsDir() {
		t.Fatalf("empty skill directory %v %v", info, err)
	}
	output, err := SyncPull(t.Context(), f, dir, "doc", "")
	if err != nil || !strings.HasSuffix(output, "doc.md") {
		t.Fatalf("text destination %q %v", output, err)
	}
	items, err := SyncList(t.Context(), f, "skill")
	if err != nil || len(items) != 1 || items[0].Name != "Opaque Name" {
		t.Fatalf("opaque list %v %v", items, err)
	}
}

func TestSyncPullRejectsFilesystemCaseAlias(t *testing.T) {
	dir := t.TempDir()
	probe := filepath.Join(dir, "CaseProbe")
	if err := os.WriteFile(probe, []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "caseprobe")); os.IsNotExist(err) {
		t.Skip("filesystem is case-sensitive")
	}
	archive := fixtureArchive(t, map[string]string{"ITEM": "one", "item": "two"}, zip.Store)
	f := &syncFixture{data: map[string][]byte{"skill": archive}, kinds: map[string]string{"skill": "skill"}}
	if _, err := SyncPull(t.Context(), f, dir, "skill", ""); err == nil || !strings.Contains(err.Error(), "alias") {
		t.Fatalf("case-alias error %v", err)
	}
}

func TestSyncAllUsesPrivateAgentFallbackAndNamespacePrecedence(t *testing.T) {
	home, dir := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	agents := filepath.Join(home, ".claude", "agents")
	if err := os.MkdirAll(agents, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(agents, "helper.md"), []byte("agent"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "shared.md"), []byte("command"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(agents, "shared.md"), []byte("shadowed"), 0600); err != nil {
		t.Fatal(err)
	}
	f := &syncFixture{data: map[string][]byte{"remote-agent": []byte("remote")}, kinds: map[string]string{"remote-agent": "agent"}}
	out, err := SyncAll(t.Context(), f, dir, "")
	if err != nil || !strings.Contains(out, "2 pushed, 1 pulled") || f.kinds["shared"] != "command" || f.kinds["helper"] != "agent" {
		t.Fatalf("sync %q %v kinds=%v", out, err, f.kinds)
	}
	if b, err := os.ReadFile(filepath.Join(agents, "remote-agent.md")); err != nil || string(b) != "remote" {
		t.Fatalf("agent pull %q %v", b, err)
	}
}

func TestSyncPullRejectsDuplicateAndOversizedArchive(t *testing.T) {
	for _, tc := range []struct {
		name        string
		makeArchive func(*testing.T) []byte
	}{
		{"duplicate", func(t *testing.T) []byte {
			var b bytes.Buffer
			w := zip.NewWriter(&b)
			for _, v := range []string{"one", "two"} {
				entry, err := w.Create("same")
				if err != nil {
					t.Fatal(err)
				}
				if _, err = entry.Write([]byte(v)); err != nil {
					t.Fatal(err)
				}
			}
			if err := w.Close(); err != nil {
				t.Fatal(err)
			}
			return b.Bytes()
		}},
		{"oversized", func(t *testing.T) []byte {
			return fixtureArchive(t, map[string]string{"huge": strings.Repeat("x", syncExtractLimit+1)}, zip.Deflate)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			f := &syncFixture{data: map[string][]byte{"skill": tc.makeArchive(t)}, kinds: map[string]string{"skill": "skill"}}
			if _, err := SyncPull(t.Context(), f, dir, "skill", ""); err == nil {
				t.Fatal("accepted invalid archive")
			}
			if _, err := os.Stat(filepath.Join(dir, "skill")); !os.IsNotExist(err) {
				t.Fatalf("wrote before validation: %v", err)
			}
		})
	}
}

func TestSyncPullRejectsTooManyEntries(t *testing.T) {
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	for i := 0; i <= syncEntryLimit; i++ {
		name := fmt.Sprintf("%d", i)
		if _, err := w.Create(name); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	f := &syncFixture{data: map[string][]byte{"skill": b.Bytes()}, kinds: map[string]string{"skill": "skill"}}
	if _, err := SyncPull(t.Context(), f, t.TempDir(), "skill", ""); err == nil {
		t.Fatal("accepted too many entries")
	}
}

func TestSyncAllPreservesSameChecksumAcrossKindCollision(t *testing.T) {
	home, dir := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	if err := os.WriteFile(filepath.Join(dir, "shared.md"), []byte("same"), 0600); err != nil {
		t.Fatal(err)
	}
	f := &syncFixture{data: map[string][]byte{"shared": []byte("same")}, kinds: map[string]string{"shared": "agent"}}
	out, err := SyncAll(t.Context(), f, dir, "")
	if err != nil || f.uploads != 0 || f.kinds["shared"] != "agent" {
		t.Fatalf("kind collision %q %v uploads=%d kind=%s", out, err, f.uploads, f.kinds["shared"])
	}
}

func TestSyncAllRejectsUnsafeRemoteArchiveInsteadOfOverwriting(t *testing.T) {
	home, dir := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	skill := filepath.Join(dir, "item")
	if err := os.Mkdir(skill, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skill, "SKILL.md"), []byte("local"), 0600); err != nil {
		t.Fatal(err)
	}
	unsafe := fixtureArchive(t, map[string]string{"../escape": "bad"}, zip.Store)
	f := &syncFixture{data: map[string][]byte{"item": unsafe}, kinds: map[string]string{"item": "skill"}}
	if _, err := SyncAll(t.Context(), f, dir, ""); err == nil || f.uploads != 0 || !bytes.Equal(f.data["item"], unsafe) {
		t.Fatalf("unsafe archive err=%v uploads=%d", err, f.uploads)
	}
}

func TestSyncAllPacksEachResourceAtUploadTime(t *testing.T) {
	home, dir := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	for _, name := range []string{"a.md", "b.md"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("before"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	f := &syncFixture{data: map[string][]byte{}, kinds: map[string]string{}}
	f.onUpload = func(name string) {
		if name == "a" {
			if err := os.WriteFile(filepath.Join(dir, "b.md"), []byte("after"), 0600); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err := SyncAll(t.Context(), f, dir, ""); err != nil {
		t.Fatal(err)
	}
	if string(f.data["b"]) != "after" {
		t.Fatalf("b payload=%q", f.data["b"])
	}
}

func TestSyncPushResolvesOperandAndSkipsInternalLinks(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, "Actual Skill")
	if err := os.Mkdir(target, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(target, "SKILL.md"), []byte("skill"), 0600); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(root, "outside.txt")
	if err := os.WriteFile(outside, []byte("do not include"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(target, "inside-link")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if err := os.Symlink(target, filepath.Join(root, "Alias")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	f := &syncFixture{data: map[string][]byte{}, kinds: map[string]string{}}
	if _, err := SyncPush(t.Context(), f, root, "Alias", "skill"); err != nil {
		t.Fatal(err)
	}
	first := append([]byte(nil), f.data["actual-skill"]...)
	if len(first) == 0 {
		t.Fatalf("canonical basename not used: %v", f.kinds)
	}
	entries, err := syncUnpack(first)
	if err != nil || len(entries) != 1 || entries[0].name != "SKILL.md" {
		t.Fatalf("entries=%v err=%v", entries, err)
	}
	if _, err = SyncPush(t.Context(), f, root, "Actual Skill", "skill"); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(first, f.data["actual-skill"]) {
		t.Fatal("symlink operand and target produced different archives")
	}
}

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
