package tools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestSpecYAMLPreservesDateTextAndNumbers(t *testing.T) {
	root := t.TempDir()
	manifest := "metadata:\n  title: YAML\n  date: &date 2026-01-01\n  repeated: *date\n  large: 9007199254740993\nitems: []\n"
	if err := os.WriteFile(filepath.Join(root, "manifest.yaml"), []byte(manifest), 0600); err != nil {
		t.Fatal(err)
	}
	source, err := LoadSpecSource(t.Context(), root, "manifest.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var document struct {
		Metadata struct {
			Date     string      `json:"date"`
			Repeated string      `json:"repeated"`
			Large    json.Number `json:"large"`
		} `json:"metadata"`
	}
	if err := json.Unmarshal(source.Manifest, &document); err != nil {
		t.Fatal(err)
	}
	if document.Metadata.Date != "2026-01-01" || document.Metadata.Repeated != "2026-01-01" || document.Metadata.Large.String() != "9007199254740993" {
		t.Fatalf("manifest: %s", source.Manifest)
	}
}

func TestLoadSpecSource(t *testing.T) {
	roots := []string{t.TempDir(), t.TempDir()}
	for i, root := range roots {
		manifest := `{"metadata":{"title":"Feature"},"source_doc":"design.md","large":9007199254740993,"items":[{"title":"One","spec_file":"one.md"},{"title":"Two","file_path":"missing.md"}]}`
		if err := os.WriteFile(filepath.Join(root, "manifest.json"), []byte(manifest), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "one.md"), []byte([]string{"one", "two"}[i]), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for i, root := range roots {
		spec, err := LoadSpecSource(t.Context(), root, "manifest.json")
		if err != nil {
			t.Fatal(err)
		}
		if spec.Title != "Feature" || spec.SourceDoc == nil || *spec.SourceDoc != "design.md" || len(spec.FileBodies) != 1 || spec.FileBodies["one.md"] != []string{"one", "two"}[i] || !strings.Contains(string(spec.Manifest), "9007199254740993") {
			t.Fatalf("source: %+v %s", spec, spec.Manifest)
		}
	}
	absolute, err := LoadSpecSource(t.Context(), roots[0], filepath.Join(roots[1], "manifest.json"))
	if err != nil || absolute.FileBodies["one.md"] != "two" {
		t.Fatalf("absolute selection: %+v %v", absolute, err)
	}
	throughMissing, err := LoadSpecSource(t.Context(), roots[0], "missing/../manifest.json")
	if runtime.GOOS == "windows" {
		// Win32 normalizes ordinary paths before opening them.
		if err != nil || throughMissing.Title != "Feature" || throughMissing.FileBodies["one.md"] != "one" || !strings.Contains(string(throughMissing.Manifest), "9007199254740993") {
			t.Fatalf("normalized manifest: %+v %v", throughMissing, err)
		}
	} else if err == nil {
		t.Fatal("missing intermediate path accepted")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err = LoadSpecSource(ctx, roots[0], "manifest.json"); err != context.Canceled {
		t.Fatalf("cancellation: %v", err)
	}
	t.Run("symlink-parent", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("symlink privilege is not guaranteed")
		}
		outer := t.TempDir()
		child := filepath.Join(outer, "child")
		if err := os.Mkdir(child, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(outer, "manifest.json"), []byte(`{"title":"through symlink","items":[]}`), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(child, filepath.Join(roots[0], "link")); err != nil {
			t.Fatal(err)
		}
		spec, err := LoadSpecSource(t.Context(), roots[0], "link/../manifest.json")
		if err != nil || spec.Title != "through symlink" {
			t.Fatalf("spec=%+v err=%v", spec, err)
		}
	})
}

func TestPrepareSpecDirectoryAndOverrides(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "bundle")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string]string{
		"manifest.yaml": "metadata:\n  title: YAML\nsource_doc: design.md\nphases:\n  - id: phase\n    tasks:\n      - id: A\n        title: Task\n        spec_file: task.md\n",
		"manifest.yml":  "title: YML\nitems: []\n",
		"manifest.json": `{"title":"JSON","items":[]}`,
		"task.md":       "task content",
		"override.md":   "replacement body",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	title, doc, bodyFile := "Override", "override-doc", "bundle/override.md"
	source, err := PrepareSpecSource(t.Context(), root, "bundle", SpecSourceOptions{Title: &title, SourceDoc: &doc, BodyFile: &bodyFile})
	if err != nil {
		t.Fatal(err)
	}
	if source.Title != "Override" || source.SourceDoc == nil || *source.SourceDoc != "override-doc" || source.Body != "replacement body" || source.FileBodies["task.md"] != "task content" {
		t.Fatalf("prepared: %+v", source)
	}
	body := "inline"
	if _, err = PrepareSpecSource(t.Context(), root, "bundle", SpecSourceOptions{Body: &body, BodyFile: &bodyFile}); err == nil {
		t.Fatal("conflicting bodies accepted")
	}
	if err = os.Remove(filepath.Join(dir, "manifest.yaml")); err != nil {
		t.Fatal(err)
	}
	source, err = LoadSpecSource(t.Context(), root, "bundle")
	if err != nil || source.Title != "YML" {
		t.Fatalf("yml priority: %+v %v", source, err)
	}
	if err = os.Remove(filepath.Join(dir, "manifest.yml")); err != nil {
		t.Fatal(err)
	}
	source, err = LoadSpecSource(t.Context(), root, "bundle")
	if err != nil || source.Title != "JSON" {
		t.Fatalf("json priority: %+v %v", source, err)
	}
}
