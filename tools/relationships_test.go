package tools

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	_ "modernc.org/sqlite"
)

var relationshipFixtures = map[string]string{
	"fixture.go":  "package fixture\nimport \"outside/pkg\"\nfunc Café() { outside.Call() }\n",
	"fixture.cpp": "#include <outside.hpp>\nclass Child : ExternalBase { void run() { outside(); } };\n",
	"fixture.rs":  "use crate::outside;\ntrait Child: ExternalTrait {}\nstruct Worker;\nimpl ExternalTrait for Worker { fn run(&self) { outside(); } }\n",
	"fixture.py":  "import outside\nclass Child(ExternalBase):\n    def run(self):\n        outside()\n",
	"fixture.ts":  "import { X } from './outside';\ninterface Child extends ExternalBase {}\nclass Worker implements ExternalTask { run() { outside(); } }\n",
	"fixture.js":  "import { X } from './outside';\nclass Worker extends ExternalBase { run() { outside(); } }\n",
	"fixture.cs":  "using Foo.Bar;\nclass Worker : IExternal, BaseExternal { void Run() { Outside(); } }\n",
}

func TestRelationshipFixtures(t *testing.T) {
	dir := t.TempDir()
	for name, source := range relationshipFixtures {
		writeFixture(t, dir, name, source)
		t.Run(name, func(t *testing.T) {
			parsed, err := parseSyntax(context.Background(), dir, name, true)
			if err != nil {
				t.Fatal(err)
			}
			kinds := map[string]bool{}
			for _, rel := range parsed.relationships {
				kinds[rel.Kind] = true
				if rel.StartLine < 1 || rel.EndLine < rel.StartLine || rel.StartByte < 0 || rel.EndByte > len(source) || rel.StartByte >= rel.EndByte {
					t.Fatalf("bad relationship: %+v", rel)
				}
			}
			if !kinds["calls"] || !kinds["imports"] {
				t.Fatalf("missing calls/imports: %+v", parsed.relationships)
			}
			if name != "fixture.go" && !kinds["inherits"] {
				t.Fatalf("missing inherits: %+v", parsed.relationships)
			}
			if (name == "fixture.rs" || name == "fixture.ts" || name == "fixture.cs") && !kinds["implements"] {
				t.Fatalf("missing implements: %+v", parsed.relationships)
			}
		})
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := parseSyntax(ctx, dir, "fixture.go", true); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel=%v", err)
	}
}

func TestRelationshipStableSourceKeys(t *testing.T) {
	symbols := []SymbolRecord{
		{Name: "run", Kind: "fn", StartLine: 1, EndLine: 2},
		{Name: "run", Kind: "fn", StartLine: 4, EndLine: 6},
		{Name: "inner", Kind: "method", Parent: "run", StartLine: 5, EndLine: 5},
	}
	keys := stableSymbolKeys(symbols)
	if !reflect.DeepEqual(keys, []string{"run:fn", "run:fn~1", "run::inner:method"}) {
		t.Fatalf("keys=%v", keys)
	}
	for _, test := range []struct {
		rel  relationship
		want string
	}{
		{relationship{SourceSymbol: "run", StartLine: 5, EndLine: 5}, "run:fn~1"},
		{relationship{SourceSymbol: "inner", StartLine: 5, EndLine: 5}, "run::inner:method"},
		{relationship{SourceSymbol: "missing", StartLine: 1, EndLine: 1}, ""},
	} {
		if got := relationshipSourceKey(test.rel, symbols, keys); got != test.want {
			t.Fatalf("source key=%q want=%q", got, test.want)
		}
	}
}

func TestRustImplementationSourceIsFileScopedWhenDefinitionDoesNotEncloseSite(t *testing.T) {
	dir := t.TempDir()
	writeFixture(t, dir, "fixture.rs", relationshipFixtures["fixture.rs"])
	parsed, err := parseSyntax(context.Background(), dir, "fixture.rs", true)
	if err != nil {
		t.Fatal(err)
	}
	for _, rel := range parsed.relationships {
		if rel.Kind == "implements" {
			if rel.SourceSymbol != "Worker" || rel.SourceStableKey != "" {
				t.Fatalf("source=%+v", rel)
			}
			return
		}
	}
	t.Fatal("missing Rust implementation relationship")
}

func TestRelationshipReferenceIndexParity(t *testing.T) {
	binary := os.Getenv("AMUX_REFERENCE_AGENT_TOOLS")
	if binary == "" {
		t.Skip("AMUX_REFERENCE_AGENT_TOOLS not set")
	}
	binary, err := filepath.Abs(binary)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	env := referenceAgentToolsEnv(t)
	var state string
	for _, entry := range env {
		if value, ok := strings.CutPrefix(entry, "AGENT_TOOLS_STATE_DIR="); ok {
			state = value
		}
	}
	if state == "" {
		t.Fatal("reference state is not isolated")
	}
	version := exec.Command(binary, "--version")
	version.Env = env
	out, err := version.Output()
	if err != nil || strings.TrimSpace(string(out)) != "agent-tools 2.0.0" {
		t.Fatalf("version %q: %v", out, err)
	}
	for name, source := range relationshipFixtures {
		writeFixture(t, dir, name, source)
	}
	cmd := exec.Command(binary, "index")
	cmd.Dir = dir
	cmd.Env = env
	out, err = cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("reference index: %s %v", out, err)
	}
	var dbPath string
	err = filepath.WalkDir(state, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.Name() == "project.db" {
			dbPath = path
		}
		return nil
	})
	if err != nil || dbPath == "" {
		t.Fatalf("reference index database: %s %v", dbPath, err)
	}
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(dbPath)+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	rows, err := db.Query(`SELECT f.path,e.relation,e.confidence,e.dst_ref,e.start_line,e.end_line,e.start_byte,e.end_byte,e.metadata_json,COALESCE(s.stable_key,'') FROM edges e JOIN files f ON f.resource_id=e.source_resource_id LEFT JOIN symbols s ON s.resource_id=e.src_resource_id WHERE e.extractor='tree-sitter/1'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	reference := map[string][]relationship{}
	for rows.Next() {
		var file, metadata string
		var rel relationship
		if err := rows.Scan(&file, &rel.Kind, &rel.Confidence, &rel.Target, &rel.StartLine, &rel.EndLine, &rel.StartByte, &rel.EndByte, &metadata, &rel.SourceStableKey); err != nil {
			t.Fatal(err)
		}
		var detail struct {
			SourceSymbol *string `json:"source_symbol"`
		}
		if err := json.Unmarshal([]byte(metadata), &detail); err != nil {
			t.Fatal(err)
		}
		if detail.SourceSymbol != nil {
			rel.SourceSymbol = *detail.SourceSymbol
		}
		// Index resolution overwrites extracted confidence. Reconstruct the
		// query's initial confidence so extraction can be compared separately.
		if rel.Confidence == "resolved" {
			rel.Confidence = "extracted"
			if file == "fixture.cs" && (rel.Kind == "inherits" || rel.Kind == "implements") {
				rel.Confidence = "ambiguous"
			}
		}
		reference[file] = append(reference[file], rel)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	sortRelationships := func(items []relationship) {
		sort.Slice(items, func(i, j int) bool {
			a, b := items[i], items[j]
			if a.StartByte != b.StartByte {
				return a.StartByte < b.StartByte
			}
			if a.EndByte != b.EndByte {
				return a.EndByte < b.EndByte
			}
			if a.Kind != b.Kind {
				return a.Kind < b.Kind
			}
			if a.SourceSymbol != b.SourceSymbol {
				return a.SourceSymbol < b.SourceSymbol
			}
			return a.Target < b.Target
		})
	}
	for name := range relationshipFixtures {
		t.Run(name, func(t *testing.T) {
			parsed, err := parseSyntax(context.Background(), dir, name, true)
			if err != nil {
				t.Fatal(err)
			}
			expected := reference[name]
			sortRelationships(expected)
			sortRelationships(parsed.relationships)
			if !reflect.DeepEqual(parsed.relationships, expected) {
				t.Fatalf("native=%+v\nreference=%+v", parsed.relationships, expected)
			}
		})
	}
}
