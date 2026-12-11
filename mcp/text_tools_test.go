package mcp

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/nitecon/amux/config"
)

func TestNativeTextMCPUsesBoundCheckoutWithoutHelpers(t *testing.T) {
	one, two := t.TempDir(), t.TempDir()
	home, bundles := t.TempDir(), t.TempDir()
	if err := config.SaveClient(filepath.Join(home, ".amux", "config.yaml"), config.Client{GatewayEndpoint: "http://127.0.0.1:1", APIKeyEnv: "AMUX_CODE_SYMBOL_TEST_KEY"}); err != nil {
		t.Fatal(err)
	}
	for dir, body := range map[string]string{one: "café alpha\r\ncafé second\r\n", two: "café beta\r\ncafé second\r\n"} {
		if err := os.WriteFile(filepath.Join(dir, "file.txt"), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	a, ca := connectCodeSymbolMCP(t, home, bundles, one, false)
	defer a.Close()
	b, cb := connectCodeSymbolMCP(t, home, bundles, two, false)
	defer b.Close()
	listed, err := a.ListTools(ca, nil)
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, tool := range listed.Tools {
		names[tool.Name] = true
	}
	if !names["grep"] || !names["sed"] {
		t.Fatalf("missing native text tools: %+v", names)
	}
	call := func(ctx context.Context, s *sdk.ClientSession, name string, args map[string]any) *sdk.CallToolResult {
		t.Helper()
		data, err := json.Marshal(args)
		if err != nil {
			t.Fatal(err)
		}
		r, err := s.CallTool(ctx, &sdk.CallToolParams{Name: name, Arguments: json.RawMessage(data)})
		if err != nil {
			t.Fatalf("%s call: %v", name, err)
		}
		return r
	}
	args := map[string]any{"pattern": "café", "fixed": true, "paths": []string{"file.txt"}}
	first := call(ca, a, "grep", args)
	second := call(cb, b, "grep", args)
	if first.IsError || second.IsError || !strings.Contains(codeSymbolText(t, first), "alpha") || strings.Contains(codeSymbolText(t, first), "beta") || !strings.Contains(codeSymbolText(t, second), "beta") {
		t.Fatalf("bound grep first=%+v second=%+v", first, second)
	}
	noMatch := call(ca, a, "grep", map[string]any{"pattern": "absent", "paths": []string{"file.txt"}})
	if noMatch.IsError || codeSymbolText(t, noMatch) != "" {
		t.Fatalf("no match error=%v text=%q", noMatch.IsError, codeSymbolText(t, noMatch))
	}
	stdin := call(ca, a, "grep", map[string]any{"pattern": "x", "paths": []string{"-"}})
	if !stdin.IsError || !strings.Contains(codeSymbolText(t, stdin), "stdin is unavailable") {
		t.Fatalf("stdin=%+v", stdin)
	}
	stdinPattern := call(ca, a, "grep", map[string]any{"pattern_stdin": true, "paths": []string{"file.txt"}})
	if !stdinPattern.IsError || !strings.Contains(codeSymbolText(t, stdinPattern), "stdin is unavailable") {
		t.Fatalf("stdin pattern=%+v", stdinPattern)
	}
	locked := filepath.Join(one, "locked.txt")
	if err := os.WriteFile(locked, []byte("café\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := os.ReadFile(locked); err != nil {
		partial := call(ca, a, "grep", map[string]any{"pattern": "café", "fixed": true, "paths": []string{"file.txt", "locked.txt"}})
		if !partial.IsError || !strings.Contains(codeSymbolText(t, partial), "match: file.txt") || !strings.Contains(codeSymbolText(t, partial), "traversal-error locked.txt") {
			t.Fatalf("partial error=%v text=%q", partial.IsError, codeSymbolText(t, partial))
		}
		partialSed := call(ca, a, "sed", map[string]any{"pattern": "café", "replacement": "tea", "fixed": true, "paths": []string{"file.txt", "locked.txt"}})
		if !partialSed.IsError || !strings.Contains(codeSymbolText(t, partialSed), "preview:") || !strings.Contains(codeSymbolText(t, partialSed), "traversal-error locked.txt") {
			t.Fatalf("partial sed error=%v text=%q", partialSed.IsError, codeSymbolText(t, partialSed))
		}
	} else {
		t.Log("partial unreadable-file case unavailable on this host")
	}
	bad := call(ca, a, "sed", map[string]any{"pattern": "(?=café)", "replacement": "x", "write": true, "paths": []string{"file.txt"}})
	if !bad.IsError {
		t.Fatalf("unsupported regex=%+v", bad)
	}
	original := "café alpha\r\ncafé second\r\n"
	if data, err := os.ReadFile(filepath.Join(one, "file.txt")); err != nil || string(data) != original {
		t.Fatalf("invalid regex changed content=%q err=%v", data, err)
	}
	change := map[string]any{"pattern": "café", "replacement": "tea", "fixed": true, "global": true, "paths": []string{"file.txt"}}
	preview := call(ca, a, "sed", change)
	if preview.IsError || !strings.Contains(codeSymbolText(t, preview), "café => tea") {
		t.Fatalf("preview error=%v text=%q", preview.IsError, codeSymbolText(t, preview))
	}
	if data, err := os.ReadFile(filepath.Join(one, "file.txt")); err != nil || string(data) != original {
		t.Fatalf("preview changed content=%q err=%v", data, err)
	}
	change["write"] = true
	write := call(ca, a, "sed", change)
	if write.IsError {
		t.Fatalf("write=%+v", write)
	}
	if data, err := os.ReadFile(filepath.Join(one, "file.txt")); err != nil || string(data) != "tea alpha\r\ntea second\r\n" {
		t.Fatalf("write content=%q err=%v", data, err)
	}
	if data, err := os.ReadFile(filepath.Join(two, "file.txt")); err != nil || string(data) != "café beta\r\ncafé second\r\n" {
		t.Fatalf("other checkout content=%q err=%v", data, err)
	}
	read := call(cb, b, "sed", map[string]any{"lines": "1:1", "paths": []string{"file.txt"}})
	if read.IsError || !strings.Contains(codeSymbolText(t, read), "café beta") {
		t.Fatalf("read lines=%+v", read)
	}
	print := call(cb, b, "sed", map[string]any{"print": "2p", "paths": []string{"file.txt"}})
	if print.IsError || !strings.Contains(codeSymbolText(t, print), "café second") {
		t.Fatalf("print=%+v", print)
	}
	expression := call(cb, b, "sed", map[string]any{"expression": "s/beta/gamma/g", "paths": []string{"file.txt"}})
	if expression.IsError || !strings.Contains(codeSymbolText(t, expression), "gamma") {
		t.Fatalf("expression=%+v", expression)
	}
	if err := os.WriteFile(filepath.Join(two, "pattern.txt"), []byte("beta"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(two, "replacement.txt"), []byte("gamma"), 0600); err != nil {
		t.Fatal(err)
	}
	files := call(cb, b, "sed", map[string]any{"pattern_file": "pattern.txt", "replacement_file": "replacement.txt", "fixed": true, "paths": []string{"file.txt"}})
	if files.IsError || !strings.Contains(codeSymbolText(t, files), "beta => gamma") {
		t.Fatalf("payload files error=%v text=%q", files.IsError, codeSymbolText(t, files))
	}
	conflict := call(cb, b, "sed", map[string]any{"lines": "1", "write": true, "paths": []string{"file.txt"}})
	if !conflict.IsError {
		t.Fatalf("read/write conflict accepted: %+v", conflict)
	}
}
