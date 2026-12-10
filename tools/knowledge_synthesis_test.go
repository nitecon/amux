package tools

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/nitecon/amux/storage"
)

func synthesisFixture(t *testing.T, root, name, source string) storage.CodeIndexFile {
	t.Helper()
	filename := filepath.Join(root, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(filename), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filename, []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	parsed, err := parseSyntax(context.Background(), root, name, true)
	if err != nil {
		t.Fatal(err)
	}
	symbols, err := json.Marshal(parsed.symbols)
	if err != nil {
		t.Fatal(err)
	}
	rels, err := json.Marshal(parsed.relationships)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(source))
	language, err := symbolLanguages(name)
	if err != nil {
		t.Fatal(err)
	}
	return storage.CodeIndexFile{Path: name, Language: language.name, ContentHash: hex.EncodeToString(sum[:]), Symbols: symbols, Relationships: rels}
}

func TestSynthesizeCodeKnowledgeVerifiesSourceAndFilters(t *testing.T) {
	root := t.TempDir()
	source := "package example\nfunc Exported() {}\nfunc hidden() {}\n"
	file := synthesisFixture(t, root, "service.go", source)
	docs, err := SynthesizeCodeKnowledge(context.Background(), file, source)
	if err != nil {
		t.Fatal(err)
	}
	if len(docs) != 2 || docs[0].Kind != "CodeModule" || docs[1].Kind != "CodeSymbol" || docs[1].Title != "Exported" {
		t.Fatalf("documents %+v", docs)
	}
	if _, err := SynthesizeCodeKnowledge(context.Background(), file, source+" "); err == nil {
		t.Fatal("accepted source outside snapshot")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := SynthesizeCodeKnowledge(ctx, file, source); err != context.Canceled {
		t.Fatalf("canceled context: %v", err)
	}
	invalid := file
	invalid.Symbols = json.RawMessage(`{`)
	if _, err := SynthesizeCodeKnowledge(context.Background(), invalid, source); err == nil {
		t.Fatal("accepted malformed snapshot symbols")
	}
	file.Path = "service_test.go"
	if docs, err := SynthesizeCodeKnowledge(context.Background(), file, source); err != nil || len(docs) != 0 {
		t.Fatalf("test scaffolding: %+v %v", docs, err)
	}
}

func TestSynthesizedKnowledgeHasNoAuthoredDocumentSizeLimit(t *testing.T) {
	body := "# Large synthesized document\n" + strings.Repeat("x", knowledgeMaxDocumentBytes)
	doc, err := synthDocument("code/example.go.md", "CodeModule", "example.go", nil, nil, nil, body)
	if err != nil || doc.Document.Body != body {
		t.Fatalf("synthesized document: %v", err)
	}
	text := "---\n" + doc.Document.RawFrontmatter + "\n---\n" + body
	if _, err := ParseKnowledgeDocument(doc.ID, text); err == nil {
		t.Fatal("authored document size limit not enforced")
	}
}

func TestSynthesizeCodeKnowledgeReferenceParity(t *testing.T) {
	binary := os.Getenv("AMUX_REFERENCE_AGENT_TOOLS")
	if binary == "" {
		t.Skip("AMUX_REFERENCE_AGENT_TOOLS not set")
	}
	binary, err := filepath.Abs(binary)
	if err != nil {
		t.Fatal(err)
	}
	fixtures := []struct{ name, source string }{
		{"service.go", "//! Service heading\npackage example\n\n// Exported note.\nfunc Exported() string { return helper() }\nfunc helper() string { return \"yes\" }\n"},
		{"service.py", "# Module comment\n\ndef public():\n    return helper()\n\ndef _private():\n    return 2\n"},
		{"nested.py", "class Public:\n    def method(self):\n        pass\n\ndef _private():\n    pass\n"},
		{"service.rs", "//! Rust heading\n/// Public note\npub fn exported() -> i32 { helper() }\nfn helper() -> i32 { 1 }\n"},
		{"visible.rs", "#[inline]\npub(crate) fn shared() {}\nfn hidden() {}\n"},
		{"service.ts", "export function visible(): number { return hidden(); }\nfunction hidden(): number { return 1; }\n"},
		{"service.js", "export function visible() { return hidden(); }\nfunction hidden() { return 1; }\n"},
		{"service.hpp", "// Api note\nint exposed();\nclass Service { public: void method(); };\n"},
		{"service.cs", "public class Service { public void Visible() {} private void Hidden() {} }\n"},
		{"duplicates.go", "package example\nfunc Same() {}\nfunc Same() {}\n"},
		{"unicode.go", "package example\nfunc Éclair() {}\nfunc éclair() {}\n"},
		{"empty.go", "package example\n"},
		{"words.go", "package example\nfunc Yes() {}\nfunc No() {}\nfunc True() {}\nfunc Null() {}\nfunc On() {}\nfunc Off() {}\n"},
		{"odd # name.go", "package example\nfunc Exported() {}\n"},
		{"file's.go", "package example\nfunc Exported() {}\n"},
		{"módulo.go", "package example\nfunc Exported() {}\n"},
		{"service_test.go", "package example\nfunc TestOnly() {}\n"},
		{"tests/support.go", "package example\nfunc Helper() {}\n"},
		{"api.spec.ts", "export function Example() {}\n"},
	}
	if runtime.GOOS != "windows" {
		fixtures = append(fixtures, struct{ name, source string }{"line\nbreak.go", "package example\nfunc Exported() {}\n"})
		fixtures = append(fixtures, struct{ name, source string }{"tab\tname.go", "package example\nfunc Exported() {}\n"})
	}
	for _, fixture := range fixtures {
		t.Run(fixture.name, func(t *testing.T) {
			root := t.TempDir()
			file := synthesisFixture(t, root, fixture.name, fixture.source)
			got, err := SynthesizeCodeKnowledge(context.Background(), file, fixture.source)
			if err != nil {
				t.Fatal(err)
			}
			env := referenceAgentToolsEnv(t)
			git := exec.Command("git", "init", "-q")
			git.Dir = root
			git.Env = env
			if out, err := git.CombinedOutput(); err != nil {
				t.Fatalf("git init %s %v", out, err)
			}
			run := func(args ...string) {
				t.Helper()
				cmd := exec.Command(binary, args...)
				cmd.Dir = root
				cmd.Env = env
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("%v: %s %v", args, out, err)
				}
			}
			run("index")
			export := filepath.Join(t.TempDir(), "export")
			if len(got) == 0 {
				cmd := exec.Command(binary, "okf", "export", "--destination", export)
				cmd.Dir, cmd.Env = root, env
				out, err := cmd.CombinedOutput()
				if err == nil || !strings.Contains(string(out), "No synthesized concepts stored yet") {
					t.Fatalf("reference retained filtered file: %s %v", out, err)
				}
				return
			}
			run("okf", "export", "--destination", export)
			files := map[string]string{}
			if err := filepath.WalkDir(export, func(p string, d os.DirEntry, err error) error {
				if err != nil {
					return err
				}
				if d.IsDir() {
					return nil
				}
				rel, err := filepath.Rel(export, p)
				if err != nil {
					return err
				}
				b, err := os.ReadFile(p)
				if err != nil {
					return err
				}
				files[filepath.ToSlash(rel)] = string(b)
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if len(got) != len(files) {
				t.Errorf("concept count native=%d reference=%d files=%v", len(got), len(files), files)
			}
			for _, doc := range got {
				want, ok := files[doc.ID]
				if !ok {
					t.Errorf("missing reference identity %s", doc.ID)
					continue
				}
				if actual := RenderKnowledgeDocument(doc); actual != want {
					t.Errorf("document %s\nnative:\n%s\nreference:\n%s", doc.ID, actual, want)
				}
			}
		})
	}
}
