package memory

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const normalizedReferenceInput = `---
type: Decision
title: "Unicode λ"
description: "a: b"
tags: [two, one, two]
status: draft
z-custom: "quoted: \"value\""
---
Raw body  

Second paragraph.
`

const normalizedReferenceOutput = `---
type: Decision
title: Unicode λ
description: 'a: b'
tags:
- two
- one
status: draft
x-agent-memory:
  id: 2aaaaaaa-0000-4000-8000-000000000001
  revision: 1
  memory_type: user
  project: amux
  scope: project
z-custom: 'quoted: "value"'
---
Raw body  

Second paragraph.
`

func TestRenderNormalizedOKFDocumentPinnedFixture(t *testing.T) {
	context := OKFRenderContext{
		ID: "2aaaaaaa-0000-4000-8000-000000000001", Revision: 1,
		MemoryType: "user", Scope: "project", ProjectIdent: "amux",
	}
	got, err := RenderNormalizedOKFDocument(normalizedReferenceInput, context)
	if err != nil {
		t.Fatal(err)
	}
	if got != normalizedReferenceOutput {
		t.Fatalf("normalized output mismatch\ngot:\n%s\nwant:\n%s", got, normalizedReferenceOutput)
	}
	if _, err := semanticParseConcept(got); err != nil {
		t.Fatalf("normalized document does not parse: %v", err)
	}
}

func TestRenderNormalizedOKFDocumentPreservesAgentExtensionsAndChangedBody(t *testing.T) {
	document := "---\ntype: Example\nx-agent-memory:\n  memory_type: old\n  edges:\n  - target: memory://global/other\n    relation: derived_from\n  x-source: keep\nx-custom: {z: 2, a: true}\n---\nbody one\n"
	context := OKFRenderContext{
		ID: "2aaaaaaa-0000-4000-8000-000000000001", Revision: 9,
		MemoryType: "reference", Scope: "global",
	}
	got, err := RenderNormalizedOKFDocument(document, context)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"  id: 2aaaaaaa-0000-4000-8000-000000000001\n",
		"  revision: 9\n",
		"  memory_type: reference\n",
		"  project: __global__\n",
		"  scope: global\n",
		"  x-source: keep\n",
		"  - target: memory://global/other\n",
		"x-custom:\n  z: 2\n  a: true\n",
		"---\nbody one\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("normalized output missing %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "project: old") || strings.Contains(got, "memory_type: old") {
		t.Fatalf("identity fields were not replaced: %s", got)
	}
	changed, err := RenderNormalizedOKFDocument(strings.Replace(document, "body one", "body two", 1), context)
	if err != nil || !strings.HasSuffix(changed, "---\nbody two\n") {
		t.Fatalf("changed body output=%q err=%v", changed, err)
	}
}

func TestRenderNormalizedOKFDocumentDoesNotInventPersistedEdges(t *testing.T) {
	document := "---\ntype: Reference\nsources: [{resource: https://example.test/source}]\n---\nbody\n"
	context := OKFRenderContext{ID: "2aaaaaaa-0000-4000-8000-000000000001", Revision: 1, MemoryType: "user", Scope: "project", ProjectIdent: "fixture-project"}
	got, err := RenderNormalizedOKFDocument(document, context)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(got, "edges:") {
		t.Fatalf("renderer synthesized persisted relationship edges:\n%s", got)
	}
}

func TestRenderNormalizedOKFDocumentContextValidation(t *testing.T) {
	valid := OKFRenderContext{ID: "2aaaaaaa-0000-4000-8000-000000000001", Revision: 1, MemoryType: "user", Scope: "project", ProjectIdent: "amux"}
	fixtures := []struct {
		name    string
		context OKFRenderContext
	}{
		{"noncanonical id", func() OKFRenderContext { c := valid; c.ID = strings.ToUpper(c.ID); return c }()},
		{"zero revision", func() OKFRenderContext { c := valid; c.Revision = 0; return c }()},
		{"empty type", func() OKFRenderContext { c := valid; c.MemoryType = " "; return c }()},
		{"unrecognized scope", func() OKFRenderContext { c := valid; c.Scope = "workspace"; return c }()},
		{"project absent", func() OKFRenderContext { c := valid; c.ProjectIdent = ""; return c }()},
		{"global project supplied", func() OKFRenderContext { c := valid; c.Scope = "global"; return c }()},
	}
	for _, fixture := range fixtures {
		t.Run(fixture.name, func(t *testing.T) {
			if _, err := RenderNormalizedOKFDocument("---\ntype: Example\n---\nbody\n", fixture.context); err == nil {
				t.Fatal("expected context validation error")
			}
		})
	}
	for _, fixture := range []string{"---\nmissing type\n---\nbody\n", "---\ntype: Example\n"} {
		if _, err := RenderNormalizedOKFDocument(fixture, valid); err == nil {
			t.Fatalf("expected invalid document error for %q", fixture)
		}
	}
}

func TestRenderNormalizedOKFDocumentMatchesPinnedPutGet(t *testing.T) {
	binary := os.Getenv("AMUX_REFERENCE_MEMORY")
	if binary == "" {
		t.Skip("AMUX_REFERENCE_MEMORY not set")
	}
	root := t.TempDir()
	fixture := filepath.Join(root, "input.md")
	const projectIdent = "fixture-project"
	document := referenceScopedDocument(normalizedReferenceInput, projectIdent)
	if err := os.WriteFile(fixture, []byte(document), 0600); err != nil {
		t.Fatal(err)
	}
	const id = "2aaaaaaa-0000-4000-8000-000000000001"
	cmd := exec.Command(binary, "okf", "put", "--file", fixture, id)
	cmd.Dir = root
	cmd.Env = isolatedReferenceMemoryEnv(root)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("pinned put failed: %v\n%s", err, output)
	}
	cmd = exec.Command(binary, "okf", "get", id)
	cmd.Dir = root
	cmd.Env = isolatedReferenceMemoryEnv(root)
	got, err := cmd.Output()
	if err != nil {
		if exit, ok := err.(*exec.ExitError); ok {
			t.Fatalf("pinned get failed: %v\n%s", err, exit.Stderr)
		}
		t.Fatal(err)
	}
	context := OKFRenderContext{ID: id, Revision: 1, MemoryType: "user", Scope: "project", ProjectIdent: projectIdent}
	native, err := RenderNormalizedOKFDocument(string(got), context)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != native {
		t.Fatalf("pinned output differs\npinned:\n%s\nnative:\n%s", got, native)
	}
}

func TestRenderNormalizedOKFDocumentMatchesPinnedRichDocuments(t *testing.T) {
	binary := os.Getenv("AMUX_REFERENCE_MEMORY")
	if binary == "" {
		t.Skip("AMUX_REFERENCE_MEMORY not set")
	}
	projectIdent := "fixture-project"
	fixtures := []struct {
		id       string
		document string
	}{
		{
			id:       "3aaaaaaa-0000-4000-8000-000000000001",
			document: "---\ntype: Example\nx-values:\n  yes: yes\n  no: no\n  on: on\n  nil-word: null\n  leading-zero: 001\n  exact-number: '1.0'\n  nested:\n    receipt: []\n    edges: []\n    block: |-\n      line one\n      - literal line\nx-custom-empty: {receipt: [], edges: []}\n---\nbody\n",
		},
		{
			id:       "4aaaaaaa-0000-4000-8000-000000000001",
			document: "---\ntype: Reference\nsources:\n- id: source-one\n  resource: https://example.test/resource\n  title: Source title\n  author: Author\n  usage_count: 7\n  usage_window: {from: 2025-01-01, to: 2025-01-02}\n  last_modified: 2025-01-03\n  x-source-extra: {flag: true}\ngenerated: {by: agent:writer, at: 2025-01-04T05:06:07Z, x-generated: note}\nverified:\n- by: human:owner\n  at: 2025-01-05T06:07:08Z\n  x-verified: keep\nparameters:\n- name: query\n  type: string\n  required: false\n  x-parameter: keep\n---\nreference body\n",
		},
		{
			id:       "5aaaaaaa-0000-4000-8000-000000000001",
			document: "---\ntype: Attested Computation\nruntime: python3\ncomputation: sum\nexecutor: {resource: tool://sum, receipt: [one, two], x-executor: keep}\nattester: {resource: human://owner, x-attester: keep}\n---\nattested body\n",
		},
		{
			id:       "6aaaaaaa-0000-4000-8000-000000000001",
			document: strings.ReplaceAll("---\ntype: Example\ntitle: CRLF\n---\nbody\nsecond\n", "\n", "\r\n"),
		},
		{
			id:       "7aaaaaaa-0000-4000-8000-000000000001",
			document: "---\ntype: Example\nx-custom:\n  sources:\n  - z: 1\n    a: 2\n  parameters:\n  - - first\n    - second\n  block-list:\n  - |-\n    first\n    \n    - literal line\nx-numbers: {one: 1.0, small: 1e-7, negative-zero: -0.0, nan: .nan, positive-infinity: .inf, negative-infinity: -.inf}\n---\nnumbered body\n",
		},
	}
	for _, fixture := range fixtures {
		t.Run(fixture.id, func(t *testing.T) {
			root := t.TempDir()
			filename := filepath.Join(root, "input.md")
			document := referenceScopedDocument(fixture.document, projectIdent)
			if err := os.WriteFile(filename, []byte(document), 0600); err != nil {
				t.Fatal(err)
			}
			env := isolatedReferenceMemoryEnv(root)
			cmd := exec.Command(binary, "okf", "put", "--file", filename, fixture.id)
			cmd.Dir, cmd.Env = root, env
			if output, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("pinned put failed: %v\n%s", err, output)
			}
			cmd = exec.Command(binary, "okf", "get", fixture.id)
			cmd.Dir, cmd.Env = root, env
			want, err := cmd.Output()
			if err != nil {
				if exit, ok := err.(*exec.ExitError); ok {
					t.Fatalf("pinned get failed: %v\n%s", err, exit.Stderr)
				}
				t.Fatal(err)
			}
			context := OKFRenderContext{ID: fixture.id, Revision: 1, MemoryType: "user", Scope: "project", ProjectIdent: projectIdent}
			got, err := RenderNormalizedOKFDocument(string(want), context)
			if err != nil {
				t.Fatal(err)
			}
			if string(want) != got {
				t.Fatalf("pinned output differs\npinned:\n%s\nnative:\n%s", want, got)
			}
			before, err := semanticParseConcept(string(want))
			if err != nil {
				t.Fatal(err)
			}
			after, err := semanticParseConcept(got)
			if err != nil {
				t.Fatal(err)
			}
			beforeHash, err := before.codecHash()
			if err != nil {
				t.Fatal(err)
			}
			afterHash, err := after.codecHash()
			if err != nil {
				t.Fatal(err)
			}
			if beforeHash != afterHash {
				t.Fatalf("renderer changed semantic hash: before=%s after=%s", beforeHash, afterHash)
			}
		})
	}
}

func referenceScopedDocument(document, projectIdent string) string {
	newline := "\n"
	if strings.Contains(document, "\r\n") {
		newline = "\r\n"
	}
	opening := "---" + newline
	closing := newline + "---" + newline
	front, body, ok := strings.Cut(strings.TrimPrefix(document, opening), closing)
	if !ok {
		return document
	}
	metadata := "x-agent-memory:" + newline + "  project: " + projectIdent + newline + "  scope: project" + newline
	return opening + front + newline + metadata + "---" + newline + body
}

func isolatedReferenceMemoryEnv(root string) []string {
	env := make([]string, 0, len(os.Environ())+10)
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		switch key {
		case "HOME", "USERPROFILE", "XDG_CACHE_HOME", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "AGENT_MEMORY_DIR", "AGENT_TOOLS_STATE_DIR":
			continue
		}
		env = append(env, entry)
	}
	for _, key := range []string{"HOME", "USERPROFILE", "XDG_CACHE_HOME", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "AGENT_MEMORY_DIR", "AGENT_TOOLS_STATE_DIR"} {
		env = append(env, key+"="+root)
	}
	return append(env,
		"AGENT_MEMORY_NO_UPDATE=1",
		"AGENT_MEMORY_GATEWAY_AUTO_SYNC=0",
		"AGENT_MEMORY_GATEWAY_OKF=0",
	)
}
