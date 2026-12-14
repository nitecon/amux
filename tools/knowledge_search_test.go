package tools

import (
	"context"
	"database/sql"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nitecon/amux/storage"
)

func TestKnowledgeSearchFiltersBeforeLimitAndSegments(t *testing.T) {
	s := &KnowledgeSnapshot{Resources: []KnowledgeResource{
		{URI: "okf://a", Namespace: "okf", Kind: "Guide", Title: "Alpha", Authority: "repository", Status: "stable", OriginKind: "repository", Body: "# Alpha\nneedle ordinary\n## Details\nneedle needle\n```\n# not a heading\n```\n"},
		{URI: "okf://b", Namespace: "okf", Kind: "Guide", Title: "Beta", Authority: "repository", Status: "draft", OriginKind: "repository", Body: "# Beta\nneedle needle needle needle\n"},
		{URI: "okf://c", Namespace: "okf", Kind: "Code", Title: "Gamma", Authority: "derived", Status: "stable", OriginKind: "local-derived", Body: "# Gamma\nneedle needle needle needle needle\n"},
	}, graph: &codeGraph{edges: []graphEdge{{source: "okf://a", target: "okf://b", kind: "links_to"}}}}
	for i := range s.Resources {
		s.Resources[i].Document = &KnowledgeDocument{}
		s.Resources[i].HasDocument = true
	}
	s.Resources = append(s.Resources, KnowledgeResource{URI: "okf://inactive", Namespace: "okf", Title: "Inactive", Authority: "repository", Body: "needle", Document: &KnowledgeDocument{}})
	results, err := s.Search(t.Context(), "needle", KnowledgeSearchOptions{Limit: 10})
	if err != nil || len(results) != 3 || results[0].Resource.URI != "okf://a" || results[1].Resource.URI != "okf://b" || results[2].Resource.URI != "okf://c" || results[0].Heading != "Details" || !strings.Contains(results[0].Text, "# not a heading") {
		t.Fatalf("results=%+v %v", results, err)
	}
	code := "Code"
	filtered, err := s.Search(t.Context(), "needle", KnowledgeSearchOptions{Kind: &code, Limit: 1})
	if err != nil || len(filtered) != 1 || filtered[0].Resource.URI != "okf://c" || filtered[0].RankMicros != results[2].RankMicros {
		t.Fatalf("filter changed score or applied after limit: %+v %v", filtered, err)
	}
	relation := "links_to"
	filtered, err = s.Search(t.Context(), "needle", KnowledgeSearchOptions{Relation: &relation, Limit: 10})
	if err != nil || len(filtered) != 2 {
		t.Fatalf("relation=%+v %v", filtered, err)
	}
	empty := ""
	filtered, err = s.Search(t.Context(), "needle", KnowledgeSearchOptions{Path: &empty, Limit: 10})
	if err != nil || len(filtered) != 0 {
		t.Fatalf("empty path filter=%+v %v", filtered, err)
	}
	if _, err = s.Search(t.Context(), `"unclosed`, KnowledgeSearchOptions{Limit: 10}); err == nil {
		t.Fatal("invalid MATCH accepted")
	}
	if got, err := s.Search(t.Context(), "needle", KnowledgeSearchOptions{}); err != nil || len(got) != 0 {
		t.Fatalf("zero limit=%+v %v", got, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err = s.Search(ctx, "needle", KnowledgeSearchOptions{Limit: 1}); err == nil {
		t.Fatal("cancel ignored")
	}
}

type countingKnowledgeGateway struct {
	*localReferenceGateway
	writes int
}

func (g *countingKnowledgeGateway) SaveCodeIndex(ctx context.Context, index storage.CodeIndex) error {
	g.writes++
	return g.localReferenceGateway.SaveCodeIndex(ctx, index)
}

func TestKnowledgeAllSearchIndexesCheckoutOnce(t *testing.T) {
	root := t.TempDir()
	writeFixture(t, root, "main.go", "package fixture\nfunc Needle() {}\n")
	writeFixture(t, root, ".agents/knowledge/guide.md", "---\ntype: Guide\ntitle: Needle guide\n---\n# Needle\nneedle\n")
	gateway := &countingKnowledgeGateway{localReferenceGateway: &localReferenceGateway{}}
	out, err := Search(t.Context(), gateway, "local", root, "needle", SearchOptions{Type: "all", Limit: 20})
	if err != nil || gateway.writes != 1 || !strings.Contains(out, "okf") || !strings.Contains(out, "symbol") {
		t.Fatalf("all=%q writes=%d %v", out, gateway.writes, err)
	}
	empty := ""
	out, err = Search(t.Context(), gateway, "local", root, "needle", SearchOptions{Type: "knowledge", File: &empty, Limit: 20})
	if err != nil || out != "" {
		t.Fatalf("explicit empty path filter=%q %v", out, err)
	}
}

func TestKnowledgeSearchQuotesHyphenatedTerms(t *testing.T) {
	for query, want := range map[string]string{
		"x-agent-memory-producer":       `"x-agent-memory-producer"`,
		"needle x-agent*":               `needle "x-agent"*`,
		`"a-b" (c-d OR e) title:f-g -h`: `"a-b" ("c-d" OR e) title:f-g -h`,
		`"unclosed x-y`:                 `"unclosed x-y`,
		"^x-agent":                      `^"x-agent"`,
		"x-agent! x-":                   "x-agent! x-",
		"^x-agent* a+b-c":               `^"x-agent"* a+"b-c"`,
	} {
		if got := quoteHyphenatedKnowledgeTerms(query); got != want {
			t.Errorf("%q => %q, want %q", query, got, want)
		}
	}
}

func TestKnowledgeSearchKeepsInitialTokenAnchorOnHyphenatedTerm(t *testing.T) {
	s := &KnowledgeSnapshot{Resources: []KnowledgeResource{
		{URI: "okf://first", Namespace: "okf", Title: "First", Authority: "repository", Status: "stable", Body: "x agent"},
		{URI: "okf://later", Namespace: "okf", Title: "Later", Authority: "repository", Status: "stable", Body: "later x agent"},
	}}
	for i := range s.Resources {
		s.Resources[i].Document = &KnowledgeDocument{}
		s.Resources[i].HasDocument = true
	}
	all, err := s.Search(t.Context(), "x-agent", KnowledgeSearchOptions{Limit: 10})
	if err != nil || len(all) != 2 {
		t.Fatalf("unanchored=%+v %v", all, err)
	}
	anchored, err := s.Search(t.Context(), "^x-agent", KnowledgeSearchOptions{Limit: 10})
	if err != nil || len(anchored) != 1 || anchored[0].Resource.URI != "okf://first" {
		t.Fatalf("anchored=%+v %v", anchored, err)
	}
	if got, err := s.Search(t.Context(), "x-agent!", KnowledgeSearchOptions{Limit: 10}); err == nil {
		t.Fatalf("invalid punctuation accepted: %+v", got)
	}
}

func TestKnowledgeAllSearchAcceptsHyphenatedQuery(t *testing.T) {
	root := t.TempDir()
	writeFixture(t, root, "main.go", "package fixture\nfunc Needle() {}\n")
	writeFixture(t, root, ".agents/knowledge/guide.md", "---\ntype: Guide\ntitle: Producer guide\n---\n# Producer\nThe x-agent-memory-producer header.\n")
	gateway := &localReferenceGateway{}
	out, err := Search(t.Context(), gateway, "local", root, "x-agent-memory-producer", SearchOptions{Type: "all", Limit: 40})
	if err != nil || !strings.Contains(out, "Producer") {
		t.Fatalf("all=%q %v", out, err)
	}
	if out, err = Search(t.Context(), gateway, "local", root, "missing-term", SearchOptions{Type: "all", Limit: 40}); err != nil || out != "" {
		t.Fatalf("empty=%q %v", out, err)
	}
}

func TestKnowledgeSearchUsesImportedCurrentSegmentsForAnyNamespace(t *testing.T) {
	_, root := importGitFixture(t)
	path := knowledgeSourceFixture(t, 2, false)
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`UPDATE resource_versions SET indexed_at=id; UPDATE resources SET namespace='actor',external_id='actor',title='Actor',kind='Person',origin_id='fixture' WHERE id=1; UPDATE resources SET kind='Person',external_id='inactive',title='Inactive',origin_id='fixture' WHERE id=2; UPDATE content_segments SET title='Indexed title',heading_path='Special section',text='archiveneedle appears only in retained segment' WHERE id=31; UPDATE edges SET relation='references',confidence='extracted' WHERE id=41`)
	if err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	source, err := ReadKnowledgeSource(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	opts := KnowledgeGitImport{SourceNamespace: "fixture", SourceProject: "project", DestinationProject: "local", Checkout: root, Directory: ".hidden/import"}
	if err = ImportKnowledgeGit(t.Context(), source, opts); err != nil {
		t.Fatal(err)
	}
	snapshot, err := LoadKnowledgeSnapshot(t.Context(), &localReferenceGateway{}, "local", root, nil)
	if err != nil {
		t.Fatal(err)
	}
	actor := "actor"
	got, err := snapshot.Search(t.Context(), "archiveneedle", KnowledgeSearchOptions{Namespace: &actor, Limit: 20})
	if err != nil || len(got) != 1 || got[0].Resource.URI != "okf://project/path" || got[0].Heading != "Special section" || !strings.Contains(got[0].Text, "retained segment") {
		t.Fatalf("source segments=%+v %v", got, err)
	}
	got, err = snapshot.Search(t.Context(), "body", KnowledgeSearchOptions{Namespace: &actor, Limit: 20})
	if err != nil || len(got) != 0 {
		t.Fatalf("invented body segments=%+v %v", got, err)
	}
}

func TestKnowledgeSearchImportedActorReference(t *testing.T) {
	binary := os.Getenv("AMUX_REFERENCE_AGENT_TOOLS")
	if binary == "" {
		t.Skip("AMUX_REFERENCE_AGENT_TOOLS not set")
	}
	binary, err := filepath.Abs(binary)
	if err != nil {
		t.Fatal(err)
	}
	root := graphFixture(t)
	state := t.TempDir()
	env := referenceAgentToolsEnv(t, "AGENT_TOOLS_STATE_DIR="+state)
	run := func(args ...string) string {
		t.Helper()
		cmd := exec.Command(binary, args...)
		cmd.Dir, cmd.Env = root, env
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("reference %v: %s %v", args, out, err)
		}
		return string(out)
	}
	run("index")
	var dbpath string
	if err := filepath.WalkDir(state, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !entry.IsDir() && entry.Name() == "project.db" {
			if dbpath != "" {
				t.Fatal("multiple reference indexes")
			}
			dbpath = path
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if dbpath == "" {
		t.Fatal("reference index not found in isolated state")
	}
	db, err := sql.Open("sqlite", dbpath)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`INSERT INTO resources(id,project_id,namespace,external_id,canonical_uri,kind,title,origin_kind,origin_id,authority,status,created_at,updated_at,metadata_json) VALUES(9000001,'github.com/example/demo','actor','retained-actor','actor:retained','Person','Retained actor','repository','fixture','repository','stable',1,1,'{}'); INSERT INTO resource_versions(id,resource_id,revision,source_format,body,content_hash,indexed_at) VALUES(9000002,9000001,'r1','text','body lacks query','hash',1); UPDATE resources SET current_version_id=9000002 WHERE id=9000001; INSERT INTO content_segments(id,resource_version_id,ordinal,title,heading_path,text,content_hash,metadata_json) VALUES(9000003,9000002,0,'Retained title','Retained section','archiveneedle from legacy segment','segment-hash','{}');`)
	if err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	want := run("search", "archiveneedle", "--type", "knowledge", "--namespace", "actor")
	source, err := ReadKnowledgeSource(t.Context(), dbpath)
	if err != nil {
		t.Fatal(err)
	}
	// Importer requires a clean fixture checkout and uses only fixture-local Git identity.
	importGitCommand(t, root, "config", "user.name", "Fixture")
	importGitCommand(t, root, "config", "user.email", "fixture@example.invalid")
	opts := KnowledgeGitImport{SourceNamespace: "fixture", SourceProject: "github.com/example/demo", DestinationProject: "demo", Checkout: root, Directory: ".hidden/import"}
	if err = ImportKnowledgeGit(t.Context(), source, opts); err != nil {
		t.Fatal(err)
	}
	snapshot, err := LoadKnowledgeSnapshot(t.Context(), &graphTestGateway{}, "demo", root, nil)
	if err != nil {
		t.Fatal(err)
	}
	actor := "actor"
	got, err := snapshot.Search(t.Context(), "archiveneedle", KnowledgeSearchOptions{Namespace: &actor, Limit: 20})
	if err != nil || len(got) != 1 || !strings.Contains(want, got[0].Resource.URI) || !strings.Contains(want, got[0].Heading) || !strings.Contains(got[0].Text, "legacy segment") {
		t.Fatalf("native=%+v %v reference=%q", got, err, want)
	}
}

func TestKnowledgeSearchReference(t *testing.T) {
	binary := os.Getenv("AMUX_REFERENCE_AGENT_TOOLS")
	if binary == "" {
		t.Skip("AMUX_REFERENCE_AGENT_TOOLS not set")
	}
	binary, err := filepath.Abs(binary)
	if err != nil {
		t.Fatal(err)
	}
	root := graphFixture(t)
	writeFixture(t, root, ".agents/knowledge/alpha.md", "---\ntype: Guide\ntitle: Alpha\nstatus: stable\n---\n# Alpha\nneedle plain [beta](beta.md)\n## Deep\nneedle needle\n")
	writeFixture(t, root, ".agents/knowledge/beta.md", "---\ntype: Guide\ntitle: Beta\nstatus: draft\n---\n# Beta\nneedle needle needle\n")
	env := referenceAgentToolsEnv(t)
	run := func(args ...string) string {
		t.Helper()
		cmd := exec.Command(binary, args...)
		cmd.Dir = root
		cmd.Env = env
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("reference %v: %s %v", args, out, err)
		}
		return string(out)
	}
	run("index")
	snapshot, err := LoadKnowledgeSnapshot(context.Background(), &graphTestGateway{}, "demo", root, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{"needle", `needle AND plain`, `"needle plain"`, `needle OR nonexistent`} {
		want := run("search", query, "--type", "knowledge")
		got, err := snapshot.Search(context.Background(), query, KnowledgeSearchOptions{Limit: 20})
		if err != nil {
			t.Fatalf("query %q: %v", query, err)
		}
		// CLI prints one line per ordered match, with URI and selected heading.
		lines := strings.Split(strings.TrimSpace(want), "\n")
		if len(lines) != len(got) {
			t.Fatalf("%q: %q vs %+v", query, want, got)
		}
		for i, item := range got {
			if !strings.Contains(lines[i], item.Resource.URI) || !strings.HasSuffix(lines[i], item.Heading) {
				t.Fatalf("%q line %d: %q vs %+v", query, i, lines[i], item)
			}
		}
	}
	stable, guide, origin, relation, language := "stable", "Guide", "repository", "links_to", "Go"
	for _, tc := range []struct {
		args   []string
		filter KnowledgeSearchOptions
	}{
		{[]string{"--status", stable}, KnowledgeSearchOptions{Status: &stable, Limit: 20}},
		{[]string{"--kind", guide, "--limit", "1"}, KnowledgeSearchOptions{Kind: &guide, Limit: 1}},
		{[]string{"--origin", origin}, KnowledgeSearchOptions{Origin: &origin, Limit: 20}},
		{[]string{"--relation", relation}, KnowledgeSearchOptions{Relation: &relation, Limit: 20}},
		{[]string{"--language", language}, KnowledgeSearchOptions{Language: &language, Limit: 20}},
	} {
		args := append([]string{"search", "needle", "--type", "knowledge"}, tc.args...)
		want := run(args...)
		got, err := snapshot.Search(context.Background(), "needle", tc.filter)
		if err != nil {
			t.Fatalf("%v: %v", tc.args, err)
		}
		lines := []string{}
		if strings.TrimSpace(want) != "" {
			lines = strings.Split(strings.TrimSpace(want), "\n")
		}
		if len(lines) != len(got) {
			t.Fatalf("%v reference=%q native=%+v", tc.args, want, got)
		}
		for i, item := range got {
			if !strings.Contains(lines[i], item.Resource.URI) || !strings.HasSuffix(lines[i], item.Heading) {
				t.Fatalf("%v line=%q item=%+v", tc.args, lines[i], item)
			}
		}
	}
	fileNamespace, filePath, goLanguage := "file", "main.go", "Go"
	for _, tc := range []struct {
		args []string
		opts KnowledgeSearchOptions
	}{
		{[]string{"--namespace", fileNamespace}, KnowledgeSearchOptions{Namespace: &fileNamespace, Limit: 20}},
		{[]string{"--file", filePath}, KnowledgeSearchOptions{Path: &filePath, Limit: 20}},
		{[]string{"--language", goLanguage}, KnowledgeSearchOptions{Language: &goLanguage, Limit: 20}},
	} {
		want := run(append([]string{"search", "Foo", "--type", "knowledge"}, tc.args...)...)
		got, err := snapshot.Search(t.Context(), "Foo", tc.opts)
		if err != nil || want != "" || len(got) != 0 {
			t.Fatalf("code-only filter %v native=%+v %v reference=%q", tc.args, got, err, want)
		}
	}
	for _, tc := range []struct {
		args    []string
		options SearchOptions
	}{
		{[]string{"search", "Foo", "--type", "all"}, SearchOptions{Type: "all", Limit: 20}},
		{[]string{"search", "needle", "--type", "knowledge", "--limit", "1"}, SearchOptions{Type: "knowledge", Limit: 1}},
	} {
		want := run(tc.args...)
		got, err := Search(t.Context(), &graphTestGateway{}, "demo", root, tc.args[1], tc.options)
		if err != nil || got != want {
			t.Fatalf("%v native=%q %v reference=%q", tc.args, got, err, want)
		}
	}
}
