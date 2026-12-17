package tools

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestKnowledgeGitPreviewIsReadOnlyAndDoesNotExposeSourceContent(t *testing.T) {
	path := knowledgeSourceFixture(t, 2, false)
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`UPDATE resource_versions SET indexed_at=id,body='private-body-marker'; UPDATE resources SET metadata_json='private-metadata-marker'; INSERT INTO resources(id,project_id,namespace,origin_kind,authority,canonical_uri) VALUES(3,'project','symbol','local-derived','derived','symbol:derived')`)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	source, err := ReadKnowledgeSource(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	checkout := t.TempDir()
	sentinel := filepath.Join(checkout, "keep.txt")
	if err := os.WriteFile(sentinel, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	options := KnowledgeGitImport{SourceNamespace: "fixture", SourceProject: "project", DestinationProject: "target", Checkout: checkout, Directory: "knowledge/imported"}
	preview, err := PreviewKnowledgeGit(source, options)
	if err != nil {
		t.Fatal(err)
	}
	if preview.SourceSHA256 != source.SHA256 || preview.SelectedResourceCount != 2 || preview.RetainedVersionCount != 2 || preview.Excluded["derived_code"] != 1 || preview.IntendedCommitCount != 5 || preview.CheckoutChecked || preview.CleanupReady {
		t.Fatalf("preview=%+v", preview)
	}
	wire, err := json.Marshal(preview)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(wire), "private-body-marker") || strings.Contains(string(wire), "private-metadata-marker") {
		t.Fatalf("source content leaked: %s", wire)
	}
	entries, err := os.ReadDir(checkout)
	if err != nil || len(entries) != 1 || entries[0].Name() != "keep.txt" {
		t.Fatalf("checkout changed: %v %v", entries, err)
	}
	data, err := os.ReadFile(sentinel)
	if err != nil || string(data) != "keep" {
		t.Fatalf("sentinel changed: %q %v", data, err)
	}
}

func TestKnowledgeGitPreviewRejectsUnsupportedSourceAndOptions(t *testing.T) {
	source, repo := importSourceFixture(t), t.TempDir()
	options := KnowledgeGitImport{SourceNamespace: "fixture", SourceProject: "project", DestinationProject: "target", Checkout: repo, Directory: "knowledge"}
	for _, dir := range []string{"", "../escape", ".git/import"} {
		bad := options
		bad.Directory = dir
		if _, err := PreviewKnowledgeGit(source, bad); err == nil {
			t.Errorf("accepted directory %q", dir)
		}
	}
	bad := options
	bad.SourceProject = "__global__"
	if _, err := PreviewKnowledgeGit(source, bad); err == nil {
		t.Fatal("accepted global source")
	}
	table := source.Tables["resources"]
	row := table.Rows[0]
	row[knowledgeColumn(table, "namespace")] = "unsupported"
	if _, err := PreviewKnowledgeGit(source, options); err == nil {
		t.Fatal("accepted unsupported resource authority")
	}
}

func TestKnowledgeGitOptionsSharedBetweenPreviewAndApply(t *testing.T) {
	source := importSourceFixture(t)
	repo, git := newFixtureImportCheckout(t)
	options := KnowledgeGitImport{SourceNamespace: "fixture", SourceProject: "project", DestinationProject: "target", Checkout: repo, Directory: "knowledge"}
	for _, tc := range []struct {
		name   string
		change func(*KnowledgeSource, *KnowledgeGitImport)
	}{
		{"nonhex hash", func(s *KnowledgeSource, _ *KnowledgeGitImport) { s.SHA256 = strings.Repeat("z", 64) }},
		{"missing checkout", func(_ *KnowledgeSource, o *KnowledgeGitImport) { o.Checkout = "  " }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, o := source, options
			tc.change(&s, &o)
			if _, err := PreviewKnowledgeGit(s, o); err == nil {
				t.Fatal("preview accepted invalid options")
			}
			if err := importKnowledgeGit(t.Context(), s, o, git); err == nil {
				t.Fatal("apply accepted invalid options")
			}
		})
	}
	table := source.Tables["resources"]
	for _, row := range table.Rows {
		col := knowledgeColumn(table, "project_id")
		if row[col] == "project" {
			row[col] = ""
		}
	}
	options.SourceProject = ""
	preview, err := PreviewKnowledgeGit(source, options)
	if err != nil || preview.SourceProject != "" || preview.SelectedResourceCount != 2 {
		t.Fatalf("empty source preview=%+v %v", preview, err)
	}
	if err := importKnowledgeGit(t.Context(), source, options, git); err != nil {
		t.Fatalf("empty source apply: %v", err)
	}
}
