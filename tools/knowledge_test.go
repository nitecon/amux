package tools

import (
	"database/sql"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/nitecon/amux/memory"
)

func TestKnowledgeDocumentAndLinks(t *testing.T) {
	text := "---\ntype: Service\ntitle: Checkout\nstatus: stable\ntags: [one, 2, two]\nx-unknown:\n  kept: true\n---\n# Checkout\n[inside](../other.md#section) [missing](/no.md) [external](https://example.test)\n```\n[ignored](bad.md)\n```\n[escape](../../outside.md)\n"
	doc, err := ParseKnowledgeDocument("services/checkout.md", text)
	if err != nil {
		t.Fatal(err)
	}
	if doc.Kind != "Service" || doc.Title != "Checkout" || doc.Status != "stable" || !reflect.DeepEqual(doc.Tags, []string{"one", "two"}) || len(doc.Links) != 4 {
		t.Fatalf("concept %+v", doc)
	}
	if doc.Document.Metadata == nil || !strings.Contains(doc.Document.RawFrontmatter, "x-unknown") || memory.RenderOKFDocument(doc.Document) != text {
		t.Fatal("frontmatter or body did not survive")
	}
	other, err := ParseKnowledgeDocument("other.md", "---\ntype: Other\n---\n# Other\n")
	if err != nil {
		t.Fatal(err)
	}
	docs := []KnowledgeDocument{doc, other}
	ResolveKnowledgeLinks(docs)
	if docs[0].Links[0].ResolvedID != "other.md" || docs[0].Links[1].ResolvedID != "" || !docs[0].Links[2].External || docs[0].Links[0].Line != 2 {
		t.Fatalf("links %+v", docs[0].Links)
	}
	if len(docs[0].Diagnostics) != 2 || docs[0].Diagnostics[0].Code != "broken-link" || docs[0].Diagnostics[1].Code != "unsafe-link" {
		t.Fatalf("diagnostics %+v", docs[0].Diagnostics)
	}
	if got := docs[0].Diagnostics[1].Message; got != "OKF path escapes bundle: services/../../outside.md" {
		t.Fatalf("unsafe-link diagnostic %q", got)
	}
	ResolveKnowledgeLinks(docs)
	if len(docs[0].Diagnostics) != 2 {
		t.Fatal("repeated resolution duplicated diagnostics")
	}
}

func TestKnowledgeReferenceRejectsPortableUnsafeNames(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX-only filenames")
	}
	binary := os.Getenv("AMUX_REFERENCE_AGENT_TOOLS")
	if binary == "" {
		t.Skip("AMUX_REFERENCE_AGENT_TOOLS not set")
	}
	binary, err := filepath.Abs(binary)
	if err != nil {
		t.Fatal(err)
	}
	env := referenceAgentToolsEnv(t)
	for _, fixture := range []struct {
		name      string
		refAccept bool
	}{{"note:1.md", false}, {`note\name.md`, true}} {
		t.Run(fixture.name, func(t *testing.T) {
			root := t.TempDir()
			if err := os.WriteFile(filepath.Join(root, fixture.name), []byte("---\ntype: Service\n---\nbody\n"), 0600); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(binary, "okf", "validate", root)
			cmd.Env = env
			out, err := cmd.CombinedOutput()
			if (err == nil) != fixture.refAccept {
				t.Fatalf("reference path %q: %q %v", fixture.name, out, err)
			}
			if _, err := ParseKnowledgeDocument(fixture.name, "---\ntype: Service\n---\nbody\n"); err == nil {
				t.Fatalf("native accepted unnormalized %q", fixture.name)
			}
			if fixture.refAccept {
				id := strings.ReplaceAll(fixture.name, `\`, "/")
				if _, err := ParseKnowledgeDocument(id, "---\ntype: Service\n---\nbody\n"); err != nil {
					t.Fatalf("normalized identity %q: %v", id, err)
				}
			}
		})
	}
}

func TestKnowledgeReferenceDistinctTaggedKeys(t *testing.T) {
	binary := os.Getenv("AMUX_REFERENCE_AGENT_TOOLS")
	if binary == "" {
		t.Skip("AMUX_REFERENCE_AGENT_TOOLS not set")
	}
	binary, err := filepath.Abs(binary)
	if err != nil {
		t.Fatal(err)
	}
	text := "---\ntype: Service\n? !foo [one, two]\n: first\n? !bar [one, two]\n: second\n---\nbody\n"
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "fixture.md"), []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(binary, "okf", "validate", root)
	cmd.Env = referenceAgentToolsEnv(t)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("reference rejected distinct tags: %s %v", out, err)
	}
	if _, err := ParseKnowledgeDocument("fixture.md", text); err != nil {
		t.Fatalf("native rejected distinct tags: %v", err)
	}
}

func TestKnowledgeLegacyAndLimits(t *testing.T) {
	doc, err := ParseKnowledgeDocument("legacy.md", "---\ntype: ''\ntimestamp: 2025-01-02T03:04:05Z\n---\n# Legacy\n\n# Citations\n")
	if err != nil || doc.Kind != "" || doc.Title != "Legacy" || doc.Status != "stable" || len(doc.Diagnostics) != 2 {
		t.Fatalf("legacy %+v %v", doc, err)
	}
	for _, id := range []string{"", "../escape.md", "/absolute.md", "C:escape.md", "a\\b.md"} {
		if _, err := ParseKnowledgeDocument(id, "---\ntype: A\n---\nbody"); err == nil {
			t.Errorf("accepted path %q", id)
		}
	}
	for _, text := range []string{"\ufeff---\ntype: A\n---\nbody", "---\ntype: 1\n---\nbody", "---\ntitle: missing\n---\nbody", "---\ntype: A\n---", "---\ntype: A\npad: " + strings.Repeat("x", knowledgeMaxFrontmatterBytes) + "\n---\nbody", "---\ntype: A\n---\n" + strings.Repeat("[a](a) ", knowledgeMaxLinks+1)} {
		if _, err := ParseKnowledgeDocument("x.md", text); err == nil {
			t.Errorf("accepted invalid input of size %d", len(text))
		}
	}
}

func TestKnowledgeReferenceDocumentParity(t *testing.T) {
	binary := os.Getenv("AMUX_REFERENCE_AGENT_TOOLS")
	if binary == "" {
		t.Skip("AMUX_REFERENCE_AGENT_TOOLS not set")
	}
	binary, err := filepath.Abs(binary)
	if err != nil {
		t.Fatal(err)
	}
	env := referenceAgentToolsEnv(t)
	fixtures := []struct {
		name, text string
		valid      bool
	}{
		{"v02", "---\ntype: Service\ntitle: Checkout\nx-unknown: {kept: true}\n---\n# Checkout\n[other](missing.md)\n", true},
		{"v01", "---\ntype: Runbook\ntimestamp: 2025-01-02T03:04:05Z\n---\n# Legacy\n\n# Citations\n", true},
		{"crlf", "---\r\ntype: Service\r\ntitle: Checkout\r\n---\r\n# Checkout\r\n", true},
		{"empty_type", "---\ntype: ''\n---\nbody\n", true},
		{"leading_zero_type", "---\ntype: 01\n---\nbody\n", true},
		{"missing_type", "---\ntitle: Missing\n---\nbody\n", false},
		{"numeric_type", "---\ntype: 123\n---\nbody\n", false},
		{"bad_yaml", "---\ntype: [\n---\nbody\n", false},
		{"duplicate_type", "---\ntype: One\ntype: Two\n---\nbody\n", false},
		{"duplicate_date_key", "---\ntype: Service\n2030-01-01: one\n\"2030-01-01\": two\n---\nbody\n", false},
		{"duplicate_alias_key", "---\ntype: Service\nkey: &k foo\n*k: one\nfoo: two\n---\nbody\n", false},
		{"duplicate_sequence_key", "---\ntype: Service\n? [one, two]\n: first\n? [one, two]\n: second\n---\nbody\n", false},
		{"duplicate_mapping_key", "---\ntype: Service\n? {foo: bar}\n: first\n? {foo: bar}\n: second\n---\nbody\n", false},
		{"duplicate_mapping_key_order", "---\ntype: Service\n? {a: 1, b: 2}\n: first\n? {b: 2, a: 1}\n: second\n---\nbody\n", false},
		{"duplicate_boolean_key", "---\ntype: Service\ntrue: one\nTRUE: two\n---\nbody\n", false},
		{"duplicate_float_key", "---\ntype: Service\n1.0: one\n1.00: two\n---\nbody\n", false},
		{"duplicate_integer_hex_key", "---\ntype: Service\n1: one\n0x1: two\n---\nbody\n", false},
		{"duplicate_integer_plus_key", "---\ntype: Service\n1: one\n+1: two\n---\nbody\n", false},
		{"duplicate_null_key", "---\ntype: Service\nnull: one\n~: two\n---\nbody\n", false},
		{"duplicate_leading_zero_key", "---\ntype: Service\n01: one\n\"01\": two\n---\nbody\n", false},
		{"bom", "\ufeff---\ntype: Service\n---\nbody\n", false},
		{"final_delimiter", "---\ntype: Service\n---", false},
		{"oversized_frontmatter", "---\ntype: Service\npad: " + strings.Repeat("x", knowledgeMaxFrontmatterBytes) + "\n---\nbody\n", false},
		{"oversized_document", "---\ntype: Service\n---\n" + strings.Repeat("x", knowledgeMaxDocumentBytes) + "\n", false},
		{"too_many_links", "---\ntype: Service\n---\n" + strings.Repeat("[x](missing) ", knowledgeMaxLinks+1) + "\n", false},
	}
	for _, fixture := range fixtures {
		t.Run(fixture.name, func(t *testing.T) {
			root := t.TempDir()
			bundle := filepath.Join(root, "bundle")
			if err := os.Mkdir(bundle, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(bundle, "fixture.md"), []byte(fixture.text), 0600); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(binary, "okf", "validate", bundle)
			cmd.Dir = root
			cmd.Env = env
			output, refErr := cmd.CombinedOutput()
			native, nativeErr := ParseKnowledgeDocument("fixture.md", fixture.text)
			if (refErr == nil) != fixture.valid || (nativeErr == nil) != (refErr == nil) {
				t.Fatalf("native=%v reference=%v output=%s", nativeErr, refErr, output)
			}
			if !fixture.valid {
				return
			}
			if fixture.name == "v02" || fixture.name == "v01" {
				documents := []KnowledgeDocument{native}
				ResolveKnowledgeLinks(documents)
				for _, diagnostic := range documents[0].Diagnostics {
					want := diagnostic.Level + " " + diagnostic.Code + " " + diagnostic.Path + ": " + diagnostic.Message
					if !strings.Contains(string(output), want) {
						t.Fatalf("diagnostic %q missing from reference: %s", want, output)
					}
				}
			}
			cmd = exec.Command(binary, "okf", "import", bundle)
			cmd.Dir = root
			cmd.Env = env
			out, importErr := cmd.CombinedOutput()
			if fixture.name == "empty_type" {
				if importErr == nil || !strings.Contains(string(out), "kind must be non-empty") {
					t.Fatalf("empty type import: %s %v", out, importErr)
				}
				return
			}
			if importErr != nil {
				t.Fatalf("import: %s %v", out, importErr)
			}
			cmd = exec.Command(binary, "read", native.Title)
			cmd.Dir = root
			cmd.Env = env
			out, err = cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("virtual read: %s %v", out, err)
			}
			if got := memory.RenderOKFDocument(native.Document); got != string(out) {
				t.Fatalf("virtual document mismatch\nnative=%q\nreference=%q", got, out)
			}
		})
	}
}

func TestLocalKnowledgeUsesTrackedManifestScopeWithoutGateway(t *testing.T) {
	root, git := newFixtureImportCheckout(t)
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
	if err := importKnowledgeGit(t.Context(), source, options, git); err != nil {
		t.Fatal(err)
	}
	snapshot, err := git.checkoutTools().LoadKnowledgeSnapshot(t.Context(), nil, "", root, nil)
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
	if err := importKnowledgeGit(t.Context(), source, options, git); err != nil {
		t.Fatal(err)
	}
	_, err = git.checkoutTools().LoadKnowledgeSnapshot(t.Context(), nil, "", root, nil)
	if err == nil || !strings.Contains(err.Error(), "inconsistent destination projects") {
		t.Fatalf("scope mismatch=%v", err)
	}
}
