package tools

import (
	"errors"
	"math"
	"path/filepath"
	"testing"

	"github.com/nitecon/amux/storage"
)

func knowledgeAccessFixture(t *testing.T) *storage.Store {
	t.Helper()
	s, err := storage.Open(t.Context(), filepath.Join(t.TempDir(), "knowledge.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	for _, project := range []string{"first", "second"} {
		if err := s.InsertProject(t.Context(), storage.Project{Ident: project, ChannelName: project, Kind: "adhoc"}); err != nil {
			t.Fatal(err)
		}
	}
	return s
}

func TestKnowledgeAccessDeduplicatesReadsAndKeepsScopesSeparate(t *testing.T) {
	s := knowledgeAccessFixture(t)
	for i := int64(1); i <= 2; i++ {
		got, err := KnowledgeAccess(t.Context(), s, "first", KnowledgeAccessRequest{Resources: []string{"okf://resource", "okf://resource"}, Increment: true})
		if err != nil || len(got.Resources) != 1 || got.Resources["okf://resource"].AccessCount != i || got.Resources["okf://resource"].BaselineKnown {
			t.Fatalf("read %d: %+v %v", i, got, err)
		}
	}
	got, err := KnowledgeAccess(t.Context(), s, "second", KnowledgeAccessRequest{Resources: []string{"okf://resource"}})
	if err != nil || got.Resources["okf://resource"].AccessCount != 0 {
		t.Fatalf("other scope: %+v %v", got, err)
	}
	if err := s.WithGatewayMemoryTx(t.Context(), func(tx *storage.GatewayMemoryTx) error {
		_, found, err := tx.KnowledgeAccess(t.Context(), "second", "okf://resource")
		if found {
			t.Error("count lookup inserted a row")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestKnowledgeAccessImportsOnlyContributionDeltas(t *testing.T) {
	s := knowledgeAccessFixture(t)
	item := KnowledgeAccessContribution{ResourceURI: "okf://resource", SourceNamespace: "installation-one", SourceResourceID: "project/42", AccessCount: 7}
	importCount := func(item KnowledgeAccessContribution, want int64) {
		t.Helper()
		got, err := KnowledgeAccess(t.Context(), s, "first", KnowledgeAccessRequest{Imports: []KnowledgeAccessContribution{item}})
		if err != nil || got.Resources[item.ResourceURI].AccessCount != want || got.Resources[item.ResourceURI].BaselineKnown {
			t.Fatalf("import %+v: %+v %v", item, got, err)
		}
	}
	importCount(item, 7)
	if _, err := KnowledgeAccess(t.Context(), s, "first", KnowledgeAccessRequest{Resources: []string{item.ResourceURI}, Increment: true}); err != nil {
		t.Fatal(err)
	}
	importCount(item, 8)
	item.AccessCount = 9
	importCount(item, 10)
	other := item
	other.SourceNamespace, other.AccessCount = "installation-two", 3
	importCount(other, 13)
	item.AccessCount = 8
	first := item
	first.ResourceURI, first.AccessCount = "okf://rolled-back", 1
	if _, err := KnowledgeAccess(t.Context(), s, "first", KnowledgeAccessRequest{Imports: []KnowledgeAccessContribution{first, item}}); !errors.Is(err, ErrKnowledgeAccessContribution) {
		t.Fatalf("decreasing contribution: %v", err)
	}
	got, err := KnowledgeAccess(t.Context(), s, "first", KnowledgeAccessRequest{Resources: []string{item.ResourceURI, first.ResourceURI}})
	if err != nil || got.Resources[item.ResourceURI].AccessCount != 13 || got.Resources[first.ResourceURI].AccessCount != 0 {
		t.Fatalf("partial import escaped rollback: %+v %v", got, err)
	}
}

func TestKnowledgeAccessOverflowDoesNotCommitPartialImports(t *testing.T) {
	s := knowledgeAccessFixture(t)
	seed := KnowledgeAccessContribution{ResourceURI: "okf://full", SourceNamespace: "one", SourceResourceID: "1", AccessCount: math.MaxInt64}
	if _, err := KnowledgeAccess(t.Context(), s, "first", KnowledgeAccessRequest{Imports: []KnowledgeAccessContribution{seed}}); err != nil {
		t.Fatal(err)
	}
	if _, err := KnowledgeAccess(t.Context(), s, "first", KnowledgeAccessRequest{Resources: []string{seed.ResourceURI}, Increment: true}); err == nil {
		t.Fatal("counter overflow accepted")
	}
	seed.SourceNamespace, seed.AccessCount = "two", 1
	if _, err := KnowledgeAccess(t.Context(), s, "first", KnowledgeAccessRequest{Imports: []KnowledgeAccessContribution{seed}}); err == nil {
		t.Fatal("import overflow accepted")
	}
	if err := s.WithGatewayMemoryTx(t.Context(), func(tx *storage.GatewayMemoryTx) error {
		_, found, err := tx.KnowledgeAccessImport(t.Context(), "first", seed.ResourceURI, "two", "1")
		if found {
			t.Error("failed import retained a contribution")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}
