package tools

import (
	"database/sql"
	"strings"
	"testing"
)

func TestLocalKnowledgeUsesTrackedManifestScopeWithoutGateway(t *testing.T) {
	_, root := importGitFixture(t)
	dbpath := knowledgeSourceFixture(t, 2, false)
	db, err := sql.Open("sqlite", dbpath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE resources SET external_id='id-'||id,title='Title '||id,kind='Service',origin_id='fixture'; UPDATE resource_versions SET indexed_at=id; UPDATE edges SET relation='uses',confidence='high'`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	source, err := ReadKnowledgeSource(t.Context(), dbpath)
	if err != nil {
		t.Fatal(err)
	}
	options := KnowledgeGitImport{SourceNamespace: "local-fixture", SourceProject: "project", DestinationProject: "gateway-one", Checkout: root, Directory: "knowledge/one"}
	if err := ImportKnowledgeGit(t.Context(), source, options); err != nil {
		t.Fatal(err)
	}
	snapshot, err := LoadKnowledgeSnapshot(t.Context(), nil, "", root, nil)
	if err != nil {
		t.Fatal(err)
	}
	resource, err := snapshot.Resolve("okf://project/path")
	if err != nil || resource == nil {
		t.Fatalf("imported resource=%+v err=%v", resource, err)
	}
	options.SourceNamespace = "second-fixture"
	options.DestinationProject = "gateway-two"
	options.Directory = "knowledge/two"
	if err := ImportKnowledgeGit(t.Context(), source, options); err != nil {
		t.Fatal(err)
	}
	_, err = LoadKnowledgeSnapshot(t.Context(), nil, "", root, nil)
	if err == nil || !strings.Contains(err.Error(), "inconsistent destination projects") {
		t.Fatalf("scope mismatch=%v", err)
	}
}
