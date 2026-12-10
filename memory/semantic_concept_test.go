package memory

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestSemanticConceptSourceDerivedJSON(t *testing.T) {
	concept, err := semanticParseConcept("---\ntype: Decision\ntags: [' one ', one, two]\nx-extra: {value: true}\n---\nbody\n")
	if err != nil {
		t.Fatal(err)
	}
	data, err := semanticJSON(concept.fields)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"attester":null,"body":"body\n","computation":null,"description":null,"executor":null,"extensions":{"x-extra":{"value":true}},"generated":null,"parameters":[],"resource":null,"runtime":null,"sources":[],"stale_after":null,"status":"stable","tags":["one","two"],"title":null,"type":"Decision","usage_window":null,"verified":[],"x-agent-memory":null}`
	if string(data) != want {
		t.Fatalf("got %s\nwant %s", data, want)
	}
	if hash, err := concept.codecHash(); err != nil || len(hash) != 64 {
		t.Fatalf("hash %q %v", hash, err)
	}
}

func TestSemanticConceptPinnedValidation(t *testing.T) {
	binary := os.Getenv("AMUX_REFERENCE_MEMORY")
	if binary == "" {
		t.Skip("AMUX_REFERENCE_MEMORY not set")
	}
	binary, err := filepath.Abs(binary)
	if err != nil {
		t.Fatal(err)
	}
	fixtures := []struct {
		name, front string
		valid       bool
	}{
		{"valid", "type: Project Decision\ntags: [' one ', one, two]\nverified: {by: human:test, at: today}\nx-opaque: {flag: true, count: 2}", true},
		{"empty type", "type: ''", false},
		{"attested missing runtime", "type: Attested Computation", false},
		{"attested runtime", "type: Attested Computation\nruntime: command", true},
		{"verified null", "type: Example\nverified: null", false},
		{"nonstring key", "type: Example\nx-values: {1: one}", false},
		{"tag", "type: Example\nx-value: !foo abc", false},
		{"boolean", "type: Example\nparameters: [{name: hi, type: string, required: yes}]", false},
		{"duplicate sources", "type: Example\nsources: [{id: a, resource: a}, {id: a, resource: b}]", false},
		{"extensions", "type: Example\ngenerated: {by: agent, custom: {nested: true}}\nparameters: [{name: x, type: int, x-more: 1}]", true},
		{"null edges", "type: Example\nx-agent-memory: {edges: null}", true},
		{"null receipt", "type: Example\nexecutor: {resource: x, receipt: null}", true},
		{"null relation", "type: Example\nx-agent-memory: {edges: [{target: x, relation: null}]}", false},
		{"whitespace runtime", "type: Attested Computation\nruntime: '   '", true},
		{"blank executor", "type: Example\nexecutor: {resource: ''}", true},
		{"blank attester", "type: Example\nattester: {resource: ''}", true},
		{"blank parameter", "type: Example\nparameters: [{name: '', type: ''}]", true},
		{"source id whitespace", "type: Example\nsources: [{id: ' a ', resource: x}, {id: a, resource: y}]", true},
		{"flow aliases lexical rule", "type: Example\nx-anchor: &a value\nx-many: [" + strings.Repeat("*a,", 64) + "*a]", true},
		{"quoted alias lexical rule", "type: Example\nx-many: '" + strings.Repeat(" *word", 65) + "'", false},
	}
	for _, fixture := range fixtures {
		t.Run(fixture.name, func(t *testing.T) {
			root := t.TempDir()
			document := "---\n" + fixture.front + "\n---\nbody\n"
			filename := filepath.Join(root, "input.md")
			if err := os.WriteFile(filename, []byte(document), 0600); err != nil {
				t.Fatal(err)
			}
			_, nativeErr := semanticParseConcept(document)
			cmd := exec.Command(binary, "okf", "validate", filename)
			cmd.Dir = root
			env := os.Environ()
			env = append(env, "AGENT_MEMORY_NO_UPDATE=1")
			for _, key := range []string{"HOME", "USERPROFILE", "XDG_CACHE_HOME", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "AGENT_MEMORY_DIR", "AGENT_TOOLS_STATE_DIR"} {
				env = append(env, key+"="+root)
			}
			cmd.Env = env
			output, referenceErr := cmd.CombinedOutput()
			if (referenceErr == nil) != fixture.valid {
				t.Fatalf("unexpected reference validity %s %v", output, referenceErr)
			}
			if (nativeErr == nil) != (referenceErr == nil) {
				t.Fatalf("native %v; reference %s %v", nativeErr, strings.TrimSpace(string(output)), referenceErr)
			}
		})
	}
}
