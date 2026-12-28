package mcp

import (
	"context"
	"encoding/json"

	"os"

	"path/filepath"
	"strings"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestIndexQueriesSDKSelectedCheckout(t *testing.T) {
	main, task, git := checkoutTestWorktrees(t)
	for dir, body := range map[string]string{main: "package demo\ntype Needle struct{}\nfunc NeedleFn() {}\n", task: "package demo\nfunc OtherNeedle() {}\n"} {
		if err := os.WriteFile(filepath.Join(dir, "feature.go"), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(main, "note.txt"), []byte("abc"), 0600); err != nil {
		t.Fatal(err)
	}
	api := checkoutTestGateway(t)
	a, ca := connectCheckoutMCP(t, api, main, git)
	defer a.Close()
	b, cb := connectCheckoutMCP(t, api, task, git)
	defer b.Close()
	local, cl := connectCheckoutMCP(t, nil, main, git)
	defer local.Close()
	listed, err := local.ListTools(cl, nil)
	if err != nil {
		t.Fatal(err)
	}
	findAvailable := false
	indexedAvailable := map[string]bool{}
	for _, tool := range listed.Tools {
		if tool.Name == "find_files" {
			findAvailable = true
		}
		if tool.Name == "build_index" || tool.Name == "search_symbols" {
			indexedAvailable[tool.Name] = true
		}
	}
	if !findAvailable || !indexedAvailable["build_index"] || !indexedAvailable["search_symbols"] {
		t.Fatal("unbound index query tools missing")
	}
	call := func(ctx context.Context, s *sdk.ClientSession, name, raw string) *sdk.CallToolResult {
		t.Helper()
		result, e := s.CallTool(ctx, &sdk.CallToolParams{Name: name, Arguments: json.RawMessage(raw)})
		if e != nil {
			t.Fatalf("%s: %v", name, e)
		}
		return result
	}
	localBuilt := call(cl, local, "build_index", `{}`)
	if localBuilt.IsError || !strings.Contains(codeSymbolText(t, localBuilt), "local checkout") {
		t.Fatalf("local build=%q err=%v", codeSymbolText(t, localBuilt), localBuilt.IsError)
	}
	built := call(ca, a, "build_index", `{"path":null,"rebuild":true}`)
	if built.IsError || !strings.Contains(codeSymbolText(t, built), "files and") {
		t.Fatalf("build error=%v output=%q", built.IsError, codeSymbolText(t, built))
	}
	filtered := call(ca, a, "search_symbols", `{"query":"Needle","kind":"fn","limit":1}`)
	if filtered.IsError || !strings.Contains(codeSymbolText(t, filtered), "NeedleFn") || strings.Contains(codeSymbolText(t, filtered), "struct") {
		t.Fatalf("filter: %s", codeSymbolText(t, filtered))
	}
	empty := call(ca, a, "search_symbols", `{"query":"Needle","kind":""}`)
	if empty.IsError || codeSymbolText(t, empty) != "No symbols found matching 'Needle'" {
		t.Fatalf("empty kind: %+v", empty)
	}
	zero := call(ca, a, "search_symbols", `{"query":"Needle","limit":0}`)
	if zero.IsError || codeSymbolText(t, zero) != "No symbols found matching 'Needle'" {
		t.Fatalf("zero: %+v", zero)
	}
	other := call(cb, b, "search_symbols", `{"query":"Needle","file_pattern":null,"kind":null,"limit":null}`)
	if other.IsError || !strings.Contains(codeSymbolText(t, other), "OtherNeedle") || strings.Contains(codeSymbolText(t, other), "NeedleFn") {
		t.Fatalf("other: %s", codeSymbolText(t, other))
	}
	files := call(cl, local, "find_files", `{"extension":"txt","min_size":3,"max_size":3}`)
	if files.IsError || !strings.Contains(codeSymbolText(t, files), "note.txt") {
		t.Fatalf("files: %s", codeSymbolText(t, files))
	}
	defaultFiles := call(cl, local, "find_files", `{"pattern":null,"extension":null,"min_size":null,"max_size":null,"limit":null}`)
	if defaultFiles.IsError || !strings.Contains(codeSymbolText(t, defaultFiles), "note.txt") {
		t.Fatalf("default files: %+v", defaultFiles)
	}
	none := call(cl, local, "find_files", `{"limit":0}`)
	if none.IsError || codeSymbolText(t, none) != "No files found" {
		t.Fatalf("zero files: %+v", none)
	}
	if err := os.WriteFile(filepath.Join(task, "feature.go"), []byte("package demo\nfunc ChangedNeedle() {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	edited := call(cb, b, "search_symbols", `{"query":"Needle"}`)
	if edited.IsError || !strings.Contains(codeSymbolText(t, edited), "ChangedNeedle") || strings.Contains(codeSymbolText(t, edited), "OtherNeedle") {
		t.Fatalf("edited: %s", codeSymbolText(t, edited))
	}
	for _, tc := range []struct{ name, args string }{{"find_files", `{"min_size":18446744073709551615}`}, {"search_symbols", `{"query":"x","limit":18446744073709551615}`}, {"build_index", `{"path":"missing"}`}} {
		r, e := a.CallTool(ca, &sdk.CallToolParams{Name: tc.name, Arguments: json.RawMessage(tc.args)})
		if e == nil && !r.IsError {
			t.Fatalf("%s accepted %s", tc.name, tc.args)
		}
	}
}
