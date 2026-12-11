package tools

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	projectid "github.com/nitecon/amux/identity/project"
)

func TestKnowledgeCardImportedCapturedSignals(t *testing.T) {
	metadata := json.RawMessage(`{"tables":{"resources":{"columns":["description","stale_after","metadata_json"],"rows":[[{"type":"text","value":"A service"},{"type":"text","value":"2030-01-01"},{"type":"text","value":"{\"x-agent-tools\":{\"path\":\"main.go\",\"start_line\":3,\"end_line\":7}}"}]]},"resource_versions":{"columns":["raw_metadata"],"rows":[[{"type":"null","value":null}]]},"verifications":{"columns":[],"rows":[[],[]]},"tags":{"columns":["tag"],"rows":[[{"type":"text","value":"z"}],[{"type":"text","value":"a"}]]},"resource_access":{"columns":["access_count"],"rows":[[{"type":"integer","value":4}],[{"type":"integer","value":3}]]}}}`)
	snapshot := &KnowledgeSnapshot{Resources: []KnowledgeResource{{URI: "okf://s", Title: "Example", Kind: "Service", Status: "stable", Authority: "repository", OriginKind: "repository", OriginID: "bundle", Metadata: metadata, Body: "# Example\n\nIntro\n\n## Relationships\nremove\n\n## Notes\nKeep\n", HasDocument: true}, {URI: "okf://t", Title: "Target"}}, graph: &codeGraph{resources: map[string]struct{}{"okf://s": {}, "okf://t": {}}, outgoing: map[string][]int{"okf://s": {0, 1}}, incoming: map[string][]int{}, edges: []graphEdge{{source: "okf://s", target: "okf://t", kind: "uses", ordinal: 0}, {source: "okf://s", rawTarget: "unknown", kind: "uses", ordinal: 1}}}}
	got, err := snapshot.Card(context.Background(), "okf://s")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"stale after 2030-01-01", "trust: verified (2)", "accesses: unavailable · imported accesses: 7", "source: main.go:3-7", "tags: a, z", "A service", "Intro", "## Notes\nKeep", "- uses → Target", "1 unresolved references omitted"} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q in %q", want, got)
		}
	}
	if strings.Contains(got, "remove") {
		t.Fatalf("index section leaked: %q", got)
	}
}

func TestKnowledgeCardNullLocationDoesNotInventCoordinates(t *testing.T) {
	for _, raw := range []string{`{"path":null,"start_line":3}`, `{"path":"x.go","start_line":null}`} {
		encoded, err := json.Marshal(raw)
		if err != nil {
			t.Fatal(err)
		}
		item := KnowledgeResource{Metadata: json.RawMessage(`{"tables":{"resources":{"columns":["metadata_json"],"rows":[[{"type":"text","value":` + string(encoded) + `}]]}}}`)}
		detail, err := cardMetadata(&item)
		if err != nil || strings.Contains(detail.sourceLocation, ":") {
			t.Fatalf("null location %s => %q: %v", raw, detail.sourceLocation, err)
		}
	}
}

func TestKnowledgeCardPinnedCurrentSource(t *testing.T) {
	binary := os.Getenv("AMUX_REFERENCE_AGENT_TOOLS")
	if binary == "" {
		t.Skip("AMUX_REFERENCE_AGENT_TOOLS not set")
	}
	binary, err := filepath.Abs(binary)
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	writeFixture(t, root, ".agents/knowledge/a.md", "---\ntype: Service\ntitle: Alpha Service\nstatus: stable\nstale_after: '2030-01-01'\ntags: [zeta, alpha]\nverified:\n  human: reviewer\n  at: '2026-01-01'\n---\n# Alpha Service\n\nIntro.\n\n## Relationships\n[beta](b.md)\n\n## Notes\nKeep this.\n")
	writeFixture(t, root, ".agents/knowledge/b.md", "---\ntype: Service\ntitle: Beta Service\n---\n# Beta Service\n")
	writeFixture(t, root, "service.go", "package service\nfunc Exported() {}\n")
	env := referenceAgentToolsEnv(t)
	run := func(args ...string) string {
		t.Helper()
		cmd := exec.Command(binary, args...)
		cmd.Dir = root
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("reference %v: %q %v", args, out, err)
		}
		return string(out)
	}
	run("index")
	snapshot, err := LoadKnowledgeSnapshot(t.Context(), &localReferenceGateway{}, "local", root, nil)
	if err != nil {
		t.Fatal(err)
	}
	access := regexp.MustCompile(`accesses: [0-9]+`)
	checkout, err := projectid.FromParts(root, "")
	if err != nil {
		t.Fatal(err)
	}
	public, err := localGraphNamespace(checkout.Directory)
	if err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{"Alpha Service", "okf://" + public + "/okf-synth/code/service.go.md"} {
		reference := run("get", query)
		got, err := snapshot.Card(t.Context(), query)
		if err != nil {
			t.Fatal(err)
		}
		want := strings.ReplaceAll(access.ReplaceAllString(reference, "accesses: unavailable"), "; `--json` lists everything", "")
		if got != want {
			t.Fatalf("%s\nnative=%q\nreference=%q", query, got, want)
		}
	}
}

func TestKnowledgeCardPinnedAliasedCheckout(t *testing.T) {
	binary := os.Getenv("AMUX_REFERENCE_AGENT_TOOLS")
	if binary == "" {
		t.Skip("AMUX_REFERENCE_AGENT_TOOLS not set")
	}
	binary, err := filepath.Abs(binary)
	if err != nil {
		t.Fatal(err)
	}
	realRoot := t.TempDir()
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(realRoot, alias); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	writeFixture(t, alias, "service.go", "package service\nfunc Exported() {}\n")
	env := referenceAgentToolsEnv(t)
	run := func(args ...string) (string, error) {
		cmd := exec.Command(binary, args...)
		cmd.Dir, cmd.Env = alias, env
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	if out, err := run("index"); err != nil {
		t.Fatalf("reference index: %s %v", out, err)
	}
	checkout, err := projectid.FromParts(alias, "")
	if err != nil {
		t.Fatal(err)
	}
	public, err := localGraphNamespace(checkout.Directory)
	if err != nil {
		t.Fatal(err)
	}
	uri := "okf://" + public + "/okf-synth/code/service.go.md"
	reference, err := run("get", uri)
	if err != nil {
		t.Fatalf("reference canonical URI: %s %v", reference, err)
	}
	if _, err := run("get", "okf://"+alias+"/okf-synth/code/service.go.md"); err == nil {
		t.Fatal("reference unexpectedly accepted noncanonical alias URI")
	}
	snapshot, err := LoadKnowledgeSnapshot(t.Context(), &localReferenceGateway{}, "local", alias, nil)
	if err != nil {
		t.Fatal(err)
	}
	got, err := snapshot.Card(t.Context(), uri)
	access := regexp.MustCompile(`accesses: [0-9]+`)
	want := strings.ReplaceAll(access.ReplaceAllString(reference, "accesses: unavailable"), "; `--json` lists everything", "")
	if err != nil || got != want {
		t.Fatalf("native=%q %v reference=%q", got, err, want)
	}
}

func TestKnowledgeCardPinnedObservedImport(t *testing.T) {
	binary := os.Getenv("AMUX_REFERENCE_AGENT_TOOLS")
	if binary == "" {
		t.Skip("AMUX_REFERENCE_AGENT_TOOLS not set")
	}
	binary, err := filepath.Abs(binary)
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	state := filepath.Join(t.TempDir(), "state")
	writeFixture(t, root, "seed.md", "# Seed\n")
	env := referenceAgentToolsEnv(t, "AGENT_TOOLS_STATE_DIR="+state)
	run := func(args ...string) string {
		t.Helper()
		cmd := exec.Command(binary, args...)
		cmd.Dir = root
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("reference %v: %q %v", args, out, err)
		}
		return string(out)
	}
	run("index")
	var dbpath string
	if err := filepath.WalkDir(state, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !entry.IsDir() && entry.Name() == "project.db" {
			if dbpath != "" {
				return fmt.Errorf("multiple fixture indexes")
			}
			dbpath = path
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if dbpath == "" {
		t.Fatal("reference project index missing")
	}
	db, err := sql.Open("sqlite", dbpath)
	if err != nil {
		t.Fatal(err)
	}
	var sourceProject string
	if err = db.QueryRow(`SELECT project_id FROM resources LIMIT 1`).Scan(&sourceProject); err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`INSERT INTO resources(project_id,namespace,external_id,canonical_uri,kind,title,description,origin_kind,origin_id,authority,status,stale_after,metadata_json,created_at,updated_at) VALUES(?,'okf','observed','okf://fixture/observed','Observation','Observed fact','Observed explanation','local-derived','okf-observe','derived','draft','2030-01-01','{}',1,1)`, sourceProject)
	if err != nil {
		t.Fatal(err)
	}
	var id int64
	if err = db.QueryRow(`SELECT id FROM resources WHERE canonical_uri='okf://fixture/observed'`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`INSERT INTO resource_versions(resource_id,revision,source_format,body,content_hash,indexed_at) VALUES(?,'1','markdown','# Observed fact

## Notes
Observed body.','hash',1)`, id)
	if err != nil {
		t.Fatal(err)
	}
	var version int64
	if err = db.QueryRow(`SELECT id FROM resource_versions WHERE resource_id=?`, id).Scan(&version); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`UPDATE resources SET current_version_id=? WHERE id=?`, version, id); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`INSERT INTO tags(resource_id,tag) VALUES(?,'observed'); INSERT INTO resource_access(resource_id,tool,access_count,first_access,last_access) VALUES(?,'read',7,1,1); INSERT INTO edges(src_resource_id,dst_ref,relation,confidence,extractor,source_resource_id,source_version_id,content_hash) VALUES(?,'missing:target','uses','extracted','fixture',?,?,'hash')`, id, id, id, id, version); err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	expected := run("get", "okf://fixture/observed")
	source, err := ReadKnowledgeSource(t.Context(), dbpath)
	if err != nil {
		t.Fatal(err)
	}
	_, repo := importGitFixture(t)
	if err = ImportKnowledgeGit(t.Context(), source, KnowledgeGitImport{SourceNamespace: "fixture", SourceProject: sourceProject, DestinationProject: "local", Checkout: repo, Directory: "knowledge/import"}); err != nil {
		t.Fatal(err)
	}
	snapshot, err := LoadKnowledgeSnapshot(t.Context(), &localReferenceGateway{}, "local", repo, nil)
	if err != nil {
		t.Fatal(err)
	}
	got, err := snapshot.Card(t.Context(), "okf://fixture/observed")
	if err != nil {
		t.Fatal(err)
	}
	access := regexp.MustCompile(`accesses: [0-9]+`)
	want := strings.ReplaceAll(access.ReplaceAllString(expected, "accesses: unavailable · imported accesses: 8"), "; `--json` lists everything", "")
	if got != want {
		t.Fatalf("observed import\nnative=%q\nreference=%q", got, want)
	}
}
