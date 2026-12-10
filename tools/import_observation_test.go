package tools

import (
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestKnowledgeGitPreservesObservationsAndExcludesSynthesis(t *testing.T) {
	_, repo := importGitFixture(t)
	path := knowledgeSourceFixture(t, 2, false)
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`
UPDATE resources SET external_id=CASE id WHEN 1 THEN 'base' ELSE 'actor' END,title=CASE id WHEN 1 THEN 'Base' ELSE 'Actor' END,kind='Thing';
UPDATE resource_versions SET indexed_at=id;
UPDATE edges SET relation='uses',confidence='high';
INSERT INTO resources(id,project_id,namespace,external_id,canonical_uri,kind,title,origin_kind,origin_id,authority,status,current_version_id,metadata_json) VALUES
(3,'project','okf','observations/unit.md','okf://project/okf-observe/observations/unit.md','Observation','Observed task','local-derived','okf-observe','derived','draft',14,'{"extractor":"okf-observe/1","work_id":"unit"}'),
(4,'project','okf','code/file.md','okf://project/okf-synth/code/file.md','CodeFile','Synthetic','local-derived','okf-synth','derived','stable',NULL,'{}'),
(5,'project','symbol','key','symbol://project/path#key','symbol/function','Excluded symbol','local-derived','repo://project/path','derived','stable',NULL,'{}');
INSERT INTO resource_versions(id,resource_id,revision,source_format,body,raw_metadata,content_hash,indexed_at) VALUES
(13,3,'old','okf/0.2','original observation','extractor: okf-observe/1','old-hash',13),
(14,3,'new','okf/0.2','durable observation','extractor: okf-observe/1','new-hash',14);
INSERT INTO edges(id,src_resource_id,dst_resource_id,relation,confidence,extractor,source_resource_id,source_version_id,content_hash,metadata_json) VALUES(43,3,5,'observed','high','okf/0.2',3,14,'edge-hash','{}');`)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	source, err := ReadKnowledgeSource(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	opts := KnowledgeGitImport{SourceNamespace: "legacy", SourceProject: "project", DestinationProject: "target", Checkout: repo, Directory: "knowledge/observations"}
	if err := ImportKnowledgeGit(t.Context(), source, opts); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"4", "5"} {
		if _, err := os.Stat(filepath.Join(repo, opts.Directory, "resources", id)); !os.IsNotExist(err) {
			t.Fatalf("derived resource %s retained: %v", id, err)
		}
	}
	catalog, err := LoadImportedKnowledge(t.Context(), repo, opts.Directory, "target")
	if err != nil {
		t.Fatal(err)
	}
	item, err := catalog.Resolve("okf://project/okf-observe/observations/unit.md")
	if err != nil || item == nil || string(item.Body) != "durable observation" || !strings.Contains(string(item.Metadata), "okf-observe/1") {
		t.Fatalf("observation=%+v err=%v", item, err)
	}
	graph, err := catalog.Graph(t.Context(), item.URI, GraphOptions{Direction: "out", Depth: 1, Limit: 10})
	if err != nil || !strings.Contains(graph, "?symbol://project/path#key") {
		t.Fatalf("observation graph=%q err=%v", graph, err)
	}
	commits := strings.Split(importGitCommand(t, repo, "log", "--format=%H", "--", filepath.Join(opts.Directory, "resources/3/body.md")), "\n")
	if len(commits) < 2 {
		t.Fatalf("observation version commits=%v", commits)
	}
	old := importGitCommand(t, repo, "show", commits[len(commits)-1]+":"+filepath.ToSlash(filepath.Join(opts.Directory, "resources/3/body.md")))
	if old != "original observation" {
		t.Fatalf("historical observation body=%q", old)
	}
	unknownPath := knowledgeSourceFixture(t, 2, false)
	unknownDB, err := sql.Open("sqlite", unknownPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = unknownDB.Exec(`UPDATE resources SET namespace='okf',origin_kind='local-derived',authority='derived',origin_id='unrecognized-producer' WHERE id=1; UPDATE resource_versions SET indexed_at=id`); err != nil {
		t.Fatal(err)
	}
	if err = unknownDB.Close(); err != nil {
		t.Fatal(err)
	}
	unknown, err := ReadKnowledgeSource(t.Context(), unknownPath)
	if err != nil {
		t.Fatal(err)
	}
	opts.Directory = "knowledge/unknown"
	if err = ImportKnowledgeGit(t.Context(), unknown, opts); err == nil || !strings.Contains(err.Error(), "unrecognized-producer") {
		t.Fatalf("unknown origin: %v", err)
	}
	if _, err = os.Stat(filepath.Join(repo, opts.Directory)); !os.IsNotExist(err) {
		t.Fatalf("unknown origin wrote files: %v", err)
	}
}
