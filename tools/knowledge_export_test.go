package tools

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/nitecon/amux/storage"
)

func TestKnowledgeExportNoOverwriteAndSymlinkEscape(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "source")
	if err := os.Mkdir(source, 0700); err != nil {
		t.Fatal(err)
	}
	document := "---\ntype: Decision\ntitle: Example\nx-opaque: {large: 9007199254740993}\n---\nbody\n"
	if err := os.WriteFile(filepath.Join(source, "a.md"), []byte(document), 0600); err != nil {
		t.Fatal(err)
	}
	output, err := ExportKnowledgeBundle(t.Context(), nil, "", root, "source", "out", false)
	if err != nil || !strings.Contains(output, "1 concepts") {
		t.Fatalf("export=%q err=%v", output, err)
	}
	before, err := os.ReadFile(filepath.Join(root, "out", "a.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(before), "9007199254740993") {
		t.Fatalf("metadata lost: %s", before)
	}
	if _, err := ExportKnowledgeBundle(t.Context(), nil, "", root, "source", "out", false); err == nil {
		t.Fatal("overwrote file")
	}
	after, _ := os.ReadFile(filepath.Join(root, "out", "a.md"))
	if string(before) != string(after) {
		t.Fatal("existing file changed")
	}
	if err := os.WriteFile(filepath.Join(source, "z.md"), []byte(document), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "preflight"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "preflight", "z.md"), []byte("untouched"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := ExportKnowledgeBundle(t.Context(), nil, "", root, "source", "preflight", false); err == nil {
		t.Fatal("collision accepted")
	}
	if _, err := os.Stat(filepath.Join(root, "preflight", "a.md")); !os.IsNotExist(err) {
		t.Fatalf("partial export before collision: %v", err)
	}
	if data, err := os.ReadFile(filepath.Join(root, "preflight", "z.md")); err != nil || string(data) != "untouched" {
		t.Fatalf("collision changed: %q %v", data, err)
	}
	if err := os.Mkdir(filepath.Join(root, "index-collision"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "index-collision", "index.md"), []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := ExportKnowledgeBundle(t.Context(), nil, "", root, "source", "index-collision", true); err == nil {
		t.Fatal("generated index collision accepted")
	}
	if _, err := os.Stat(filepath.Join(root, "index-collision", "a.md")); !os.IsNotExist(err) {
		t.Fatalf("partial write before index collision: %v", err)
	}
	for _, dest := range []string{"../escape", filepath.Join(root, "absolute")} {
		if _, err := ExportKnowledgeBundle(t.Context(), nil, "", root, "source", dest, false); err == nil {
			t.Fatalf("accepted destination %q", dest)
		}
	}
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(root, "link")); err == nil {
		if _, err := ExportKnowledgeBundle(t.Context(), nil, "", root, "source", "link/out", false); err == nil {
			t.Fatal("accepted escaping symlink")
		}
		if _, err := os.Stat(filepath.Join(outside, "out")); !os.IsNotExist(err) {
			t.Fatalf("outside changed: %v", err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := ExportKnowledgeBundle(ctx, nil, "", root, "source", "cancel", false); err == nil {
		t.Fatal("cancellation ignored")
	}
}

func TestKnowledgeExportRejectsGeneratedIndexSourceCollision(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "source")
	if err := os.Mkdir(source, 0700); err != nil {
		t.Fatal(err)
	}
	index := "---\ntype: Index\ntitle: Existing concept\n---\nImportant source body.\n"
	other := "---\ntype: Guide\ntitle: Another concept\n---\nOther body.\n"
	for name, value := range map[string]string{"index.md": index, "other.md": other} {
		if err := os.WriteFile(filepath.Join(source, name), []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := ExportKnowledgeBundle(t.Context(), nil, "", root, "source", "export", true); err == nil || !strings.Contains(err.Error(), "index.md") {
		t.Fatalf("expected generated index conflict, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "export")); !os.IsNotExist(err) {
		t.Fatalf("destination created: %v", err)
	}
	for name, expected := range map[string]string{"index.md": index, "other.md": other} {
		data, err := os.ReadFile(filepath.Join(source, name))
		if err != nil || string(data) != expected {
			t.Fatalf("source %s changed: %q %v", name, data, err)
		}
	}
}

func TestKnowledgeExportCancelledEmptyBundleCreatesNoDestination(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "empty"), 0700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := ExportKnowledgeBundle(ctx, nil, "", root, "empty", "export", false); err == nil {
		t.Fatal("expected cancellation")
	}
	if _, err := os.Stat(filepath.Join(root, "export")); !os.IsNotExist(err) {
		t.Fatalf("destination created: %v", err)
	}
	if err := storage.WriteNewFiles(ctx, root, "storage-export", nil); err == nil {
		t.Fatal("storage accepted cancellation")
	}
	if _, err := os.Stat(filepath.Join(root, "storage-export")); !os.IsNotExist(err) {
		t.Fatalf("storage destination created: %v", err)
	}
}
func TestKnowledgeExportPinnedFixture(t *testing.T) {
	binary := os.Getenv("AMUX_REFERENCE_AGENT_TOOLS")
	if binary == "" {
		t.Skip("AMUX_REFERENCE_AGENT_TOOLS not set")
	}
	root := t.TempDir()
	source := filepath.Join(root, "source")
	if err := os.Mkdir(source, 0700); err != nil {
		t.Fatal(err)
	}
	doc := "---\ntype: Decision\ntitle: Fixture\ntags: [one, two]\nstatus: stable\nx-opaque: {large: 9007199254740993, words: ['yes', '1.0'], nested: {keep: true}}\n---\nbody\n"
	if err := os.WriteFile(filepath.Join(source, "a.md"), []byte(doc), 0600); err != nil {
		t.Fatal(err)
	}
	complex := "---\ntype: Reference\ntitle: 'More: context'\nx-values: {large: 9007199254740993, quoted: '1.0', flags: [true, null, 'yes']}\n---\n# Details\n\nBody.\n"
	if err := os.WriteFile(filepath.Join(source, "b.md"), []byte(complex), 0600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(binary, "okf", "export", source, "--destination", filepath.Join(root, "reference"), "--with-index")
	cmd.Dir = root
	cmd.Env = referenceAgentToolsEnv(t)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("reference: %s %v", out, err)
	}
	if _, err := ExportKnowledgeBundle(context.Background(), nil, "", root, "source", "native", true); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"a.md", "index.md"} {
		a, err := os.ReadFile(filepath.Join(root, "native", name))
		if err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(filepath.Join(root, "reference", name))
		if err != nil {
			t.Fatal(err)
		}
		if string(a) != string(b) {
			t.Fatalf("%s differs\nnative=%s\nreference=%s", name, a, b)
		}
	}
	native, err := os.ReadFile(filepath.Join(root, "native", "b.md"))
	if err != nil {
		t.Fatal(err)
	}
	reference, err := os.ReadFile(filepath.Join(root, "reference", "b.md"))
	if err != nil {
		t.Fatal(err)
	}
	nativeDoc, err := ParseKnowledgeDocument("b.md", string(native))
	if err != nil {
		t.Fatal(err)
	}
	referenceDoc, err := ParseKnowledgeDocument("b.md", string(reference))
	if err != nil {
		t.Fatal(err)
	}
	var nativeMeta, referenceMeta any
	if err := nativeDoc.Document.Metadata.Decode(&nativeMeta); err != nil {
		t.Fatal(err)
	}
	if err := referenceDoc.Document.Metadata.Decode(&referenceMeta); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(nativeMeta, referenceMeta) || nativeDoc.Document.Body != referenceDoc.Document.Body {
		t.Fatalf("export values differ native=%#v reference=%#v", nativeMeta, referenceMeta)
	}
}
