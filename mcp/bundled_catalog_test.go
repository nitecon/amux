package mcp

import (
	"encoding/json"
	"reflect"
	"testing"

	server "github.com/nitecon/amux/gateway"
)

func TestBundledCatalogHasExactUniqueSourceTools(t *testing.T) {
	if got := len(bundledToolCatalog); got != 12 {
		t.Fatalf("catalog has %d tools, want 12", got)
	}
	wantMemory := map[string]bool{"memory_search": true, "memory_store": true, "memory_get": true, "memory_update": true}
	wantAgentTools := map[string]bool{"code_read": true, "code_symbols": true, "code_symbol": true, "code_search": true, "doc_outline": true, "doc_section": true, "knowledge_get": true, "knowledge_graph": true}
	seen := make(map[string]bool)
	for _, spec := range bundledToolCatalog {
		if seen[spec.Name] {
			t.Fatalf("duplicate tool %q", spec.Name)
		}
		seen[spec.Name] = true
		if spec.Binary == "memory" {
			delete(wantMemory, spec.Name)
		} else if spec.Binary == "agent-tools" {
			delete(wantAgentTools, spec.Name)
		} else {
			t.Errorf("%s has unexpected binary %q", spec.Name, spec.Binary)
		}
		tool := bundledToolDefinition(spec)
		var schema struct {
			Properties map[string]struct {
				Type json.RawMessage `json:"type"`
			} `json:"properties"`
			Required []string `json:"required"`
		}
		if err := json.Unmarshal(tool.InputSchema, &schema); err != nil {
			t.Fatalf("%s schema: %v", spec.Name, err)
		}
		for _, arg := range spec.Args {
			wantType := `"string"`
			if spec.Name == "memory_search" {
				switch arg.Name {
				case "limit", "graph_depth":
					wantType = `["string","integer","null"]`
				case "only", "concept_type", "tag":
					wantType = `["string","null"]`
				case "no_project_boost":
					wantType = `["string","boolean","null"]`
				}
			}
			if spec.Name == "memory_store" && (arg.Name == "agent" || arg.Name == "source_file") {
				wantType = `["string","null"]`
			}
			if spec.Name == "knowledge_graph" {
				switch arg.Name {
				case "depth", "limit":
					wantType = `["string","integer","null"]`
				case "relation", "direction":
					wantType = `["string","null"]`
				}
			}
			if string(schema.Properties[arg.Name].Type) != wantType {
				t.Errorf("%s.%s schema type = %s, want %s", spec.Name, arg.Name, schema.Properties[arg.Name].Type, wantType)
			}
			contains := false
			for _, required := range schema.Required {
				contains = contains || required == arg.Name
			}
			if contains != arg.Required {
				t.Errorf("%s.%s required = %v, want %v", spec.Name, arg.Name, contains, arg.Required)
			}
		}
	}
	if len(wantMemory) != 0 || len(wantAgentTools) != 0 {
		t.Fatalf("catalog omissions: memory=%v agent-tools=%v", wantMemory, wantAgentTools)
	}
}

func TestMemoryRetrievalToolsShareOptionsAndUseDifferentQueries(t *testing.T) {
	for _, test := range []struct {
		name, query string
		args        []bundledArg
	}{
		{name: "memory_search", query: "query", args: bundledToolCatalog[0].Args},
		{name: "memory_context", query: "description", args: memoryExtraSpecs[0].Args},
	} {
		seen := map[string]bool{}
		for _, arg := range test.args {
			seen[arg.Name] = true
		}
		for _, name := range []string{test.query, "limit", "scope", "only", "no_project_boost", "graph_depth", "concept_type", "tag"} {
			if name == "scope" && test.name == "memory_context" {
				if !seen[name] {
					t.Fatalf("%s does not expose scope", test.name)
				}
				continue
			}
			if !seen[name] {
				t.Errorf("%s missing %s", test.name, name)
			}
		}
		if seen["query"] != (test.query == "query") || seen["description"] != (test.query == "description") {
			t.Errorf("%s query field mismatch: %#v", test.name, seen)
		}
		definition := bundledToolDefinition(bundledToolSpec{Name: test.name, Args: test.args})
		var schema struct {
			Properties map[string]struct {
				Type json.RawMessage `json:"type"`
			} `json:"properties"`
		}
		if err := json.Unmarshal(definition.InputSchema, &schema); err != nil {
			t.Fatal(err)
		}
		for name, want := range map[string]string{
			"limit":            `["string","integer","null"]`,
			"only":             `["string","null"]`,
			"no_project_boost": `["string","boolean","null"]`,
			"graph_depth":      `["string","integer","null"]`,
			"concept_type":     `["string","null"]`,
			"tag":              `["string","null"]`,
		} {
			if got := string(schema.Properties[name].Type); got != want {
				t.Errorf("%s.%s type=%s want=%s", test.name, name, got, want)
			}
		}
	}
}

func TestCombinedMCPToolCatalogNamesAreUnique(t *testing.T) {
	tools := server.AgentTaskTools()
	tools = append(tools, submitWorkMCPTool())
	for _, spec := range bundledToolCatalog {
		tools = append(tools, bundledToolDefinition(spec))
	}
	for _, spec := range memoryExtraSpecs {
		tools = append(tools, bundledToolDefinition(spec))
	}
	tools = append(tools, memoryForgetQueryTool)
	tools = append(tools, filesystemTools...)
	tools = append(tools, textTools...)
	tools = append(tools, memoryOKFValidateTool)
	tools = append(tools, projectMessageMCPTools...)
	tools = append(tools, artifactMCPTools...)
	tools = append(tools, designReviewMCPTools...)
	tools = append(tools, specMCPTools...)
	tools = append(tools, remotePatternTools...)
	tools = append(tools, indexedQueryTools...)
	tools = append(tools, knowledgeRefsTool)
	tools = append(tools, memoryProjectsTool)
	tools = append(tools, findFilesTool)
	tools = append(tools, skillSyncTools...)
	tools = append(tools, taskRoutingMCPTools...)
	if len(tools) != 100 {
		t.Fatalf("combined MCP catalog has %d tools, want 100", len(tools))
	}
	seen := make(map[string]struct{}, len(tools))
	for _, tool := range tools {
		if _, exists := seen[tool.Name]; exists {
			t.Errorf("duplicate MCP tool name %q", tool.Name)
		}
		seen[tool.Name] = struct{}{}
	}
}

func TestBundledToolArgvOptionsPrecedeSeparatedLiteralPositionals(t *testing.T) {
	spec := bundledToolSpec{
		Name: "fixture", Binary: "agent-tools", Command: []string{"example", "read"},
		Args: []bundledArg{
			{Name: "file", Required: true},
			{Name: "lines", Flag: "--lines", Kind: bundledOption},
		},
	}
	got, err := bundledToolArgv(spec, json.RawMessage(`{"file":"-odd file.txt","lines":"1:3"}`))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"example", "read", "--lines=1:3", "--", "-odd file.txt"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("argv = %#v, want %#v", got, want)
	}
}

func TestBundledToolArgvMatchesSourceValueAndWordsCoercion(t *testing.T) {
	spec := bundledToolSpec{Name: "fixture", Command: []string{"get"}, Args: []bundledArg{{Name: "ids", Required: true, Kind: bundledWords}}}
	got, err := bundledToolArgv(spec, json.RawMessage(`{"ids":"  alpha\t beta  ","ignored":true}`))
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"get", "--", "alpha", "beta"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("words argv = %#v, want %#v", got, want)
	}
	spec = bundledToolSpec{Name: "fixture", Command: []string{"search"}, Args: []bundledArg{{Name: "query", Required: true}}}
	got, err = bundledToolArgv(spec, json.RawMessage(`{"query":{"b": 2, "a": 1}}`))
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"search", "--", `{"a":1,"b":2}`}; !reflect.DeepEqual(got, want) {
		t.Fatalf("JSON value argv = %#v, want %#v", got, want)
	}
}

func TestBundledToolArgvOmitsNullOrBlankOptionalAndRejectsMissingRequired(t *testing.T) {
	spec := bundledToolSpec{Name: "fixture", Command: []string{"search"}, Args: []bundledArg{{Name: "query", Required: true}, {Name: "limit", Flag: "--limit", Kind: bundledOption}}}
	got, err := bundledToolArgv(spec, json.RawMessage(`{"query":"hello","limit":"  "}`))
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"search", "--", "hello"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("argv = %#v, want %#v", got, want)
	}
	for _, raw := range []string{`{}`, `{"query":null}`, `{"query":"  "}`} {
		if _, err := bundledToolArgv(spec, json.RawMessage(raw)); err == nil {
			t.Errorf("bundledToolArgv(%s) succeeded, want required argument error", raw)
		}
	}
}
