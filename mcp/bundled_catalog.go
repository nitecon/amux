package mcp

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/nitecon/amux/storage"
)

type bundledArgKind uint8

const (
	bundledPositional bundledArgKind = iota
	bundledWords
	bundledOption
)

type bundledArg struct {
	Name, Description, Flag string
	Required                bool
	Kind                    bundledArgKind
	JSONTypes               []string
}

type bundledToolSpec struct {
	Name, Description, Binary string
	Command                   []string
	Args                      []bundledArg
}

var bundledToolCatalog = []bundledToolSpec{
	{
		Name: "memory_search", Description: "Search stored memories (project and global) by meaning and keywords.", Binary: "memory", Command: []string{"search"},
		Args: append(memoryRetrievalArgs("query", "Search query", 10), bundledArg{Name: "scope", Description: "project (default) or global", Flag: "--scope", Kind: bundledOption}),
	},
	{
		Name: "memory_store", Description: "Store a fresh durable memory for this project, or globally with scope global. The complete structured document is limited to 1 MiB.", Binary: "memory", Command: []string{"store"},
		Args: []bundledArg{{Name: "content", Description: "Memory content", Required: true}, {Name: "memory_type", Description: "user, feedback, project or reference (default user)", Flag: "--memory-type", Kind: bundledOption}, {Name: "tags", Description: "Comma-separated tags", Flag: "--tags", Kind: bundledOption}, {Name: "scope", Description: "project (default) or global", Flag: "--scope", Kind: bundledOption}, {Name: "agent", Description: "Descriptive source agent", Flag: "--agent", Kind: bundledOption, JSONTypes: []string{"string", "null"}}, {Name: "source_file", Description: "Descriptive source file path", Flag: "--source-file", Kind: bundledOption, JSONTypes: []string{"string", "null"}}},
	},
	{
		Name: "memory_get", Description: "Fetch the full content of memories by ID.", Binary: "memory", Command: []string{"get"},
		Args: []bundledArg{{Name: "ids", Description: "Space-separated memory IDs or ID prefixes", Required: true, Kind: bundledWords}, {Name: "scope", Description: "Optional project or global scope", Flag: "--scope", Kind: bundledOption}},
	},
	{
		Name: "memory_update", Description: "Update an existing durable memory by ID after inspecting it; give at least one of content, memory_type or tags, and omitted fields stay unchanged.", Binary: "memory", Command: []string{"update"},
		Args: []bundledArg{{Name: "id", Description: "Existing memory ID or ID prefix", Required: true}, {Name: "content", Description: "Optional replacement memory content", Flag: "--content", Kind: bundledOption}, {Name: "memory_type", Description: "Optional replacement memory type", Flag: "--memory-type", Kind: bundledOption}, {Name: "tags", Description: "Optional replacement comma-separated tags; an empty string clears them", Flag: "--tags", Kind: bundledOption}, {Name: "scope", Description: "Optional project or global scope", Flag: "--scope", Kind: bundledOption}},
	},
	{
		Name: "code_read", Description: "Read a file, optionally limited to a line range.", Binary: "agent-tools", Command: []string{"read"},
		Args: []bundledArg{{Name: "file", Description: "File path", Required: true}, {Name: "lines", Description: "Line or range: N, START:END, START:, :END", Flag: "--lines", Kind: bundledOption}},
	},
	{
		Name: "code_symbols", Description: "List the symbols in a file.", Binary: "agent-tools", Command: []string{"symbols"},
		Args: []bundledArg{{Name: "file", Description: "File path", Required: true}},
	},
	{
		Name: "code_symbol", Description: "Extract a symbol's source by name. In a gateway-bound session, omit file to search the selected checkout; in local MCP, provide file.", Binary: "agent-tools", Command: []string{"symbol"},
		Args: []bundledArg{{Name: "name", Description: "Symbol name", Required: true}, {Name: "file", Description: "Optional file to search directly; required in local MCP without a gateway-bound checkout", Flag: "--file", Kind: bundledOption}},
	},
	{
		Name: "code_search", Description: "Search the project index for symbols, files or knowledge concepts.", Binary: "agent-tools", Command: []string{"search"},
		Args: []bundledArg{{Name: "query", Description: "Search query", Required: true}, {Name: "type", Description: "symbol (default), file, knowledge or all", Flag: "--type", Kind: bundledOption}, {Name: "limit", Description: "Maximum results (default 20)", Flag: "--limit", Kind: bundledOption}},
	},
	{
		Name: "doc_outline", Description: "Show a Markdown file's heading outline.", Binary: "agent-tools", Command: []string{"doc", "outline"},
		Args: []bundledArg{{Name: "file", Description: "Markdown file", Required: true}},
	},
	{
		Name: "doc_section", Description: "Return one section of a Markdown file by heading text.", Binary: "agent-tools", Command: []string{"doc", "section"},
		Args: []bundledArg{{Name: "file", Description: "Markdown file", Required: true}, {Name: "section", Description: "Heading text", Required: true}},
	},
	{
		Name: "knowledge_get", Description: "Show a knowledge-graph concept as a compact card.", Binary: "agent-tools", Command: []string{"get"},
		Args: []bundledArg{{Name: "resource", Description: "Resource URI, title or identifier", Required: true}},
	},
	{
		Name: "knowledge_graph", Description: "Traverse the project knowledge graph from a resource.", Binary: "agent-tools", Command: []string{"graph"},
		Args: []bundledArg{{Name: "resource", Description: "Resource URI, title or symbol", Required: true}, {Name: "relation", Description: "Relationship to follow: calls, imports, inherits, implements, ...", Flag: "--relation", Kind: bundledOption, JSONTypes: []string{"string", "null"}}, {Name: "depth", Description: "Maximum depth (default 1)", Flag: "--depth", Kind: bundledOption, JSONTypes: []string{"string", "integer", "null"}}, {Name: "direction", Description: "in, out or both (default both)", Flag: "--direction", Kind: bundledOption, JSONTypes: []string{"string", "null"}}, {Name: "limit", Description: "Maximum edges (default 20)", Flag: "--limit", Kind: bundledOption, JSONTypes: []string{"string", "integer", "null"}}},
	},
}

func bundledToolDefinition(spec bundledToolSpec) storage.TaskTool {
	properties := make(map[string]any, len(spec.Args))
	required := make([]string, 0, len(spec.Args))
	for _, arg := range spec.Args {
		var types any = "string"
		if len(arg.JSONTypes) > 0 {
			types = arg.JSONTypes
		}
		properties[arg.Name] = map[string]any{"type": types, "description": arg.Description}
		if arg.Required {
			required = append(required, arg.Name)
		}
	}
	schema := struct {
		Type       string         `json:"type"`
		Properties map[string]any `json:"properties"`
		Required   []string       `json:"required"`
	}{Type: "object", Properties: properties, Required: required}
	encoded, _ := json.Marshal(schema)
	return storage.TaskTool{Name: spec.Name, Description: spec.Description, InputSchema: encoded}
}

func bundledToolArgv(spec bundledToolSpec, raw json.RawMessage) ([]string, error) {
	args, err := toolArguments(spec, raw)
	if err != nil {
		return nil, err
	}
	var options, positionals []string
	for _, arg := range spec.Args {
		text, ok := args[arg.Name]
		if !ok {
			continue
		}
		switch arg.Kind {
		case bundledPositional:
			positionals = append(positionals, text)
		case bundledWords:
			positionals = append(positionals, strings.Fields(text)...)
		case bundledOption:
			options = append(options, arg.Flag+"="+text)
		}
	}
	argv := append([]string(nil), spec.Command...)
	argv = append(argv, options...)
	argv = append(argv, "--")
	return append(argv, positionals...), nil
}

// toolArguments keeps argument validation identical as tools move from bundled
// commands into their native owning packages.
func toolArguments(spec bundledToolSpec, raw json.RawMessage) (map[string]string, error) {
	var args map[string]json.RawMessage
	if err := json.Unmarshal(raw, &args); err != nil || args == nil {
		return nil, fmt.Errorf("arguments must be an object")
	}
	values := make(map[string]string, len(spec.Args))
	for _, arg := range spec.Args {
		value, ok := args[arg.Name]
		if !ok || bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			if arg.Required {
				return nil, fmt.Errorf("missing required argument: %s", arg.Name)
			}
			continue
		}
		var text string
		if err := json.Unmarshal(value, &text); err != nil {
			text = bundledJSONValue(value)
		}
		if strings.TrimSpace(text) == "" {
			if arg.Required {
				return nil, fmt.Errorf("missing required argument: %s", arg.Name)
			}
			continue
		}
		values[arg.Name] = text
	}
	return values, nil
}

func bundledJSONValue(raw json.RawMessage) string {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return string(raw)
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return string(raw)
	}
	var encoded bytes.Buffer
	encoder := json.NewEncoder(&encoded)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return string(raw)
	}
	return strings.TrimSuffix(encoded.String(), "\n")
}
