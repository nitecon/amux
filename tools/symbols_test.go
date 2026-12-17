package tools

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

var symbolFixtures = map[string]string{
	"sample.go":  "package demo\r\ntype Widget struct{}\r\nfunc (w Widget) Run() {\r\n println(\"λ\")\r\n}\r\nfunc Run() {}\r\n",
	"sample.cpp": "namespace Demo {\nclass Widget {\n int run() { return 1; }\n};\n}\ntemplate <class T> T twice(T x) { return x; }\n",
	"sample.rs":  "pub struct Widget {}\nimpl Widget {\n pub fn run(&self) {}\n}\nfn run() {}\n",
	"sample.py":  "@decorator\ndef run():\n    pass\nclass Widget:\n    def run(self):\n        pass\n",
	"sample.ts":  "export class Widget {\n run(): void {}\n}\nfunction run(): void {}\ninterface Thing { value: number }\n",
	"sample.tsx": "export function View() { return <div>hi</div>; }\n",
	"sample.js":  "class Widget { run() {} }\nfunction run() {}\n",
	"sample.cs":  "namespace Demo {\n class Widget {\n  public void Run() {}\n  public int Value { get; set; }\n }\n}\n",
}

func TestExtractSymbolPositionsAndEdits(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sample.go")
	if err := os.WriteFile(path, []byte(symbolFixtures["sample.go"]), 0600); err != nil {
		t.Fatal(err)
	}
	records, err := ExtractSymbols(context.Background(), dir, "sample.go")
	if err != nil {
		t.Fatal(err)
	}
	var method *SymbolRecord
	for i := range records {
		if records[i].Kind == "method" && records[i].Name == "Run" {
			method = &records[i]
			break
		}
	}
	if method == nil || method.StartLine != 3 || method.EndLine != 5 || !strings.HasPrefix(symbolFixtures["sample.go"][method.StartByte:method.EndByte], "func (w Widget) Run()") {
		t.Fatalf("method and positions: %+v", records)
	}
	if err := os.WriteFile(path, []byte("package demo\nfunc Changed() {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	records, err = ExtractSymbols(context.Background(), dir, "sample.go")
	if err != nil || len(records) != 1 || records[0].Name != "Changed" {
		t.Fatalf("after edit: %+v %v", records, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := ExtractSymbols(ctx, dir, "sample.go"); err != context.Canceled {
		t.Fatalf("cancel: %v", err)
	}
}

func TestReferenceSymbolParity(t *testing.T) {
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
	version := exec.Command(binary, "--version")
	version.Env = env
	out, err := version.Output()
	if err != nil || strings.TrimSpace(string(out)) != "agent-tools 2.0.0" {
		t.Fatalf("reference version %q: %v", out, err)
	}
	for name, source := range symbolFixtures {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(source), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "invalid.go"), []byte{0xff}, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "sample.txt"), []byte("unsupported"), 0600); err != nil {
		t.Fatal(err)
	}
	compare := func(t *testing.T, args []string, got string, gotErr error) {
		t.Helper()
		cmd := exec.Command(binary, args...)
		cmd.Dir = dir
		cmd.Env = env
		var stdout, stderr bytes.Buffer
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		refErr := cmd.Run()
		want := stdout.String()
		if refErr != nil {
			want += stderr.String()
		}
		if (gotErr != nil) != (refErr != nil) {
			t.Fatalf("error mismatch native=%v reference=%v (%q)", gotErr, refErr, want)
		}
		if gotErr != nil {
			got = gotErr.Error()
		}
		if got != want {
			t.Fatalf("native: %q\nreference: %q", got, want)
		}
	}
	ctx := context.Background()
	for name := range symbolFixtures {
		t.Run("symbols/"+name, func(t *testing.T) {
			got, err := Symbols(ctx, dir, name, "")
			if name == "sample.go" && err == nil {
				// Native Go type extraction intentionally fixes the pinned
				// parser's omission; compare the remaining symbols exactly.
				var found bool
				got, found = strings.CutPrefix(got, "struct     Widget                         sample.go:2-2\n")
				if !found {
					t.Fatalf("missing native Go type: %q", got)
				}
			}
			compare(t, []string{"symbols", name}, got, err)
		})
	}
	for _, tc := range []struct{ file, name string }{{"sample.go", "Run"}, {"sample.py", "run"}, {"sample.ts", "run"}, {"sample.cs", "Run"}, {"sample.rs", "run"}, {"sample.cpp", "run"}, {"sample.go", "missing"}} {
		t.Run(fmt.Sprintf("symbol/%s/%s", tc.file, tc.name), func(t *testing.T) {
			got, err := Symbol(ctx, dir, tc.name, tc.file, "")
			compare(t, []string{"symbol", tc.name, "--file", tc.file}, got, err)
		})
	}
	for _, file := range []string{"invalid.go", "sample.txt", "missing.go"} {
		t.Run("error/"+file, func(t *testing.T) {
			got, err := Symbols(ctx, dir, file, "")
			compare(t, []string{"symbols", file}, got, err)
		})
	}
}

func TestGoTypeDeclarationsAndKindFilter(t *testing.T) {
	dir := t.TempDir()
	source := "package shape\n\ntype Circle struct{ R float64 }\n\ntype Shape interface{ Area() float64 }\n\ntype (\n\tID   int\n\tName = string\n)\n\nfunc (c Circle) Area() float64 { return c.R }\n\nfunc Area() float64 { return 1 }\n"
	if err := os.WriteFile(filepath.Join(dir, "shape.go"), []byte(source), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := Symbols(t.Context(), dir, "shape.go", "")
	if err != nil {
		t.Fatal(err)
	}
	want := "struct     Circle                         shape.go:3-3\n" +
		"interface  Shape                          shape.go:5-5\n" +
		"type       ID                             shape.go:8-8\n" +
		"type       Name                           shape.go:9-9\n" +
		"method     Area                           shape.go:12-12\n" +
		"fn         Area                           shape.go:14-14\n"
	if got != want {
		t.Fatalf("symbols:\n%s\nwant:\n%s", got, want)
	}
	if got, err := Symbols(t.Context(), dir, "shape.go", "fn"); err != nil || got != "fn         Area                           shape.go:14-14\n" {
		t.Fatalf("filtered symbols = %q, %v", got, err)
	}
	if got, err := Symbol(t.Context(), dir, "Area", "shape.go", "fn"); err != nil || !strings.HasPrefix(got, "// fn Area (shape.go:14-14)") {
		t.Fatalf("filtered symbol = %q, %v", got, err)
	}
	if got, err := Symbol(t.Context(), dir, "Circle", "shape.go", ""); err != nil || !strings.Contains(got, "3 | type Circle struct{ R float64 }") {
		t.Fatalf("type symbol = %q, %v", got, err)
	}
	if _, err := Symbol(t.Context(), dir, "Area", "shape.go", "struct"); err == nil {
		t.Fatal("a kind with no matching symbol must not resolve")
	}
}

func TestResolveAmbiguityListsCandidates(t *testing.T) {
	snapshot := &KnowledgeSnapshot{Resources: []KnowledgeResource{
		{URI: "symbol://p/a.go#Area:fn", Title: "Area", Kind: "symbol/fn", Authority: "derived"},
		{URI: "symbol://p/b.go#Area:fn", Title: "Area", Kind: "symbol/fn", Authority: "derived"},
	}}
	_, err := snapshot.Resolve("Area")
	want := `knowledge resource "Area" is ambiguous; candidates: symbol://p/a.go#Area:fn (symbol/fn), symbol://p/b.go#Area:fn (symbol/fn)`
	if err == nil || err.Error() != want {
		t.Fatalf("error = %v, want %s", err, want)
	}
}
