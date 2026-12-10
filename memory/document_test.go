package memory

import "testing"

func TestOKFDocumentPreservesMetadataAndBody(t *testing.T) {
	text := "---\r\ntype: Service\r\nx-unknown:\r\n  nested: [one, two]\r\n---\r\n# Heading\r\nBody\n"
	doc, err := ParseOKFDocument(text)
	if err != nil {
		t.Fatal(err)
	}
	if doc.RawFrontmatter != "type: Service\r\nx-unknown:\r\n  nested: [one, two]" || doc.Body != "# Heading\r\nBody\n" {
		t.Fatalf("document %+v", doc)
	}
	want := "---\ntype: Service\r\nx-unknown:\r\n  nested: [one, two]\n---\n# Heading\r\nBody\n"
	if got := RenderOKFDocument(doc); got != want {
		t.Fatalf("render %q want %q", got, want)
	}
	if doc.Metadata == nil || len(doc.Metadata.Content) != 4 || doc.Metadata.Content[2].Value != "x-unknown" {
		t.Fatalf("extension metadata lost: %+v", doc.Metadata)
	}
}
func TestOKFDocumentRejectsMalformedFrontmatter(t *testing.T) {
	for _, input := range []string{"body", "---\ntype: Foo\n", "---\n[not, a, mapping]\n---\nbody", "---\ntype: [\n---\nbody"} {
		if _, err := ParseOKFDocument(input); err == nil {
			t.Errorf("accepted %q", input)
		}
	}
	raw := "---\ntype: Service\n---\nhello\n"
	doc, err := ParseOKFDocument(raw)
	if err != nil || RenderOKFDocument(doc) != raw {
		t.Fatalf("roundtrip %q %v", RenderOKFDocument(doc), err)
	}
	if doc, err := ParseOKFDocument("\ufeff---\ntype: Service\n---"); err != nil || doc.Body != "" {
		t.Fatalf("BOM or final delimiter: %+v %v", doc, err)
	}
}

func TestOKFDocumentRejectsInvalidUTF8Body(t *testing.T) {
	text := "---\ntype: Service\n---\nbody" + string([]byte{0xff})
	if _, err := ParseOKFDocument(text); err == nil {
		t.Fatal("accepted invalid UTF-8 in document body")
	}
}

func TestOKFDocumentYAMLKeyIdentity(t *testing.T) {
	for _, frontmatter := range []string{
		"type: Service\n2030-01-01: one\n\"2030-01-01\": two",
		"type: Service\na: &key foo\n*key: one\nfoo: two",
		"type: Service\n? [one, two]\n: first\n? [one, two]\n: second",
		"type: Service\n? {foo: bar}\n: first\n? {foo: bar}\n: second",
	} {
		if _, err := ParseOKFFrontmatter(frontmatter); err == nil {
			t.Errorf("accepted duplicate keys in %q", frontmatter)
		}
	}
	if _, err := ParseOKFFrontmatter("type: Service\n? [one, two]\n: first\n? [two, one]\n: second"); err != nil {
		t.Fatalf("rejected distinct sequence keys: %v", err)
	}
}
