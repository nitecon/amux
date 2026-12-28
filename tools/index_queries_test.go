package tools

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/nitecon/amux/storage"
)

func TestSymbolKindFilterBeforeLimit(t *testing.T) {
	symbols := []SymbolRecord{{Name: "Needle", Kind: "fn", File: "x.go"}, {Name: "NeedleLong", Kind: "struct", File: "x.go"}}
	raw, _ := json.Marshal(symbols)
	index := &storage.CodeIndex{Files: []storage.CodeIndexFile{{Path: "x.go", Symbols: raw}}}
	kind := "struct"
	found, err := findIndexedSymbols(t.Context(), index, "Needle", "", &kind, 1)
	if err != nil || len(found) != 1 || found[0].Name != "NeedleLong" {
		t.Fatalf("filtered: %+v %v", found, err)
	}
	kind = ""
	found, err = findIndexedSymbols(t.Context(), index, "Needle", "", &kind, 1)
	if err != nil || len(found) != 0 {
		t.Fatalf("empty kind: %+v %v", found, err)
	}
	found, err = findIndexedSymbols(t.Context(), index, "Needle", "", nil, 1)
	if err != nil || len(found) != 1 || found[0].Name != "Needle" {
		t.Fatalf("unfiltered: %+v %v", found, err)
	}
}
func TestFindFilesFreshMetadataAndFilters(t *testing.T) {
	root := t.TempDir()
	for _, f := range []struct {
		name, body string
		seconds    int64
	}{{"alpha.go", "123", 10}, {"beta.GO", "12345", 20}, {"readme", "1", 30}} {
		p := filepath.Join(root, f.name)
		if err := os.WriteFile(p, []byte(f.body), 0600); err != nil {
			t.Fatal(err)
		}
		when := time.Unix(f.seconds, 0)
		if err := os.Chtimes(p, when, when); err != nil {
			t.Fatal(err)
		}
	}
	all, err := FindFiles(context.Background(), root, FindFilesOptions{Limit: 20})
	if err != nil || all != "readme\nbeta.GO\nalpha.go\n" {
		t.Fatalf("all=%q %v", all, err)
	}
	ext := "go"
	min := uint64(3)
	filtered, err := FindFiles(t.Context(), root, FindFilesOptions{Extension: &ext, MinSize: &min, Limit: 1})
	if err != nil || filtered != "alpha.go\n" {
		t.Fatalf("filter=%q %v", filtered, err)
	}
	empty := ""
	filtered, err = FindFiles(t.Context(), root, FindFilesOptions{Extension: &empty, Limit: 20})
	if err != nil || filtered != "readme\n" {
		t.Fatalf("empty extension=%q %v", filtered, err)
	}
	zero, err := FindFiles(t.Context(), root, FindFilesOptions{Limit: 0})
	if err != nil || zero != "No files found" {
		t.Fatalf("zero=%q %v", zero, err)
	}
	huge := uint64(math.MaxUint64)
	if _, err = FindFiles(t.Context(), root, FindFilesOptions{MinSize: &huge, Limit: 20}); err == nil {
		t.Fatal("oversized size accepted")
	}
	if err = os.WriteFile(filepath.Join(root, "new.go"), []byte("abc"), 0600); err != nil {
		t.Fatal(err)
	}
	result, err := FindFiles(t.Context(), root, FindFilesOptions{Extension: &ext, Limit: 20})
	if err != nil || !strings.Contains(result, "new.go\n") {
		t.Fatalf("new=%q %v", result, err)
	}
}

// TestIndexQueriesPinnedMCP is opt-in because it launches the separately
// verified legacy helper. Its complete environment and state are isolated.
func TestIndexQueriesPinnedMCP(t *testing.T) {
	binary := os.Getenv("AMUX_REFERENCE_AGENT_TOOLS_MCP")
	if binary == "" {
		t.Skip("AMUX_REFERENCE_AGENT_TOOLS_MCP not set")
	}
	executable, err := os.ReadFile(binary)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(executable)
	if hex.EncodeToString(sum[:]) != "98f5668a1811bc2404909f1b6393fa110b9546a5d6071058bc3f1214d2416cc1" {
		t.Fatal("reference MCP executable checksum does not match pinned v2.0.0")
	}
	gitHome := t.TempDir()
	t.Setenv("HOME", gitHome)
	t.Setenv("USERPROFILE", gitHome)
	t.Setenv("XDG_CONFIG_HOME", gitHome)
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	checkout := searchFixture(t)
	if err = os.WriteFile(filepath.Join(checkout, "extra.go"), []byte("package fixture\ntype Ranked struct{}\nfunc RankedFunc() {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(checkout, "readme"), []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	for i, name := range []string{"code.go", "notes.txt", "extra.go", "readme"} {
		p := filepath.Join(checkout, name)
		when := time.Unix(int64(100+i*10), 0)
		if err = os.Chtimes(p, when, when); err != nil {
			t.Fatal(err)
		}
	}
	state := t.TempDir()
	for _, name := range []string{"home", "config", "cache", "data", "tmp", "tools-state", "memory-state"} {
		if err = os.Mkdir(filepath.Join(state, name), 0700); err != nil {
			t.Fatal(err)
		}
	}
	env := []string{"PATH=", "HOME=" + filepath.Join(state, "home"), "USERPROFILE=" + filepath.Join(state, "home"), "APPDATA=" + filepath.Join(state, "config"), "LOCALAPPDATA=" + filepath.Join(state, "cache"), "XDG_CONFIG_HOME=" + filepath.Join(state, "config"), "XDG_CACHE_HOME=" + filepath.Join(state, "cache"), "XDG_DATA_HOME=" + filepath.Join(state, "data"), "TMPDIR=" + filepath.Join(state, "tmp"), "TMP=" + filepath.Join(state, "tmp"), "TEMP=" + filepath.Join(state, "tmp"), "AGENT_TOOLS_STATE_DIR=" + filepath.Join(state, "tools-state"), "AGENT_MEMORY_DIR=" + filepath.Join(state, "memory-state"), "GATEWAY_URL=http://127.0.0.1:1", "GATEWAY_API_KEY=private-fixture-key", "GATEWAY_TIMEOUT_MS=500", "DEFAULT_PROJECT_IDENT=private-fixture", "AGENT_MEMORY_GATEWAY_URL=http://127.0.0.1:1", "AGENT_MEMORY_GATEWAY_API_KEY=private-fixture-key", "AGENT_MEMORY_GATEWAY_AUTO_SYNC=0", "AGENT_MEMORY_GATEWAY_OKF=0", "AGENT_TOOLS_NO_UPDATE=1", "AGENT_MEMORY_NO_UPDATE=1", "HF_HUB_OFFLINE=1", "TRANSFORMERS_OFFLINE=1", "HTTP_PROXY=http://127.0.0.1:1", "HTTPS_PROXY=http://127.0.0.1:1", "ALL_PROXY=http://127.0.0.1:1", "NO_PROXY=127.0.0.1,localhost,::1", "http_proxy=http://127.0.0.1:1", "https_proxy=http://127.0.0.1:1", "all_proxy=http://127.0.0.1:1", "no_proxy=127.0.0.1,localhost,::1"}
	if value := os.Getenv("SYSTEMROOT"); value != "" {
		env = append(env, "SYSTEMROOT="+value)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, binary)
	command.Dir = checkout
	command.Env = env
	stderr, err := os.Create(filepath.Join(state, "reference-stderr.txt"))
	if err != nil {
		t.Fatal(err)
	}
	defer stderr.Close()
	command.Stderr = stderr
	session, err := sdk.NewClient(&sdk.Implementation{Name: "private-index-reference", Version: "1"}, nil).Connect(ctx, &sdk.CommandTransport{Command: command}, &sdk.ClientSessionOptions{ProtocolVersion: "2024-11-05"})
	if err != nil {
		t.Fatalf("connect reference: %v (stderr in %s)", err, stderr.Name())
	}
	defer session.Close()
	call := func(t *testing.T, name string, args any) string {
		t.Helper()
		raw, e := json.Marshal(args)
		if e != nil {
			t.Fatal(e)
		}
		result, e := session.CallTool(ctx, &sdk.CallToolParams{Name: name, Arguments: json.RawMessage(raw)})
		if e != nil || result.IsError || len(result.Content) != 1 {
			t.Fatalf("%s result=%+v err=%v (stderr in %s)", name, result, e, stderr.Name())
		}
		block, ok := result.Content[0].(*sdk.TextContent)
		if !ok {
			t.Fatalf("%s content=%T", name, result.Content[0])
		}
		return block.Text
	}
	built := call(t, "build_index", map[string]any{"rebuild": true})
	if !strings.Contains(built, "Files:") || !strings.Contains(built, "Symbols:") {
		t.Fatalf("reference build summary %q", built)
	}
	gateway := &searchIndexGateway{indexes: map[string]storage.CodeIndex{}}
	summary, err := RefreshIndex(ctx, gateway, "project", checkout, nil, true)
	if err != nil || !strings.Contains(summary, "Indexed 4 files") {
		t.Fatalf("native refresh summary=%q err=%v", summary, err)
	}
	str := func(s string) *string { return &s }
	u64 := func(n uint64) *uint64 { return &n }
	for _, tc := range []struct {
		name    string
		args    map[string]any
		options FindFilesOptions
	}{
		{"all", map[string]any{}, FindFilesOptions{Limit: 20}},
		{"pattern", map[string]any{"pattern": ".go", "limit": 1}, FindFilesOptions{Pattern: str(".go"), Limit: 1}},
		{"extension", map[string]any{"extension": "go", "min_size": 1}, FindFilesOptions{Extension: str("go"), MinSize: u64(1), Limit: 20}},
		{"empty extension", map[string]any{"extension": ""}, FindFilesOptions{Extension: str(""), Limit: 20}},
		{"size", map[string]any{"min_size": 1, "max_size": 3}, FindFilesOptions{MinSize: u64(1), MaxSize: u64(3), Limit: 20}},
		{"zero", map[string]any{"limit": 0}, FindFilesOptions{Limit: 0}},
	} {
		t.Run("files/"+tc.name, func(t *testing.T) {
			expected := call(t, "find_files", tc.args)
			got, e := FindFiles(ctx, checkout, tc.options)
			if e != nil || got != expected {
				t.Fatalf("native=%q reference=%q err=%v", got, expected, e)
			}
		})
	}
	for _, tc := range []struct {
		name, query string
		kind        *string
		file        string
		limit       int
		args        map[string]any
	}{
		{"default", "Ranked", nil, "", 20, map[string]any{"query": "Ranked"}},
		{"kind before limit", "Ranked", str("fn"), "", 1, map[string]any{"query": "Ranked", "kind": "fn", "limit": 1}},
		{"empty kind", "Ranked", str(""), "", 20, map[string]any{"query": "Ranked", "kind": ""}},
		{"file pattern", "Find", nil, "code.go", 20, map[string]any{"query": "Find", "file_pattern": "code.go"}},
		{"none", "NotPresent", nil, "", 20, map[string]any{"query": "NotPresent"}},
		{"zero", "Ranked", nil, "", 0, map[string]any{"query": "Ranked", "limit": 0}},
	} {
		t.Run("symbols/"+tc.name, func(t *testing.T) {
			expected := call(t, "search_symbols", tc.args)
			got, e := Search(ctx, gateway, "project", checkout, tc.query, SearchOptions{Kind: tc.kind, File: &tc.file, Limit: tc.limit})
			if e == nil && got == "" {
				got = fmt.Sprintf("No symbols found matching '%s'", tc.query)
			}
			if e != nil || got != expected {
				t.Fatalf("native=%q reference=%q err=%v", got, expected, e)
			}
		})
	}
}
