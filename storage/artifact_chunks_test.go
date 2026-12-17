package storage

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func artifactChunkFixture(t *testing.T, s *Store, project string) (*Artifact, *ArtifactVersion, *ArtifactVersion) {
	t.Helper()
	ctx := context.Background()
	if err := s.InsertProject(ctx, fixtureProject(project)); err != nil {
		t.Fatal(err)
	}
	actor, err := s.ResolveArtifactActor(ctx, ArtifactActorIdentity{ActorType: "user", DisplayName: "Chunk fixture"})
	if err != nil {
		t.Fatal(err)
	}
	artifact, err := s.CreateArtifact(ctx, ArtifactInsert{ProjectIdent: project, Kind: "spec", Title: "Chunk fixture", CreatedByActorID: actor.ActorID})
	if err != nil {
		t.Fatal(err)
	}
	body := "body"
	first, err := s.CreateArtifactVersion(ctx, project, artifact.ArtifactID, ArtifactVersionInsert{Body: &body, CreatedByActorID: actor.ActorID})
	if err != nil {
		t.Fatal(err)
	}
	second, err := s.CreateArtifactVersion(ctx, project, artifact.ArtifactID, ArtifactVersionInsert{ParentVersionID: &first.Record.ArtifactVersionID, Body: &body, CreatedByActorID: actor.ActorID})
	if err != nil {
		t.Fatal(err)
	}
	return artifact, first.Record, second.Record
}

func TestArtifactChunksAddressScopeAndSupersession(t *testing.T) {
	ctx := context.Background()
	s := testStore(t)
	artifact, first, second := artifactChunkFixture(t, s, "chunks")
	meta := json.RawMessage(`{"status":"ready"}`)
	old, replayed, err := s.CreateArtifactChunk(ctx, "CHUNKS", artifact.ArtifactID, ArtifactChunkInsert{
		ArtifactVersionID: first.ArtifactVersionID, ChildAddress: "manifest.items[T1]", Text: "old",
		App: artifactStringPtr("docs"), Label: artifactStringPtr("api"), Kind: artifactStringPtr("spec"), Metadata: meta,
	})
	if err != nil || old == nil || replayed || old.Metadata == nil || string(old.Metadata) != string(meta) {
		t.Fatalf("insert old chunk: %+v replayed=%v err=%v", old, replayed, err)
	}
	duplicate, replayed, err := s.CreateArtifactChunk(ctx, "chunks", artifact.ArtifactID, ArtifactChunkInsert{
		ArtifactVersionID: first.ArtifactVersionID, ChildAddress: "manifest.items[T1]", Text: strings.Repeat("x", (8<<10)+1),
	})
	if err != nil || !replayed || duplicate == nil || duplicate.ChunkID != old.ChunkID || duplicate.Text != "old" {
		t.Fatalf("natural address replay: %+v replayed=%v err=%v", duplicate, replayed, err)
	}
	if _, _, err := s.CreateArtifactChunk(ctx, "chunks", artifact.ArtifactID, ArtifactChunkInsert{
		ArtifactVersionID: first.ArtifactVersionID, ChildAddress: "manifest.items[oversized]", Text: strings.Repeat("x", (8<<10)+1),
	}); !isSizeLimitToken(err, "chunk_text_too_large") {
		t.Fatalf("new oversized chunk: %v", err)
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO artifact_chunks(chunk_id,artifact_id,artifact_version_id,child_address,text,created_at) VALUES('duplicate',?,?,?,?,?)`, artifact.ArtifactID, first.ArtifactVersionID, "manifest.items[T1]", "raw duplicate", 1); err == nil {
		t.Fatal("raw duplicate natural address bypassed unique constraint")
	}
	newer, replayed, err := s.CreateArtifactChunk(ctx, "chunks", artifact.ArtifactID, ArtifactChunkInsert{
		ArtifactVersionID: second.ArtifactVersionID, ChildAddress: "manifest.items[T1]", Text: "new",
	})
	if err != nil || replayed || newer == nil {
		t.Fatalf("insert newer: %+v replayed=%v err=%v", newer, replayed, err)
	}
	if err := s.MarkArtifactChunkSuperseded(ctx, "chunks", artifact.ArtifactID, old.ChunkID, newer.ChunkID); err != nil {
		t.Fatal(err)
	}
	if got, err := s.GetArtifactChunkByAddress(ctx, "chunks", artifact.ArtifactID, first.ArtifactVersionID, "manifest.items[T1]"); err != nil || got == nil || got.SupersededByChunkID == nil || *got.SupersededByChunkID != newer.ChunkID {
		t.Fatalf("address lookup lost supersession: %+v %v", got, err)
	}
	if got, err := s.GetArtifactChunkByAddress(ctx, "chunks", artifact.ArtifactID, first.ArtifactVersionID, "manifest.items[T1]"); err != nil || got == nil || got.Text != "old" || got.ArtifactVersionID != first.ArtifactVersionID {
		t.Fatalf("superseded history changed: %+v %v", got, err)
	}
	current, err := s.ListArtifactChunks(ctx, "chunks", artifact.ArtifactID, ArtifactChunkFilter{})
	if err != nil || len(current) != 1 || current[0].ChunkID != newer.ChunkID {
		t.Fatalf("current chunks: %+v %v", current, err)
	}
	history, err := s.ListArtifactChunks(ctx, "chunks", artifact.ArtifactID, ArtifactChunkFilter{IncludeSuperseded: true, ArtifactVersionID: first.ArtifactVersionID})
	if err != nil || len(history) != 1 || history[0].ChunkID != old.ChunkID {
		t.Fatalf("historical chunks: %+v %v", history, err)
	}
	if cross, err := s.ListArtifactChunks(ctx, "other-project", artifact.ArtifactID, ArtifactChunkFilter{IncludeSuperseded: true}); err != nil || len(cross) != 0 {
		t.Fatalf("cross-project list leaked: %+v %v", cross, err)
	}
	if cross, err := s.GetArtifactChunkByAddress(ctx, "other-project", artifact.ArtifactID, first.ArtifactVersionID, "manifest.items[T1]"); err != nil || cross != nil {
		t.Fatalf("cross-project address lookup leaked: %+v %v", cross, err)
	}
	if err := s.MarkArtifactChunkSuperseded(ctx, "other-project", artifact.ArtifactID, old.ChunkID, newer.ChunkID); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.GetArtifactChunkByAddress(ctx, "chunks", artifact.ArtifactID, first.ArtifactVersionID, "manifest.items[T1]"); got == nil || got.SupersededByChunkID == nil {
		t.Fatalf("foreign project superseded chunk: %+v", got)
	}
}

func TestArtifactChunksMigrationPreservesExistingRows(t *testing.T) {
	s := testStore(t)
	artifact, first, _ := artifactChunkFixture(t, s, "chunk-migration")
	chunk, _, err := s.CreateArtifactChunk(context.Background(), "chunk-migration", artifact.ArtifactID, ArtifactChunkInsert{ArtifactVersionID: first.ArtifactVersionID, ChildAddress: "section", Text: "retained"})
	if err != nil {
		t.Fatal(err)
	}
	tx, err := s.db.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := migrateArtifactChunks(context.Background(), tx); err != nil {
		_ = tx.Rollback()
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetArtifactChunkByAddress(context.Background(), "chunk-migration", artifact.ArtifactID, first.ArtifactVersionID, "section")
	if err != nil || got == nil || got.ChunkID != chunk.ChunkID || got.Text != "retained" {
		t.Fatalf("migration did not preserve chunk: %+v %v", got, err)
	}
}

func TestArtifactChunkQuotaThresholdsAndLiveProjectCount(t *testing.T) {
	ctx := context.Background()
	s := testStore(t)
	artifact, firstVersion, secondVersion := artifactChunkFixture(t, s, "chunk-quota-a")
	otherArtifact, otherFirst, _ := artifactChunkFixture(t, s, "chunk-quota-b")
	limits := defaultArtifactWriteLimits()
	limits.ChunkSoft, limits.ChunkHard = 1, 2

	old, replay, err := s.createArtifactChunkWithLimits(ctx, "chunk-quota-a", artifact.ArtifactID, ArtifactChunkInsert{
		ArtifactVersionID: firstVersion.ArtifactVersionID, ChildAddress: "item", Text: "old",
	}, &limits)
	if err != nil || replay || old == nil {
		t.Fatalf("first chunk: chunk=%+v replay=%v err=%v", old, replay, err)
	}
	if _, _, err := s.createArtifactChunkWithLimits(ctx, "chunk-quota-b", otherArtifact.ArtifactID, ArtifactChunkInsert{
		ArtifactVersionID: otherFirst.ArtifactVersionID, ChildAddress: "item", Text: "other project",
	}, &limits); err != nil {
		t.Fatalf("other project chunk: %v", err)
	}
	assertChunkQuota(t, s, "chunk-quota-a", limits, 1, false)

	newer, replay, err := s.createArtifactChunkWithLimits(ctx, "chunk-quota-a", artifact.ArtifactID, ArtifactChunkInsert{
		ArtifactVersionID: secondVersion.ArtifactVersionID, ChildAddress: "item", Text: "new",
	}, &limits)
	if err != nil || replay || newer == nil {
		t.Fatalf("replacement chunk: chunk=%+v replay=%v err=%v", newer, replay, err)
	}
	if err := s.MarkArtifactChunkSuperseded(ctx, "chunk-quota-a", artifact.ArtifactID, old.ChunkID, newer.ChunkID); err != nil {
		t.Fatal(err)
	}
	assertChunkQuota(t, s, "chunk-quota-a", limits, 1, false)

	second, replay, err := s.createArtifactChunkWithLimits(ctx, "chunk-quota-a", artifact.ArtifactID, ArtifactChunkInsert{
		ArtifactVersionID: secondVersion.ArtifactVersionID, ChildAddress: "another-item", Text: "second live",
	}, &limits)
	if err != nil || replay || second == nil {
		t.Fatalf("second live chunk: chunk=%+v replay=%v err=%v", second, replay, err)
	}
	assertChunkQuota(t, s, "chunk-quota-a", limits, 2, true)
	assertChunkQuota(t, s, "chunk-quota-b", limits, 1, false)

	_, _, err = s.createArtifactChunkWithLimits(ctx, "chunk-quota-a", artifact.ArtifactID, ArtifactChunkInsert{
		ArtifactVersionID: secondVersion.ArtifactVersionID, ChildAddress: "over-hard", Text: "rejected",
	}, &limits)
	var quotaErr *ArtifactQuotaError
	if !errors.As(err, &quotaErr) || quotaErr.Token() != "quota_chunk_exceeded" || quotaErr.Current != 2 || quotaErr.Limit != 2 {
		t.Fatalf("hard chunk quota error: %#v", err)
	}
	var count int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM artifact_chunks WHERE artifact_id=? AND superseded_by_chunk_id IS NULL`, artifact.ArtifactID).Scan(&count); err != nil || count != 2 {
		t.Fatalf("hard reject changed live chunk count: %d, %v", count, err)
	}

	replayed, replay, err := s.createArtifactChunkWithLimits(ctx, "chunk-quota-a", artifact.ArtifactID, ArtifactChunkInsert{
		ArtifactVersionID: secondVersion.ArtifactVersionID, ChildAddress: "another-item", Text: strings.Repeat("x", int(limits.ChunkTextMaxBytes)+1),
	}, &limits)
	if err != nil || !replay || replayed == nil || replayed.ChunkID != second.ChunkID || replayed.Text != second.Text {
		t.Fatalf("natural-address replay at hard quota: chunk=%+v replay=%v err=%v", replayed, replay, err)
	}
}

func TestArtifactChunkQuotaDefaultsAndEnvironment(t *testing.T) {
	defaults, err := parseArtifactWriteLimits(func(string) (string, bool) { return "", false })
	if err != nil || defaults.ChunkSoft != 100000 || defaults.ChunkHard != 200000 {
		t.Fatalf("chunk quota defaults: %+v err=%v", defaults, err)
	}
	values := map[string]string{"PROJECT_CHUNK_SOFT": "7", "PROJECT_CHUNK_HARD": "9"}
	configured, err := parseArtifactWriteLimits(func(key string) (string, bool) { value, ok := values[key]; return value, ok })
	if err != nil || configured.ChunkSoft != 7 || configured.ChunkHard != 9 {
		t.Fatalf("chunk quota env values: %+v err=%v", configured, err)
	}
	values["PROJECT_CHUNK_SOFT"], values["PROJECT_CHUNK_HARD"] = "10", "9"
	if _, err := parseArtifactWriteLimits(func(key string) (string, bool) { value, ok := values[key]; return value, ok }); err == nil || !strings.Contains(err.Error(), "PROJECT_CHUNK_SOFT") {
		t.Fatalf("inverted chunk quota thresholds: %v", err)
	}
}

func assertChunkQuota(t *testing.T, s *Store, project string, limits ArtifactWriteLimits, current uint64, hard bool) {
	t.Helper()
	tx, err := s.db.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	warnings, err := checkArtifactQuota(context.Background(), tx, project, "chunk", limits)
	_ = tx.Rollback()
	if hard {
		var quotaErr *ArtifactQuotaError
		if !errors.As(err, &quotaErr) || quotaErr.Current != current {
			t.Fatalf("project %s hard quota current=%d error=%v", project, current, err)
		}
		return
	}
	if err != nil || len(warnings) != 1 || warnings[0].Token() != "quota_chunk_soft" || warnings[0].Current != current {
		t.Fatalf("project %s chunk quota warnings=%+v err=%v current=%d", project, warnings, err, current)
	}
}
