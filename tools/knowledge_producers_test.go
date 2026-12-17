package tools

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestVerificationActorRejectsCyclesAndExpansion(t *testing.T) {
	cycle := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
	cycle.Content = []*yaml.Node{{Kind: yaml.AliasNode, Alias: cycle}}
	if _, err := verificationYAML(cycle, 0, make(map[*yaml.Node]bool)); err == nil {
		t.Fatal("cyclic actor accepted")
	}
	var node *yaml.Node = &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: strings.Repeat("x", 128)}
	for range 16 {
		node = &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq", Content: []*yaml.Node{{Kind: yaml.AliasNode, Alias: node}, {Kind: yaml.AliasNode, Alias: node}}}
	}
	if _, err := verificationYAML(node, 0, make(map[*yaml.Node]bool)); err == nil || !strings.Contains(err.Error(), "byte limit") {
		t.Fatalf("expanded actor error=%v", err)
	}
}

func TestKnowledgeCurrentProducersPinned(t *testing.T) {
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
	writeFixture(t, root, ".agents/knowledge/a.md", "---\ntype: Service\ntitle: Alpha\nverified:\n  human: reviewer@example.test\n  automated: 42\n  group: &team [one, two]\n  aliased: *team\n  machine: true\n  nobody: null\n  detail: {name: Ada, level: 2, active: 'on'}\n  nested: {items: [one, two], inner: {number: '42', yes: 'yes', text: \"one\\ntwo\\n\"}}\n  shape: [{foo: bar, vals: [1, 2]}, [red, blue]]\n  special: {number: '0.1', colon: 'a: b', text: \"one\\ntwo\", word: 'null', hex: 0x10, float: 1.20, scientific: 1e100, negzero: -0.0, big: 9007199254740993}\n  floats: [0.00001, 0.000001, 100000.0, 1000000.0, 1e15, 1e16, 1e20, 1e100, -0.0]\n---\n# Alpha\n[site](https://example.invalid/docs)\n")
	writeFixture(t, root, ".agents/knowledge/b.md", "---\ntype: Service\ntitle: Beta\nverified:\n  human: reviewer@example.test\n---\n# Beta\n[site](https://example.invalid/docs)\n")
	writeFixture(t, root, "lib.rs", "//! [source](https://example.invalid/synth)\npub fn public_item() {}\n")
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
	if err = filepath.WalkDir(state, func(path string, entry os.DirEntry, err error) error {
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
	db, err := sql.Open("sqlite", dbpath)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := db.Query(`SELECT canonical_uri,namespace,kind,title,status,authority,origin_kind,origin_id FROM resources WHERE namespace IN ('actor','external') ORDER BY canonical_uri`)
	if err != nil {
		t.Fatal(err)
	}
	var expected []KnowledgeResource
	for rows.Next() {
		var v KnowledgeResource
		if err = rows.Scan(&v.URI, &v.Namespace, &v.Kind, &v.Title, &v.Status, &v.Authority, &v.OriginKind, &v.OriginID); err != nil {
			t.Fatal(err)
		}
		expected = append(expected, v)
	}
	if err = rows.Err(); err != nil {
		t.Fatal(err)
	}
	rows.Close()
	db.Close()
	if len(expected) != 12 {
		t.Fatalf("pinned resources: %+v", expected)
	}
	for _, item := range expected {
		t.Logf("pinned producer URI: %q", item.URI)
	}
	snapshot, err := LoadKnowledgeSnapshot(t.Context(), &localReferenceGateway{}, "local", root, nil)
	if err != nil {
		t.Fatal(err)
	}
	access := regexp.MustCompile(`accesses: [0-9]+`)
	for _, want := range expected {
		got, err := snapshot.Resolve(want.URI)
		if err != nil || got == nil {
			var actors []string
			for _, item := range snapshot.Resources {
				if item.Namespace == "actor" {
					actors = append(actors, item.URI)
				}
			}
			t.Fatalf("missing %q: %+v %v; native actors=%q", want.URI, got, err, actors)
		}
		if got.Namespace != want.Namespace || got.Kind != want.Kind || got.Title != want.Title || got.Status != want.Status || got.Authority != want.Authority || got.OriginKind != want.OriginKind || got.OriginID != want.OriginID {
			t.Fatalf("producer %q native=%+v pinned=%+v", want.URI, got, want)
		}
		read := exec.Command(binary, "read", want.URI)
		read.Dir, read.Env = root, env
		readOutput, readErr := read.CombinedOutput()
		if _, nativeErr := snapshot.Document(want.URI); readErr == nil || !strings.Contains(string(readOutput), "has no stored document") || nativeErr == nil || !strings.Contains(nativeErr.Error(), "has no stored document") {
			t.Fatalf("producer document %q reference=%q err=%v native=%v", want.URI, readOutput, readErr, nativeErr)
		}
		actual, err := snapshot.Card(context.Background(), want.URI)
		if err != nil {
			t.Fatal(err)
		}
		reference := run("get", want.URI)
		reference = access.ReplaceAllString(reference, "accesses: unavailable")
		reference = strings.ReplaceAll(reference, "; `--json` lists everything", "")
		if actual != reference {
			t.Fatalf("producer card %q\nnative=%q\npinned=%q", want.URI, actual, reference)
		}
		actual, err = snapshot.Graph(context.Background(), want.URI, GraphOptions{Direction: "both", Depth: 1, Limit: 20})
		if err != nil {
			t.Fatal(err)
		}
		reference = run("graph", want.URI, "--direction", "both", "--depth", "1", "--limit", "20")
		if actual != reference {
			t.Fatalf("producer graph %q\nnative=%q\npinned=%q", want.URI, actual, reference)
		}
	}
}

func TestPinnedVerificationSpecialYAML(t *testing.T) {
	binary := os.Getenv("AMUX_REFERENCE_AGENT_TOOLS")
	if binary == "" {
		t.Skip("AMUX_REFERENCE_AGENT_TOOLS not set")
	}
	binary, err := filepath.Abs(binary)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, value string }{{"complex", "{? [one, two]: value}"}, {"numeric_key", "{42: value}"}, {"null_key", "{null: value}"}, {"bool_key", "{true: value}"}, {"tagged_scalar", "!Person Alice"}, {"tagged_number", "!Person 42"}, {"tagged_bool", "!Person true"}, {"tagged_sequence", "!Person [a, b]"}, {"tagged_mapping", "!Person {name: Alice}"}, {"nested_tagged", "{first: !Person Alice, second: !Person {name: Ada}, third: !Person [one, two]}"}, {"tagged_kind", "Alice"}} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			state := filepath.Join(t.TempDir(), "state")
			kind := "human"
			if tc.name == "tagged_kind" {
				kind = "!Role human"
			}
			writeFixture(t, root, ".agents/knowledge/a.md", "---\ntype: Service\ntitle: Probe\nverified:\n  "+kind+": "+tc.value+"\n---\n# Probe\n")
			cmd := exec.Command(binary, "index")
			cmd.Dir = root
			cmd.Env = referenceAgentToolsEnv(t, "AGENT_TOOLS_STATE_DIR="+state)
			out, err := cmd.CombinedOutput()
			snapshot, nativeErr := LoadKnowledgeSnapshot(t.Context(), &localReferenceGateway{}, "local", root, nil)
			if tc.name == "complex" || tc.name == "null_key" || tc.name == "tagged_kind" {
				if err == nil || !strings.Contains(string(out), "key must be a string") || nativeErr == nil {
					t.Fatalf("complex-key reference=%q err=%v native=%v", out, err, nativeErr)
				}
				return
			}
			if err != nil || nativeErr != nil {
				t.Fatalf("reference=%q err=%v native=%v", out, err, nativeErr)
			}
			var dbpath string
			_ = filepath.WalkDir(state, func(path string, e os.DirEntry, err error) error {
				if err == nil && !e.IsDir() && e.Name() == "project.db" {
					dbpath = path
				}
				return err
			})
			if dbpath == "" {
				t.Fatal("missing fixture db")
			}
			db, err := sql.Open("sqlite", dbpath)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			rows, err := db.Query(`SELECT canonical_uri FROM resources WHERE namespace='actor'`)
			if err != nil {
				t.Fatal(err)
			}
			defer rows.Close()
			count := 0
			for rows.Next() {
				var uri string
				if err := rows.Scan(&uri); err != nil {
					t.Fatal(err)
				}
				count++
				item, err := snapshot.Resolve(uri)
				if err != nil || item == nil || item.URI != uri {
					t.Fatalf("pinned actor %q native=%+v err=%v", uri, item, err)
				}
			}
			if err := rows.Err(); err != nil || count != 1 {
				t.Fatalf("actor count=%d err=%v", count, err)
			}
		})
	}
}

func TestPinnedExternalProducerOverExistingSymbol(t *testing.T) {
	binary := os.Getenv("AMUX_REFERENCE_AGENT_TOOLS")
	if binary == "" {
		t.Skip("AMUX_REFERENCE_AGENT_TOOLS not set")
	}
	binary, err := filepath.Abs(binary)
	if err != nil {
		t.Fatal(err)
	}
	root := graphFixture(t)
	state := filepath.Join(t.TempDir(), "state")
	uri := "symbol://github.com/example/demo/main.go#Foo:fn"
	writeFixture(t, root, ".agents/knowledge/link.md", "---\ntype: Service\ntitle: Linker\n---\n# Linker\n[foo]("+uri+")\n")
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
	if err = filepath.WalkDir(state, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !entry.IsDir() && entry.Name() == "project.db" {
			if dbpath != "" {
				return fmt.Errorf("multiple indexes")
			}
			dbpath = path
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", dbpath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var want KnowledgeResource
	var current sql.NullInt64
	err = db.QueryRow(`SELECT canonical_uri,namespace,kind,title,status,authority,origin_kind,origin_id,current_version_id FROM resources WHERE canonical_uri=?`, uri).Scan(&want.URI, &want.Namespace, &want.Kind, &want.Title, &want.Status, &want.Authority, &want.OriginKind, &want.OriginID, &current)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("pinned target: namespace=%s kind=%s title=%s origin=%s:%s authority=%s current=%v", want.Namespace, want.Kind, want.Title, want.OriginKind, want.OriginID, want.Authority, current.Valid)
	snapshot, err := LoadKnowledgeSnapshot(t.Context(), &graphTestGateway{}, "demo", root, nil)
	if err != nil {
		t.Fatal(err)
	}
	item, err := snapshot.Resolve(uri)
	if err != nil || item == nil {
		t.Fatalf("resolve %+v %v", item, err)
	}
	if item.Namespace != want.Namespace || item.Kind != want.Kind || item.Title != want.Title || item.Status != want.Status || item.Authority != want.Authority || item.OriginKind != want.OriginKind || item.OriginID != want.OriginID || item.HasDocument != current.Valid {
		t.Fatalf("target native=%+v reference=%+v document=%v", item, want, current.Valid)
	}
	access := regexp.MustCompile(`accesses: [0-9]+`)
	wantCard := access.ReplaceAllString(run("get", uri), "accesses: unavailable")
	wantCard = strings.ReplaceAll(wantCard, "; `--json` lists everything", "")
	got, err := snapshot.Card(t.Context(), uri)
	if err != nil || got != wantCard {
		t.Fatalf("card native=%q reference=%q err=%v", got, wantCard, err)
	}
	wantGraph := run("graph", uri, "--direction", "both", "--depth", "1", "--limit", "20")
	got, err = snapshot.Graph(t.Context(), uri, GraphOptions{Direction: "both", Depth: 1, Limit: 20})
	if err != nil || got != wantGraph {
		t.Fatalf("graph native=%q reference=%q err=%v", got, wantGraph, err)
	}
}

func TestPinnedVerifierAndExternalProducerOrdering(t *testing.T) {
	binary := os.Getenv("AMUX_REFERENCE_AGENT_TOOLS")
	if binary == "" {
		t.Skip("AMUX_REFERENCE_AGENT_TOOLS not set")
	}
	binary, err := filepath.Abs(binary)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, first, second string }{
		{"link_then_verifier", "---\ntype: Service\ntitle: Linker\n---\n# Linker\n[actor](actor:reviewer)\n", "---\ntype: Service\ntitle: Verifier\nverified:\n  human: reviewer\n---\n# Verifier\n"},
		{"verifier_then_link", "---\ntype: Service\ntitle: Verifier\nverified:\n  human: reviewer\n---\n# Verifier\n", "---\ntype: Service\ntitle: Linker\n---\n# Linker\n[actor](actor:reviewer)\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			state := filepath.Join(t.TempDir(), "state")
			writeFixture(t, root, ".agents/knowledge/a.md", tc.first)
			writeFixture(t, root, ".agents/knowledge/b.md", tc.second)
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
			if err := filepath.WalkDir(state, func(path string, e os.DirEntry, err error) error {
				if err != nil {
					return err
				}
				if !e.IsDir() && e.Name() == "project.db" {
					dbpath = path
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			db, err := sql.Open("sqlite", dbpath)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			var namespace, kind, title, origin, authority string
			if err = db.QueryRow(`SELECT namespace,kind,title,origin_kind,authority FROM resources WHERE canonical_uri='actor:reviewer'`).Scan(&namespace, &kind, &title, &origin, &authority); err != nil {
				t.Fatal(err)
			}
			snapshot, err := LoadKnowledgeSnapshot(t.Context(), &localReferenceGateway{}, "local", root, nil)
			if err != nil {
				t.Fatal(err)
			}
			got, err := snapshot.Resolve("actor:reviewer")
			if err != nil || got == nil || got.Namespace != namespace || got.Kind != kind || got.Title != title || got.OriginKind != origin || got.Authority != authority {
				t.Fatalf("native=%+v pinned=%s/%s/%s/%s/%s err=%v", got, namespace, kind, title, origin, authority, err)
			}
			want := run("graph", "actor:reviewer", "--direction", "both", "--depth", "1", "--limit", "20")
			actual, err := snapshot.Graph(t.Context(), "actor:reviewer", GraphOptions{Direction: "both", Depth: 1, Limit: 20})
			if err != nil || actual != want {
				t.Fatalf("graph native=%q pinned=%q err=%v", actual, want, err)
			}
		})
	}
}

func TestExternalProducerRetainsImportedCurrentVersion(t *testing.T) {
	root, git := newFixtureImportCheckout(t)
	path := knowledgeSourceFixture(t, 2, false)
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`UPDATE resource_versions SET indexed_at=id; UPDATE resources SET external_id='observed',title='Original title',kind='Observation',origin_kind='local-derived',origin_id='okf-observe',authority='derived' WHERE id=1; UPDATE resources SET external_id='other',title='Other',kind='Person',origin_id='fixture',status='stable' WHERE id=2; UPDATE edges SET relation='uses',confidence='extracted' WHERE id=41`)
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
	if err = importKnowledgeGit(t.Context(), source, KnowledgeGitImport{SourceNamespace: "fixture", SourceProject: "project", DestinationProject: "local", Checkout: root, Directory: "knowledge/import"}, git); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(root, "knowledge/import/resources/1/current.json")
	before, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	writeFixture(t, root, ".agents/knowledge/link.md", "---\ntype: Service\ntitle: Linker\n---\n# Linker\n[observation](okf://project/path)\n")
	snapshot, err := git.checkoutTools().LoadKnowledgeSnapshot(t.Context(), &localReferenceGateway{}, "local", root, nil)
	if err != nil {
		t.Fatal(err)
	}
	item, err := snapshot.Resolve("okf://project/path")
	if err != nil || item == nil || item.Namespace != "external" || item.Title != "okf://project/path" || !item.HasDocument || item.Body != "body" || len(item.Metadata) == 0 {
		t.Fatalf("coalesced imported target=%+v err=%v", item, err)
	}
	document, err := snapshot.Document(item.URI)
	if err != nil || document != "body" {
		t.Fatalf("retained current document=%q err=%v", document, err)
	}
	graph, err := snapshot.Graph(t.Context(), item.URI, GraphOptions{Depth: 1, Limit: 20})
	if err != nil || !strings.Contains(graph, "uses") || !strings.Contains(graph, "cites") {
		t.Fatalf("retained graph=%q err=%v", graph, err)
	}
	after, err := os.ReadFile(file)
	if err != nil || string(after) != string(before) {
		t.Fatalf("import metadata changed: %v", err)
	}
}
