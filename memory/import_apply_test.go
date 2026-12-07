package memory

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/nitecon/amux/storage"
)

type applyFixtureTransport struct {
	store           *storage.Store
	imports         int
	failAfter       int
	tamper          bool
	deleteAfterPage bool
}

func (f *applyFixtureTransport) ImportCurrentMemories(ctx context.Context, project string, request ImportCurrentRequest) (*ImportCurrentResponse, error) {
	f.imports++
	if f.failAfter > 0 && f.imports > f.failAfter {
		return nil, errors.New("fixture connection lost")
	}
	return ImportCurrent(ctx, f.store, project, request)
}
func (f *applyFixtureTransport) PullMemories(ctx context.Context, project string, request PullRequest) (*PullResponse, error) {
	result, err := Pull(ctx, f.store, project, request)
	if err == nil && f.tamper && len(result.Memories) > 0 {
		result.Memories[0].Content = "changed"
	}
	if err == nil && f.deleteAfterPage && result.HasMore && len(result.Memories) > 0 {
		f.deleteAfterPage = false
		id := result.Memories[0].ID
		err = f.store.WithGatewayMemoryTx(ctx, func(tx *storage.GatewayMemoryTx) error {
			revision, err := tx.Revision(ctx, project)
			if err != nil {
				return err
			}
			return tx.DeleteMemory(ctx, project, id, revision+1)
		})
	}
	return result, err
}

func TestApplyLegacyMemoryRejectsChangedScopeDuringVerification(t *testing.T) {
	store := searchFixtureStore(t)
	first := importFixture("a36b4afa-be55-4436-8449-a9bb94df2372")
	second := importFixture("b36b4afa-be55-4436-8449-a9bb94df2372")
	plan := []LegacyImportBatch{{ProjectIdent: "alpha", Request: ImportCurrentRequest{SourceNamespace: "fixture", SourceSHA256: strings.Repeat("a", 64), Memories: []ImportCurrentItem{first, second}}}}
	got, err := ApplyLegacyMemory(t.Context(), &applyFixtureTransport{store: store, deleteAfterPage: true}, plan)
	if err == nil || !strings.Contains(err.Error(), "scope changed") || len(got.Batches) != 1 || got.Batches[0].Verified || got.Batches[0].Receipt == nil {
		t.Fatalf("changed scope verification=%+v err=%v", got, err)
	}
}

func TestApplyLegacyMemoryVerifiesAndRetriesWithoutDoubleCounting(t *testing.T) {
	store := searchFixtureStore(t)
	item := importFixture("a36b4afa-be55-4436-8449-a9bb94df2372")
	plan := []LegacyImportBatch{{ProjectIdent: "alpha", Request: ImportCurrentRequest{SourceNamespace: "fixture", SourceSHA256: strings.Repeat("a", 64), Memories: []ImportCurrentItem{item}}}}
	gateway := &applyFixtureTransport{store: store}
	for _, action := range []string{"created", "unchanged"} {
		got, err := ApplyLegacyMemory(t.Context(), gateway, plan)
		if err != nil || len(got.Batches) != 1 || !got.Batches[0].Verified || got.Batches[0].Receipt.Results[0].Action != action {
			t.Fatalf("apply %s=%+v %v", action, got, err)
		}
	}
	if err := store.WithGatewayMemoryTx(t.Context(), func(tx *storage.GatewayMemoryTx) error {
		access, _, err := tx.MemoryAccess(t.Context(), "alpha", item.LegacyID)
		if err == nil && access.Count != 7 {
			return fmt.Errorf("duplicate access contribution: %+v", access)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestApplyLegacyMemoryRetainsPartialAndRejectsMismatchedPull(t *testing.T) {
	store := searchFixtureStore(t)
	first := importFixture("a36b4afa-be55-4436-8449-a9bb94df2372")
	second := importFixture("b36b4afa-be55-4436-8449-a9bb94df2372")
	makeBatch := func(item ImportCurrentItem) LegacyImportBatch {
		return LegacyImportBatch{ProjectIdent: "alpha", Request: ImportCurrentRequest{SourceNamespace: "fixture", SourceSHA256: strings.Repeat("a", 64), Memories: []ImportCurrentItem{item}}}
	}
	gateway := &applyFixtureTransport{store: store, failAfter: 1}
	got, err := ApplyLegacyMemory(t.Context(), gateway, []LegacyImportBatch{makeBatch(first), makeBatch(second)})
	if err == nil || gateway.imports != 2 || len(got.Batches) != 2 || !got.Batches[0].Verified || got.Batches[1].Verified || got.Batches[1].Receipt != nil {
		t.Fatalf("partial=%+v err=%v calls=%d", got, err, gateway.imports)
	}
	gateway = &applyFixtureTransport{store: store, tamper: true}
	got, err = ApplyLegacyMemory(t.Context(), gateway, []LegacyImportBatch{makeBatch(first)})
	if err == nil || len(got.Batches) != 1 || got.Batches[0].Verified || got.Batches[0].Receipt == nil || gateway.imports != 1 {
		t.Fatalf("tampered=%+v err=%v", got, err)
	}
}

func TestApplyLegacyMemoryResumesWithUpdatedSourceAccess(t *testing.T) {
	store := searchFixtureStore(t)
	id := "a36b4afa-be55-4436-8449-a9bb94df2372"
	row := planFixture(id, nil)
	row.Fields["access_count"] = int64(3)
	source := &LegacyMemorySource{SHA256: strings.Repeat("a", 64), Memories: map[string]LegacyMemory{id: row}}
	options := LegacyImportOptions{SourceNamespace: "fixture", Projects: []LegacyProjectMapping{{Destination: "alpha"}}}
	plan, err := PlanLegacyMemory(source, options)
	if err != nil {
		t.Fatal(err)
	}
	gateway := &applyFixtureTransport{store: store}
	if got, err := ApplyLegacyMemory(t.Context(), gateway, plan); err != nil || !got.Batches[0].Verified {
		t.Fatalf("initial: %+v %v", got, err)
	}
	row.Fields["access_count"] = int64(5)
	source.SHA256 = strings.Repeat("b", 64)
	plan, err = PlanLegacyMemory(source, options)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := ApplyLegacyMemory(t.Context(), gateway, plan); err != nil || !got.Batches[0].Verified {
		t.Fatalf("resume: %+v %v", got, err)
	}
	if err := store.WithGatewayMemoryTx(t.Context(), func(tx *storage.GatewayMemoryTx) error {
		access, _, err := tx.MemoryAccess(t.Context(), "alpha", id)
		if err == nil && access.Count != 5 {
			return fmt.Errorf("baseline=%+v", access)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestImportMetadataEqualityPreservesNumbersAndRejectsTrailingData(t *testing.T) {
	if !sameAppliedMetadata([]byte(`{"n":9007199254740993}`), []byte(`{ "n":9007199254740993 }`)) {
		t.Fatal("same metadata did not match")
	}
	if sameAppliedMetadata([]byte(`{"n":9007199254740993}`), []byte(`{"n":9007199254740992}`)) {
		t.Fatal("large numbers rounded")
	}
	if sameAppliedMetadata([]byte(`{"n":1} {}`), []byte(`{"n":1}`)) {
		t.Fatal("trailing data accepted")
	}
}
