package tools

import (
	"context"
	"database/sql"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"testing"

	_ "modernc.org/sqlite"
)

type resolutionParityEdge struct {
	path, kind, target, confidence, targetPath, stableKey, targetKind string
	startByte                                                         int
}

func TestResolveRelationshipsPinnedHeuristics(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := resolveRelationships(ctx, []relationshipSnapshot{{Path: "file.go"}}); err != context.Canceled {
		t.Fatalf("canceled resolution: %v", err)
	}
	snapshots := []relationshipSnapshot{
		{Path: "app/caller.go", Language: "Go", Symbols: []SymbolRecord{
			{Name: "Start", Kind: "fn", Language: "Go"},
			{Name: "Same", Kind: "fn", Language: "Go"},
		}, Relationships: []relationship{
			{Kind: "calls", SourceSymbol: "Start", Target: "Same", Confidence: "extracted", StartByte: 1},
			{Kind: "calls", SourceSymbol: "Start", Target: "pkg.Target", Confidence: "extracted", StartByte: 2},
			{Kind: "calls", SourceSymbol: "Start", Target: "Twin", Confidence: "extracted", StartByte: 3},
			{Kind: "calls", SourceSymbol: "Start", Target: "missing", Confidence: "extracted", StartByte: 4},
			{Kind: "inherits", SourceSymbol: "Start", Target: "Twin", Confidence: "ambiguous", StartByte: 5},
			{Kind: "calls", SourceSymbol: "Start", Target: "norm", Confidence: "extracted", StartByte: 6},
			{Kind: "inherits", SourceSymbol: "Start", Target: "Target", Confidence: "extracted", StartByte: 7},
		}},
		{Path: "app/pkg.go", Language: "Go", Symbols: []SymbolRecord{{Name: "Target", Kind: "fn", Language: "Go"}}},
		{Path: "else/target.go", Language: "Go", Symbols: []SymbolRecord{{Name: "Target", Kind: "fn", Language: "Go"}}},
		{Path: "a/twin.go", Language: "Go", Symbols: []SymbolRecord{{Name: "Twin", Kind: "type", Language: "Go"}}},
		{Path: "b/twin.go", Language: "Go", Symbols: []SymbolRecord{{Name: "Twin", Kind: "type", Language: "Go"}}},
		{Path: "a/norm.go", Language: "Go", Symbols: []SymbolRecord{{Name: "Norm", Kind: "fn", Language: "Go"}}},
		{Path: "b/norm.go", Language: "Go", Symbols: []SymbolRecord{{Name: "norm", Kind: "fn", Language: "Go"}}},
		{Path: "app/foreign.py", Language: "Python", Symbols: []SymbolRecord{{Name: "norm", Kind: "fn", Language: "Python"}}},
	}
	got, err := resolveRelationships(context.Background(), snapshots)
	if err != nil {
		t.Fatal(err)
	}
	byByte := make(map[int]resolvedRelationship)
	for _, edge := range got {
		byByte[edge.Relationship.StartByte] = edge
	}
	if edge := byByte[1]; edge.Confidence != "resolved" || edge.TargetPath != "app/caller.go" {
		t.Fatalf("same-file name did not win: %+v", edge)
	}
	if edge := byByte[2]; edge.Confidence != "resolved" || edge.TargetPath != "app/pkg.go" || edge.TargetStableKey != "Target:fn" {
		t.Fatalf("qualifier-path score did not select matching file: %+v", edge)
	}
	if edge := byByte[3]; edge.Confidence != "ambiguous" || edge.TargetPath != "" || edge.TargetStableKey != "" {
		t.Fatalf("tied duplicate names must remain unresolved and ambiguous: %+v", edge)
	}
	if edge := byByte[4]; edge.Confidence != "extracted" || edge.TargetPath != "" {
		t.Fatalf("missing name confidence = %+v", edge)
	}
	if edge := byByte[5]; edge.Confidence != "ambiguous" || edge.TargetPath != "" {
		t.Fatalf("unresolved extracted ambiguity was lost: %+v", edge)
	}
	if edge := byByte[6]; edge.Confidence != "resolved" || edge.TargetPath != "b/norm.go" {
		t.Fatalf("exact case did not break a normalized-name tie: %+v", edge)
	}
	if edge := byByte[7]; edge.Confidence != "extracted" || edge.TargetPath != "" {
		t.Fatalf("non-call relationship resolved to a function: %+v", edge)
	}
}

func TestResolveRelationshipImportPathsAndCSharpCorrection(t *testing.T) {
	snapshots := []relationshipSnapshot{
		{Path: "src/importer.go", Language: "Go", Relationships: []relationship{
			{Kind: "imports", Target: `"./pkg"`, Confidence: "extracted", StartByte: 1},
			{Kind: "imports", Target: `"shared/item.go"`, Confidence: "extracted", StartByte: 2},
			{Kind: "imports", Target: `"item"`, Confidence: "extracted", StartByte: 3},
			{Kind: "imports", Target: `"../duplicate"`, Confidence: "extracted", StartByte: 4},
		}},
		{Path: "src/pkg.go", Language: "Go"},
		{Path: "shared/item.go", Language: "Go"},
		{Path: "other/item.go", Language: "Go"},
		{Path: "duplicate.go", Language: "Go"},
		{Path: "other/duplicate.go", Language: "Go"},
		{Path: "src/other.go", Language: "Go"},
		{Path: "cs/Worker.cs", Language: "C#", Relationships: []relationship{
			{Kind: "inherits", Target: "IFoo", Confidence: "ambiguous", StartByte: 10},
			{Kind: "implements", Target: "Base", Confidence: "ambiguous", StartByte: 11},
		}},
		{Path: "cs/IFoo.cs", Language: "C#", Symbols: []SymbolRecord{{Name: "IFoo", Kind: "interface", Language: "C#"}}},
		{Path: "cs/Base.cs", Language: "C#", Symbols: []SymbolRecord{{Name: "Base", Kind: "class", Language: "C#"}}},
	}
	got, err := resolveRelationships(context.Background(), snapshots)
	if err != nil {
		t.Fatal(err)
	}
	byByte := make(map[int]resolvedRelationship)
	for _, edge := range got {
		byByte[edge.Relationship.StartByte] = edge
	}
	for line, expected := range map[int]string{1: "src/pkg.go", 2: "shared/item.go"} {
		if edge := byByte[line]; edge.Confidence != "resolved" || edge.TargetPath != expected || edge.TargetKind != "file" {
			t.Fatalf("import at %d = %+v, want resolved file %s", line, edge, expected)
		}
	}
	if edge := byByte[3]; edge.Confidence != "ambiguous" || edge.TargetPath != "" {
		t.Fatalf("ambiguous import stems = %+v", edge)
	}
	if edge := byByte[4]; edge.Confidence != "ambiguous" || edge.TargetPath != "" {
		t.Fatalf("parent-relative path must remain literal and ambiguous: %+v", edge)
	}
	if edge := byByte[10]; edge.Confidence != "resolved" || edge.Relationship.Kind != "implements" || edge.TargetKind != "interface" {
		t.Fatalf("C# interface relation = %+v", edge)
	}
	if edge := byByte[11]; edge.Confidence != "resolved" || edge.Relationship.Kind != "inherits" || edge.TargetKind != "class" {
		t.Fatalf("C# class relation = %+v", edge)
	}
}

func TestRelationshipResolutionReferenceIndexParity(t *testing.T) {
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
	if output, err := version.Output(); err != nil || strings.TrimSpace(string(output)) != "agent-tools 2.0.0" {
		t.Fatalf("pinned reference version %q: %v", output, err)
	}
	fixtures := resolutionFixtures()
	for name, source := range fixtures {
		writeFixture(t, dir, name, source)
	}
	command := exec.Command(binary, "index")
	command.Dir, command.Env = dir, env
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("reference index: %s: %v", output, err)
	}
	var dbPath string
	err = filepath.WalkDir(state, func(file string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.Name() == "project.db" {
			dbPath = file
		}
		return nil
	})
	if err != nil || dbPath == "" {
		t.Fatalf("find isolated pinned project database: %s: %v", dbPath, err)
	}
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(dbPath)+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	rows, err := db.Query(`SELECT sf.path,e.relation,e.dst_ref,e.confidence,e.start_byte,
COALESCE(df.path,tf.path,''),COALESCE(ts.stable_key,''),
CASE WHEN e.dst_resource_id IS NULL THEN '' WHEN ts.resource_id IS NULL THEN 'file' ELSE ts.symbol_kind END
FROM edges e JOIN files sf ON sf.resource_id=e.source_resource_id
LEFT JOIN files df ON df.resource_id=e.dst_resource_id
LEFT JOIN symbols ts ON ts.resource_id=e.dst_resource_id
LEFT JOIN files tf ON tf.resource_id=ts.file_resource_id
WHERE e.extractor='tree-sitter/1'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var reference []resolutionParityEdge
	for rows.Next() {
		var edge resolutionParityEdge
		if err := rows.Scan(&edge.path, &edge.kind, &edge.target, &edge.confidence, &edge.startByte, &edge.targetPath, &edge.stableKey, &edge.targetKind); err != nil {
			t.Fatal(err)
		}
		reference = append(reference, edge)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	// Native Go type extraction now finds both Twin declarations. The
	// pinned parser omits them, leaving this call extracted rather than
	// ambiguous. Keep every other edge field and relationship comparable.
	for i := range reference {
		edge := &reference[i]
		if edge.path == "app/caller.go" && edge.kind == "calls" && edge.target == "Twin" {
			if edge.confidence != "extracted" {
				t.Fatalf("unexpected pinned Twin confidence: %+v", edge)
			}
			edge.confidence = "ambiguous"
		}
	}
	var snapshots []relationshipSnapshot
	for name := range fixtures {
		parsed, err := parseSyntax(context.Background(), dir, name, true)
		if err != nil {
			t.Fatal(err)
		}
		symbols := append([]SymbolRecord(nil), parsed.symbols...)
		for i := range symbols {
			symbols[i].Language = parsedLanguage(name)
		}
		snapshots = append(snapshots, relationshipSnapshot{Path: name, Language: parsedLanguage(name), Symbols: symbols, Relationships: parsed.relationships})
	}
	actual, err := resolveRelationships(context.Background(), snapshots)
	if err != nil {
		t.Fatal(err)
	}
	actualEdges := make([]resolutionParityEdge, 0, len(actual))
	for _, edge := range actual {
		actualEdges = append(actualEdges, resolutionParityEdge{
			path: edge.SourcePath, kind: edge.Relationship.Kind, target: edge.Relationship.Target,
			confidence: edge.Confidence, targetPath: edge.TargetPath,
			stableKey: edge.TargetStableKey, targetKind: edge.TargetKind, startByte: edge.Relationship.StartByte,
		})
	}
	sort.Slice(reference, func(i, j int) bool { return resolutionEdgeKey(reference[i]) < resolutionEdgeKey(reference[j]) })
	sort.Slice(actualEdges, func(i, j int) bool { return resolutionEdgeKey(actualEdges[i]) < resolutionEdgeKey(actualEdges[j]) })
	if !reflect.DeepEqual(actualEdges, reference) {
		t.Fatalf("native resolution differs from pinned agent-tools v2.0.0\nactual=%+v\nreference=%+v", actualEdges, reference)
	}
}

func resolutionFixtures() map[string]string {
	return map[string]string{
		"app/caller.go": `package app
import "./pkg"
import "shared/item.go"
import "item"
import "../duplicate"
func Start() { Same(); pkg.Target(); Twin() }
func Same() {}
`,
		"app/pkg.go":         "package app\nfunc Target() {}\n",
		"else/target.go":     "package other\nfunc Target() {}\n",
		"a/twin.go":          "package a\ntype Twin struct{}\n",
		"b/twin.go":          "package b\ntype Twin struct{}\n",
		"shared/item.go":     "package shared\ntype Item struct{}\n",
		"other/item.go":      "package other\ntype Item struct{}\n",
		"duplicate.go":       "package root\n",
		"other/duplicate.go": "package other\n",
		"cs/Worker.cs":       "class Worker : IFoo, Base {}\n",
		"cs/IFoo.cs":         "interface IFoo {}\n",
		"cs/Base.cs":         "class Base {}\n",
	}
}

func parsedLanguage(file string) string {
	language, err := symbolLanguages(file)
	if err != nil {
		return ""
	}
	return language.name
}

func resolutionEdgeKey(edge resolutionParityEdge) string {
	return edge.path + "\x00" + edge.kind + "\x00" + strconv.Itoa(edge.startByte) + "\x00" + edge.target
}

func TestNormalizeImportReferenceAndStableSymbolKeys(t *testing.T) {
	for input, want := range map[string]string{
		`"crate::foo::Bar"`: "foo/Bar",
		"./local":           "./local",
		"pkg.sub.module":    "pkg.sub.module",
		"pkg/file.rs":       "pkg/file.rs",
	} {
		if got := normalizeImportReference(input); got != want {
			t.Errorf("normalizeImportReference(%q)=%q want %q", input, got, want)
		}
	}
	if sqliteLower("ÄBC") != "Äbc" {
		t.Fatalf("SQLite-compatible lower conversion = %q", sqliteLower("ÄBC"))
	}
	if got := stableSymbolKeys([]SymbolRecord{{Name: "Same", Kind: "fn"}, {Name: "Same", Kind: "fn"}}); !reflect.DeepEqual(got, []string{"Same:fn", "Same:fn~1"}) {
		t.Fatalf("duplicate stable keys = %v", got)
	}
}
