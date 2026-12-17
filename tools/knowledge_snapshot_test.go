package tools

import (
	"database/sql"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	projectid "github.com/nitecon/amux/identity/project"
)

func TestKnowledgeSnapshotAuthoredResourceIndexValidation(t *testing.T) {
	for _, tc := range []struct{ name, metadata string }{
		{"empty_kind", "type: ''\ntitle: Example\n"},
		{"empty_title", "type: Service\ntitle: ''\n"},
		{"invalid_status", "type: Service\ntitle: Example\nstatus: unknown\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			ops := CheckoutTools{Git: &checkoutFixtureGit{}}
			writeFixture(t, root, ".agents/knowledge/invalid.md", "---\n"+tc.metadata+"---\n# Example\n")
			if _, err := ops.LoadKnowledgeSnapshot(t.Context(), &localReferenceGateway{}, "local", root, nil); err == nil {
				t.Fatal("invalid resource accepted by current index")
			}
			if binary := os.Getenv("AMUX_REFERENCE_AGENT_TOOLS"); binary != "" {
				binary, err := filepath.Abs(binary)
				if err != nil {
					t.Fatal(err)
				}
				command := exec.Command(binary, "index")
				command.Dir, command.Env = root, referenceAgentToolsEnv(t)
				if output, err := command.CombinedOutput(); err == nil {
					t.Fatalf("pinned index accepted invalid resource: %s", output)
				}
			}
		})
	}
}

func TestKnowledgeSnapshotComposesFreshCheckout(t *testing.T) {
	root, git := newFixtureImportCheckout(t)
	dbpath := knowledgeSourceFixture(t, 2, false)
	db, err := sql.Open("sqlite", dbpath)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`INSERT INTO resources(id,project_id,namespace,external_id,canonical_uri,kind,title,description,origin_kind,origin_id,authority,status,stale_after,current_version_id,metadata_json) VALUES(3,'project','actor','reviewer','actor:reviewer','former','reviewer','obsolete description','repository','old-bundle','repository','draft','2001-01-01',NULL,'{}'); INSERT INTO resource_access(resource_id,tool,access_count,first_access,last_access) VALUES(3,'get',5,1,2)`)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`UPDATE resource_versions SET indexed_at=id; UPDATE resources SET kind='Thing',external_id='observed',title='Observed',origin_kind='local-derived',origin_id='okf-observe',authority='derived' WHERE id=1; UPDATE resources SET kind='Person',external_id='other',title='Other',origin_id='fixture',status='stable' WHERE id=2; UPDATE edges SET relation='observed',confidence='high' WHERE id=41`)
	if err != nil {
		t.Fatal(err)
	}
	checkout, err := projectid.FromParts(root, "")
	if err != nil {
		t.Fatal(err)
	}
	public, err := localGraphNamespace(checkout.Directory)
	if err != nil {
		t.Fatal(err)
	}
	manualURI := "doc://" + public + "/manual.md"
	if _, err := db.Exec(`INSERT INTO edges(id,src_resource_id,dst_ref,relation,confidence,source_resource_id,source_version_id) VALUES(42,1,?,'references','resolved',1,11)`, manualURI); err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	source, err := ReadKnowledgeSource(t.Context(), dbpath)
	if err != nil {
		t.Fatal(err)
	}
	opts := KnowledgeGitImport{SourceNamespace: "legacy", SourceProject: "project", DestinationProject: "local", Checkout: root, Directory: ".hidden/import"}
	if err = importKnowledgeGit(t.Context(), source, opts, git); err != nil {
		t.Fatal(err)
	}
	writeFixture(t, root, ".agents/knowledge/service.md", "---\ntype: Service\ntitle: Authored service\nx-large: 9007199254740993\nverified:\n  human: reviewer\n---\n# Authored service\n")
	writeFixture(t, root, "manual.md", "# Original manual\n[other](other.md) [section](#part) [email](mailto:a@example.test) [web](https://example.test) [strange](httpx:value) [empty]()\n")
	writeFixture(t, root, "other.md", "# Other manual\n")
	writeFixture(t, root, "service.go", "package service\nfunc PublicThing() {}\n")
	writeFixture(t, root, "decoy/manifest.json", `{"source_namespace":1,"source_project":"x","destination_project":"x","source_sha256":"x","excluded":{},"step":1,"total":1,"complete":true}`)
	writeFixture(t, root, "decoy/resources/7/current.json", `{"tables":{"resources":[{"canonical_uri":"not a typed row"}]}}`)
	git.stageFiles(t, root, "decoy/manifest.json", "decoy/resources/7/current.json")
	gateway := &localReferenceGateway{}
	actorFile := filepath.Join(root, ".hidden/import/resources/3/current.json")
	beforeActor, err := os.ReadFile(actorFile)
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := git.checkoutTools().LoadKnowledgeSnapshot(t.Context(), gateway, "local", root, nil)
	if err != nil {
		t.Fatal(err)
	}
	afterActor, err := os.ReadFile(actorFile)
	if err != nil || string(afterActor) != string(beforeActor) {
		t.Fatalf("imported actor file changed: %v", err)
	}
	actor, err := snapshot.Resolve("actor:reviewer")
	if err != nil || actor == nil || actor.Kind != "human" || actor.OriginID != ".agents/knowledge" || actor.HasDocument || len(actor.Metadata) == 0 {
		t.Fatalf("coalesced actor=%+v err=%v", actor, err)
	}
	if card, err := snapshot.Card(t.Context(), actor.URI); err != nil || !strings.Contains(card, "imported accesses: 5") || !strings.Contains(card, "lifecycle: stable") || strings.Contains(card, "2001-01-01") || strings.Contains(card, "obsolete description") {
		t.Fatalf("coalesced actor card=%q err=%v", card, err)
	}
	if _, err := snapshot.Graph(t.Context(), actor.URI, GraphOptions{Depth: 1, Limit: 20}); err != nil {
		t.Fatalf("coalesced actor graph: %v", err)
	}
	for _, query := range []string{"Authored service", "Original manual", "Observed"} {
		item, err := snapshot.Resolve(query)
		if err != nil || item == nil {
			t.Fatalf("resolve %q: %+v %v", query, item, err)
		}
	}
	authored, err := snapshot.Resolve("Authored service")
	if err != nil || authored.Document == nil || authored.Document.Document.Metadata == nil || !strings.Contains(authored.Document.Document.RawFrontmatter, "9007199254740993") {
		t.Fatalf("authored metadata lost: %+v %v", authored, err)
	}
	var synthetic string
	for _, resource := range snapshot.Resources {
		if resource.OriginID == "okf-synth" && resource.Title == "PublicThing" {
			synthetic = resource.URI
			if resource.Document == nil || !strings.Contains(resource.Document.Document.RawFrontmatter, "x-agent-tools:") {
				t.Fatal("synthesized frontmatter missing")
			}
		}
	}
	if synthetic == "" {
		t.Fatal("missing synthesized code resource")
	}
	for _, item := range snapshot.Resources {
		if item.URI == "repo://"+public+"/manual.md" && item.Body != "" {
			t.Fatalf("non-code file version unexpectedly gained a body: %+v", item)
		}
		if item.URI == manualURI && !strings.Contains(item.Body, "[other](other.md)") {
			t.Fatalf("Markdown document lost its fresh body: %+v", item)
		}
		if item.Namespace == "docs" && item.URI == manualURI && (item.Kind != "markdown" || item.Status != "stable" || item.Authority != "repository" || item.OriginKind != "repository" || item.Title != "Original manual") {
			t.Fatalf("Markdown source fields: %+v", item)
		}
		if item.Namespace == "file" && item.ExternalID == "service.go" && (item.Authority != "repository" || item.Body != "package service\nfunc PublicThing() {}\n") {
			t.Fatalf("code file source fields: %+v", item)
		}
		if item.Namespace == "symbol" && item.Title == "PublicThing" && (item.Authority != "derived" || item.Body != "" || item.Kind != "symbol/fn") {
			t.Fatalf("symbol source fields: %+v", item)
		}
	}
	moduleURI := "okf://" + public + "/okf-synth/code/service.go.md"
	moduleGraph, err := snapshot.Graph(t.Context(), moduleURI, GraphOptions{Direction: "out", Depth: 1, Limit: 20})
	if err != nil || !strings.Contains(moduleGraph, "links_to") || strings.Contains(moduleGraph, "contains") {
		t.Fatalf("synthetic body-link graph=%q %v", moduleGraph, err)
	}
	if _, err := snapshot.Resolve("PublicThing"); err == nil {
		t.Fatal("symbol and synthesized concept must be ambiguous")
	}
	observed, err := snapshot.Resolve("okf://project/path")
	if err != nil || observed == nil || !strings.Contains(string(observed.Metadata), "9007199254740993") {
		t.Fatalf("observed=%+v %v", observed, err)
	}
	inactive, err := snapshot.Resolve("urn:opaque")
	if err != nil || inactive == nil || inactive.HasDocument {
		t.Fatalf("inactive lookup=%+v err=%v", inactive, err)
	}
	if card, err := snapshot.Card(t.Context(), inactive.URI); err != nil || !strings.Contains(card, "# Other") {
		t.Fatalf("inactive card=%q err=%v", card, err)
	}
	if _, err := snapshot.Document(inactive.URI); err == nil || !strings.Contains(err.Error(), "no stored document") {
		t.Fatalf("inactive document error=%v", err)
	}
	if _, err := snapshot.Graph(t.Context(), inactive.URI, GraphOptions{Direction: "both", Depth: 1, Limit: 20}); err != nil {
		t.Fatalf("inactive graph: %v", err)
	}
	graph, err := snapshot.Graph(t.Context(), observed.URI, GraphOptions{Direction: "out", Depth: 1, Limit: 10})
	if err != nil || !strings.Contains(graph, "?external:unresolved") {
		t.Fatalf("graph=%q %v", graph, err)
	}
	graph, err = snapshot.Graph(t.Context(), manualURI, GraphOptions{Direction: "out", Depth: 1, Limit: 20})
	for _, want := range []string{"links_to " + manualURI + " -> ?other.md [extracted]", "links_to " + manualURI + " -> ?#part [extracted]", "links_to " + manualURI + " -> ?mailto:a@example.test [extracted]", "cites " + manualURI + " -> https://example.test [resolved]", "cites " + manualURI + " -> ?httpx:value [extracted]"} {
		if err != nil || !strings.Contains(graph, want) {
			t.Fatalf("Markdown graph missing %q: %q %v", want, graph, err)
		}
	}
	graph, err = snapshot.Graph(t.Context(), manualURI, GraphOptions{Direction: "in", Depth: 1, Limit: 10})
	if err != nil || strings.Contains(graph, "references") {
		t.Fatalf("unresolved source reference became an incoming edge: %q %v", graph, err)
	}
	for _, item := range snapshot.Resources {
		if strings.HasPrefix(item.URI, "doc://") && strings.Contains(item.URI, ".hidden/import") {
			t.Fatalf("import body indexed as document: %s", item.URI)
		}
	}
	second := t.TempDir()
	writeFixture(t, second, "manual.md", "# Decoy manual\n")
	decoy, err := (CheckoutTools{Git: &checkoutFixtureGit{}}).LoadKnowledgeSnapshot(t.Context(), gateway, "local", second, nil)
	if err != nil {
		t.Fatal(err)
	}
	if found, err := decoy.Resolve("Observed"); err != nil || found != nil {
		t.Fatalf("foreign resource=%+v %v", found, err)
	}
	writeFixture(t, root, "manual.md", "# Edited manual\n")
	if err = os.Remove(filepath.Join(root, "service.go")); err != nil {
		t.Fatal(err)
	}
	updated, err := git.checkoutTools().LoadKnowledgeSnapshot(t.Context(), gateway, "local", root, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{"Original manual", "PublicThing"} {
		if found, err := updated.Resolve(q); err != nil || found != nil {
			t.Fatalf("stale %q=%+v %v", q, found, err)
		}
	}
	if found, err := updated.Resolve("Edited manual"); err != nil || found == nil {
		t.Fatalf("edited=%+v %v", found, err)
	}
	if _, err := git.checkoutTools().LoadKnowledgeSnapshot(t.Context(), gateway, "local", root, []string{".hidden/import", ".hidden/import"}); err == nil {
		t.Fatal("duplicate import root accepted")
	}
	manifest := filepath.Join(root, ".hidden/import/manifest.json")
	valid, err := os.ReadFile(manifest)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(manifest, []byte(`{"source_namespace":"legacy","source_sha256":"bad","complete":false}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := git.checkoutTools().LoadKnowledgeSnapshot(t.Context(), gateway, "local", root, nil); err == nil {
		t.Fatal("malformed tracked import was silently skipped")
	}
	if err := os.WriteFile(manifest, valid, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(manifest, []byte(`{"invalid":true}`), 0600); err != nil {
		t.Fatal(err)
	}
	git.stageFiles(t, root, ".hidden/import/manifest.json")
	if _, err := git.checkoutTools().LoadKnowledgeSnapshot(t.Context(), gateway, "local", root, nil); err == nil {
		t.Fatal("staged corrupt manifest was silently skipped")
	}
	git.commitStaged()
	if _, err := git.checkoutTools().LoadKnowledgeSnapshot(t.Context(), gateway, "local", root, nil); err == nil {
		t.Fatal("HEAD-corrupt import with typed resources was silently skipped")
	}
	if err := os.WriteFile(manifest, valid, 0600); err != nil {
		t.Fatal(err)
	}
	git.index, err = importFixtureFiles(root)
	if err != nil {
		t.Fatal(err)
	}
	git.commitStaged()
	opts.Directory = ".hidden/second"
	if err := importKnowledgeGit(t.Context(), source, opts, git); err != nil {
		t.Fatal(err)
	}
	if _, err := git.checkoutTools().LoadKnowledgeSnapshot(t.Context(), gateway, "local", root, nil); err == nil || !strings.Contains(err.Error(), "duplicate") {
		t.Fatalf("duplicate URI import: %v", err)
	}
}

func TestKnowledgeSnapshotRecognizesCommittedMarkerAfterStagedCorruption(t *testing.T) {
	root, git := newFixtureImportCheckout(t)
	marker := `{"source_namespace":"s","source_project":"p","destination_project":"local","source_sha256":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","excluded":{},"step":1,"total":1,"complete":true}`
	writeFixture(t, root, "empty/manifest.json", marker)
	git.stageFiles(t, root, "empty/manifest.json")
	git.commitStaged()
	writeFixture(t, root, "empty/manifest.json", `{}`)
	git.stageFiles(t, root, "empty/manifest.json")
	if _, err := git.checkoutTools().LoadKnowledgeSnapshot(t.Context(), &localReferenceGateway{}, "local", root, nil); err == nil || !strings.Contains(err.Error(), "invalid staged manifest") {
		t.Fatalf("known empty import disappeared after staging: %v", err)
	}
}

func TestKnowledgeSnapshotIgnoresForeignGitEnvironment(t *testing.T) {
	requireKnowledgeGitIntegration(t)
	root, other := t.TempDir(), t.TempDir()
	importGitCommand(t, root, "init", "-q")
	importGitCommand(t, other, "init", "-q")
	marker := `{"source_namespace":"s","source_project":"p","destination_project":"%s","source_sha256":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","excluded":{},"step":1,"total":1,"complete":true}`
	writeFixture(t, root, "one/manifest.json", fmt.Sprintf(marker, "one"))
	writeFixture(t, root, "two/manifest.json", fmt.Sprintf(marker, "two"))
	importGitCommand(t, root, "add", "--", "one/manifest.json", "two/manifest.json")
	t.Setenv("GIT_DIR", filepath.Join(other, ".git"))
	t.Setenv("GIT_WORK_TREE", other)
	t.Setenv("GIT_INDEX_FILE", filepath.Join(other, ".git", "index"))
	if _, err := LoadKnowledgeSnapshot(t.Context(), nil, "", root, nil); err == nil || !strings.Contains(err.Error(), "inconsistent destination projects") {
		t.Fatalf("selected checkout's tracked import scopes were not read: %v", err)
	}
}

func TestKnowledgeSnapshotSynthesizedGraphReference(t *testing.T) {
	binary := os.Getenv("AMUX_REFERENCE_AGENT_TOOLS")
	if binary == "" {
		t.Skip("AMUX_REFERENCE_AGENT_TOOLS not set")
	}
	root := graphFixture(t)
	env := referenceAgentToolsEnv(t)
	run := func(args ...string) string {
		t.Helper()
		cmd := exec.Command(binary, args...)
		cmd.Dir, cmd.Env = root, env
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("reference %v: %s: %v", args, out, err)
		}
		return string(out)
	}
	run("index")
	uri := "okf://github.com/example/demo/okf-synth/code/main.go.md"
	want := run("graph", uri, "--direction", "out")
	snapshot, err := LoadKnowledgeSnapshot(t.Context(), &graphTestGateway{}, "demo", root, nil)
	if err != nil {
		t.Fatal(err)
	}
	got, err := snapshot.Graph(t.Context(), uri, GraphOptions{Direction: "out", Depth: 1, Limit: 20})
	if err != nil || got != want {
		t.Fatalf("native=%q %v\nreference=%q", got, err, want)
	}
}

func TestKnowledgeImportMarkerRequiresTopLevelTypes(t *testing.T) {
	valid := `{"source_namespace":"a","source_project":"","destination_project":"p","source_sha256":"abcd","excluded":{},"step":1,"total":1,"complete":true}`
	if !isKnowledgeImportMarker([]byte(valid)) {
		t.Fatal("valid marker was not recognized")
	}
	for _, value := range []string{
		`{"data":` + valid + `}`,
		strings.Replace(valid, `"step":1`, `"step":"1"`, 1),
		strings.Replace(valid, `"source_namespace":"a"`, `"source_namespace":null`, 1),
		strings.Replace(valid, `"excluded":{}`, `"excluded":[]`, 1),
	} {
		if isKnowledgeImportMarker([]byte(value)) {
			t.Fatalf("accepted non-marker %s", value)
		}
	}
}

func TestKnowledgeSnapshotAmbiguityAndImportFailures(t *testing.T) {
	root := t.TempDir()
	ops := CheckoutTools{Git: &checkoutFixtureGit{}}
	writeFixture(t, root, "one.md", "# Shared\n")
	writeFixture(t, root, "two.md", "# Shared\n")
	gateway := &localReferenceGateway{}
	snapshot, err := ops.LoadKnowledgeSnapshot(t.Context(), gateway, "local", root, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = snapshot.Resolve("Shared"); err == nil {
		t.Fatal("ambiguous title accepted")
	}
	writeFixture(t, root, "bad/manifest.json", `{"source_namespace":"source","source_sha256":"abc","complete":false}`)
	if _, err = ops.LoadKnowledgeSnapshot(t.Context(), gateway, "local", root, []string{"bad"}); err == nil {
		t.Fatal("incomplete import accepted")
	}
}
