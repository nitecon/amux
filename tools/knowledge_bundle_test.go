package tools

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestLoadKnowledgeBundleAndSnapshotResolution(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "services"), 0700); err != nil {
		t.Fatal(err)
	}
	docs := map[string]string{
		"index.md":            "---\nokf_version: '0.1'\ntype: Index\ntitle: Contents\n---\n# Contents\n[service](services/service.md)\n",
		"services/service.md": "---\ntype: Service\ntitle: Checkout Service\nx-extra: keep\n---\n# Checkout Service\n[missing](missing.md)\n",
	}
	for name, contents := range docs {
		if err := os.WriteFile(filepath.Join(root, filepath.FromSlash(name)), []byte(contents), 0600); err != nil {
			t.Fatal(err)
		}
	}
	bundle, err := LoadKnowledgeBundle(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	if bundle.Version != "0.1" || len(bundle.Documents) != 2 || len(bundle.Diagnostics) != 1 || bundle.Diagnostics[0].Code != "broken-link" {
		t.Fatalf("bundle %+v", bundle)
	}
	doc, err := ResolveAuthoredKnowledge(bundle, "project/opaque", "bundle/path", "checkout")
	if err != nil || doc == nil || doc.ID != "services/service.md" {
		t.Fatalf("title lookup: %+v %v", doc, err)
	}
	uri := "okf://project/opaque/bundle/path/services/service.md"
	same, err := ResolveAuthoredKnowledge(bundle, "project/opaque", "bundle/path", uri)
	if err != nil || same == nil || same.ID != doc.ID {
		t.Fatalf("URI lookup: %+v %v", same, err)
	}
	if got := RenderKnowledgeDocument(*doc); got != docs["services/service.md"] {
		t.Fatalf("render %q", got)
	}
	if err := os.WriteFile(filepath.Join(root, "services", "service.md"), []byte(strings.ReplaceAll(docs["services/service.md"], "Checkout Service", "Changed")), 0600); err != nil {
		t.Fatal(err)
	}
	if got := RenderKnowledgeDocument(*doc); got != docs["services/service.md"] {
		t.Fatal("snapshot changed after file edit")
	}
	fresh, err := LoadKnowledgeBundle(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	if match, err := ResolveAuthoredKnowledge(fresh, "project/opaque", "bundle/path", "Changed"); err != nil || match == nil {
		t.Fatalf("fresh snapshot: %+v %v", match, err)
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := LoadKnowledgeBundle(canceled, root); err != context.Canceled {
		t.Fatalf("cancel: %v", err)
	}
}

func TestKnowledgeBundleValidationReferenceParity(t *testing.T) {
	binary := os.Getenv("AMUX_REFERENCE_AGENT_TOOLS")
	if binary == "" {
		t.Skip("AMUX_REFERENCE_AGENT_TOOLS not set")
	}
	binary, err := filepath.Abs(binary)
	if err != nil {
		t.Fatal(err)
	}
	for _, legacy := range []bool{false, true} {
		t.Run(map[bool]string{false: "current", true: "legacy"}[legacy], func(t *testing.T) {
			root := t.TempDir()
			bundle := filepath.Join(root, "bundle")
			if err := os.Mkdir(bundle, 0700); err != nil {
				t.Fatal(err)
			}
			text := "---\nokf_version: '0.2'\ntype: Service\ntitle: Unicode λ\nx-custom: kept\n---\n# Unicode λ\n[missing](missing.md)\n[unsafe](../outside.md)\n[external](https://example.invalid)\n"
			if legacy {
				text = strings.Replace(text, "okf_version: '0.2'", "okf_version: '0.1'\ntimestamp: '2026-01-01'", 1)
				text += "# Citations\nhttps://example.invalid\n"
				text = strings.ReplaceAll(text, "\n", "\r\n")
			}
			if err := os.WriteFile(filepath.Join(bundle, "note.md"), []byte(text), 0600); err != nil {
				t.Fatal(err)
			}
			command := exec.Command(binary, "okf", "validate", "bundle")
			command.Dir, command.Env = root, referenceAgentToolsEnv(t)
			want, err := command.CombinedOutput()
			if err != nil {
				t.Fatalf("reference validation: %s (%v)", want, err)
			}
			got, err := ValidateKnowledgeBundle(t.Context(), root, "bundle")
			if err != nil || got != string(want) {
				t.Fatalf("native=%q reference=%q err=%v", got, want, err)
			}
		})
	}
}

func TestLoadKnowledgeBundleSymlinkBoundaries(t *testing.T) {
	root := t.TempDir()
	outside := filepath.Join(t.TempDir(), "outside.md")
	if err := os.WriteFile(outside, []byte("---\ntype: Service\n---\nbody\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "escape.md")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if _, err := LoadKnowledgeBundle(context.Background(), root); err == nil || !strings.Contains(err.Error(), "escapes bundle") {
		t.Fatalf("escape accepted: %v", err)
	}
}

func TestLoadKnowledgeBundleRejectsSymlinkCycle(t *testing.T) {
	root := t.TempDir()
	if err := os.Symlink(".", filepath.Join(root, "loop")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	_, err := LoadKnowledgeBundle(context.Background(), root)
	if err == nil || !strings.Contains(err.Error(), "symlink cycle") {
		t.Fatalf("cycle: %v", err)
	}
}

func TestLoadKnowledgeBundleBackslashFilename(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX-only filename")
	}
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, `note\name.md`), []byte("---\ntype: Service\n---\nbody\n"), 0600); err != nil {
		t.Fatal(err)
	}
	bundle, err := LoadKnowledgeBundle(context.Background(), root)
	if err != nil || len(bundle.Documents) != 1 || bundle.Documents[0].ID != "note/name.md" {
		t.Fatalf("normalized file: %+v %v", bundle, err)
	}
}

func TestAuthoredKnowledgeReferenceNormalizedCollision(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX-only filenames")
	}
	binary := os.Getenv("AMUX_REFERENCE_AGENT_TOOLS")
	if binary == "" {
		t.Skip("AMUX_REFERENCE_AGENT_TOOLS not set")
	}
	binary, err := filepath.Abs(binary)
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	bundleDir := filepath.Join(root, "bundle")
	if err := os.MkdirAll(filepath.Join(bundleDir, "note"), 0700); err != nil {
		t.Fatal(err)
	}
	for name, title := range map[string]string{"note/name.md": "First resource", `note\name.md`: "Last resource"} {
		text := "---\ntype: Service\ntitle: " + title + "\n---\n# " + title + "\n"
		if err := os.WriteFile(filepath.Join(bundleDir, filepath.FromSlash(name)), []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	env := referenceAgentToolsEnv(t)
	git := exec.Command("git", "init", "-q")
	git.Dir, git.Env = root, env
	if out, err := git.CombinedOutput(); err != nil {
		t.Fatalf("git init %s: %v", out, err)
	}
	cmd := exec.Command(binary, "okf", "import", "bundle")
	cmd.Dir, cmd.Env = root, env
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("reference import: %s %v", out, err)
	}
	cmd = exec.Command(binary, "read", "Last resource")
	cmd.Dir, cmd.Env = root, env
	want, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("reference read: %s %v", want, err)
	}
	bundle, err := LoadKnowledgeBundle(context.Background(), bundleDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(bundle.Documents) != 2 || bundle.Documents[0].ID != "note/name.md" || bundle.Documents[1].ID != "note/name.md" {
		t.Fatalf("normalized identities: %+v", bundle.Documents)
	}
	doc, err := ResolveAuthoredKnowledge(bundle, "project", "bundle", "Last resource")
	if err != nil || doc == nil || RenderKnowledgeDocument(*doc) != string(want) {
		t.Fatalf("collision native=%+v reference=%q err=%v", doc, want, err)
	}
	if doc, err := ResolveAuthoredKnowledge(bundle, "project", "bundle", "First resource"); err != nil || doc != nil {
		t.Fatalf("obsolete collision version resolved: %+v %v", doc, err)
	}
}

func TestAuthoredKnowledgeReferenceSnapshotParity(t *testing.T) {
	binary := os.Getenv("AMUX_REFERENCE_AGENT_TOOLS")
	if binary == "" {
		t.Skip("AMUX_REFERENCE_AGENT_TOOLS not set")
	}
	binary, err := filepath.Abs(binary)
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	bundleDir := filepath.Join(root, "bundle")
	if err := os.Mkdir(bundleDir, 0700); err != nil {
		t.Fatal(err)
	}
	text := "---\ntype: Service\ntitle: Checkout Service\nx-unknown: {keep: true}\n---\n# Checkout Service\nOld body\n"
	file := filepath.Join(bundleDir, "service.md")
	if err := os.WriteFile(file, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
	env := referenceAgentToolsEnv(t)
	git := exec.Command("git", "init", "-q")
	git.Dir = root
	git.Env = env
	if out, err := git.CombinedOutput(); err != nil {
		t.Fatalf("git init %s: %v", out, err)
	}
	run := func(args ...string) string {
		t.Helper()
		cmd := exec.Command(binary, args...)
		cmd.Dir = root
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %s %v", args, out, err)
		}
		return string(out)
	}
	run("okf", "import", "bundle")
	index := run("search", "Checkout", "--type", "knowledge")
	fields := strings.Fields(index)
	if len(fields) < 3 {
		t.Fatalf("search output %q", index)
	}
	uri := fields[2]
	suffix := "/bundle/service.md"
	if !strings.HasPrefix(uri, "okf://") || !strings.HasSuffix(uri, suffix) {
		t.Fatalf("unexpected URI %q", uri)
	}
	project := strings.TrimSuffix(strings.TrimPrefix(uri, "okf://"), suffix)
	bundle, err := LoadKnowledgeBundle(context.Background(), bundleDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{"Checkout Service", uri} {
		doc, err := ResolveAuthoredKnowledge(bundle, project, "bundle", query)
		if err != nil || doc == nil {
			t.Fatalf("resolve %q: %+v %v", query, doc, err)
		}
		if got, want := RenderKnowledgeDocument(*doc), run("read", query); got != want {
			t.Fatalf("%q virtual read native=%q reference=%q", query, got, want)
		}
	}
	if err := os.WriteFile(file, []byte(strings.ReplaceAll(text, "Old body", "New body")), 0600); err != nil {
		t.Fatal(err)
	}
	if got, want := RenderKnowledgeDocument(bundle.Documents[0]), run("read", uri); got != want || !strings.Contains(got, "Old body") {
		t.Fatalf("stale snapshot native=%q reference=%q", got, want)
	}
	second := "---\ntype: Runbook\ntitle: Checkout Pipeline\n---\n# Pipeline\n"
	if err := os.WriteFile(filepath.Join(bundleDir, "pipeline.md"), []byte(second), 0600); err != nil {
		t.Fatal(err)
	}
	run("okf", "import", "bundle")
	fresh, err := LoadKnowledgeBundle(context.Background(), bundleDir)
	if err != nil {
		t.Fatal(err)
	}
	_, nativeErr := ResolveAuthoredKnowledge(fresh, project, "bundle", "Checkout")
	cmd := exec.Command(binary, "read", "Checkout")
	cmd.Dir = root
	cmd.Env = env
	out, refErr := cmd.CombinedOutput()
	if nativeErr == nil || refErr == nil || !strings.Contains(string(out), nativeErr.Error()) {
		t.Fatalf("ambiguity native=%v reference=%q %v", nativeErr, out, refErr)
	}
	doc, err := ResolveAuthoredKnowledge(fresh, project, "bundle", uri)
	if err != nil || doc == nil || doc.ID != "service.md" {
		t.Fatalf("exact URI with other resources: %+v %v", doc, err)
	}
}
