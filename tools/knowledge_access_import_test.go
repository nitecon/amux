package tools

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/nitecon/amux/storage"
)

type importAccessFixture struct {
	store           *storage.Store
	failAfterCommit bool
}

type batchAccessFixture struct{ calls int }

func (f *batchAccessFixture) KnowledgeAccess(_ context.Context, _ string, req KnowledgeAccessRequest) (*KnowledgeAccessResponse, error) {
	f.calls++
	if f.calls == 2 {
		return nil, errors.New("second batch failed")
	}
	if len(req.Imports) > KnowledgeAccessLimit {
		return nil, errors.New("oversized batch")
	}
	return &KnowledgeAccessResponse{}, nil
}

func TestImportKnowledgeAccessBatchPartialReceipt(t *testing.T) {
	items := make([]KnowledgeAccessContribution, KnowledgeAccessLimit+1)
	for i := range items {
		items[i] = KnowledgeAccessContribution{ResourceURI: fmt.Sprintf("uri:%d", i), SourceNamespace: "source", SourceResourceID: fmt.Sprint(i), AccessCount: 1}
	}
	fixture := &batchAccessFixture{}
	completed, err := importKnowledgeAccessBatches(t.Context(), fixture, "first", items)
	if err == nil || completed != KnowledgeAccessLimit || fixture.calls != 2 {
		t.Fatalf("completed=%d calls=%d err=%v", completed, fixture.calls, err)
	}
}

func (f *importAccessFixture) Projects(context.Context) ([]storage.ProjectOverview, error) {
	return []storage.ProjectOverview{{Project: storage.Project{Ident: "first"}}}, nil
}
func (f *importAccessFixture) KnowledgeAccess(ctx context.Context, project string, req KnowledgeAccessRequest) (*KnowledgeAccessResponse, error) {
	result, err := KnowledgeAccess(ctx, f.store, project, req)
	if err == nil && f.failAfterCommit {
		f.failAfterCommit = false
		return nil, errors.New("lost response")
	}
	return result, err
}

func TestKnowledgeImportAccessResumeAndDelta(t *testing.T) {
	ctx := t.Context()
	source := importSourceFixture(t)
	repo, git := newFixtureImportCheckout(t)
	resources := source.Tables["resources"]
	for _, row := range resources.Rows {
		for i, column := range resources.Columns {
			if row[i] == nil && (column == "external_id" || column == "kind" || column == "title" || column == "origin_id") {
				row[i] = "fixture"
			}
		}
	}
	source.Tables["resources"] = resources
	table := source.Tables["resource_access"]
	for i, column := range table.Columns {
		if column == "access_count" {
			table.Rows[0][i] = int64(7)
		}
	}
	source.Tables["resource_access"] = table
	store := knowledgeAccessFixture(t)
	fixture := &importAccessFixture{store: store, failAfterCommit: true}
	options := KnowledgeGitImport{SourceNamespace: "install", SourceProject: "project", DestinationProject: "first", Checkout: repo, Directory: "knowledge/imported"}
	before := len(git.committed)
	missing := options
	missing.DestinationProject = "absent"
	if receipt, err := importKnowledgeWithAccess(ctx, fixture, source, missing, git); err == nil || receipt.FilesImported || len(git.committed) != before {
		t.Fatalf("missing project wrote Git: %+v err=%v", receipt, err)
	}
	receipt, err := importKnowledgeWithAccess(ctx, fixture, source, options, git)
	if err == nil || !receipt.FilesImported || receipt.CountsImported || receipt.CountContributions != 0 {
		t.Fatalf("uncertain receipt %+v err=%v", receipt, err)
	}
	uri := "okf://project/path"
	if _, err := KnowledgeAccess(ctx, store, "first", KnowledgeAccessRequest{Resources: []string{uri}, Increment: true}); err != nil {
		t.Fatal(err)
	}
	committed := len(git.committed)
	receipt, err = importKnowledgeWithAccess(ctx, fixture, source, options, git)
	if err != nil || !receipt.FilesImported || !receipt.CountsImported || receipt.CountContributions != 2 {
		t.Fatalf("resume %+v err=%v", receipt, err)
	}
	if len(git.committed) != committed {
		t.Fatalf("retry made additional Git commits: got %d, want %d", len(git.committed), committed)
	}
	read := func(want int64) {
		t.Helper()
		result, err := KnowledgeAccess(ctx, store, "first", KnowledgeAccessRequest{Resources: []string{uri}})
		if err != nil || result.Resources[uri].AccessCount != want {
			t.Fatalf("count %+v want=%d err=%v", result, want, err)
		}
	}
	read(8)
	item := KnowledgeAccessContribution{ResourceURI: uri, SourceNamespace: "install", SourceResourceID: `["project",1]`, AccessCount: 9}
	if _, err := KnowledgeAccess(ctx, store, "first", KnowledgeAccessRequest{Imports: []KnowledgeAccessContribution{item}}); err != nil {
		t.Fatal(err)
	}
	read(10)
}
