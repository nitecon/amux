package tools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nitecon/amux/storage"
)

func TestCodeIndexRejectsMalformedRelationshipPayloads(t *testing.T) {
	root := t.TempDir()
	writeSearchFixture(t, root)
	ops := CheckoutTools{Git: &checkoutFixtureGit{origin: "https://github.com/example/search", revision: strings.Repeat("a", 40)}}
	if err := os.WriteFile(filepath.Join(root, "code.go"), []byte("package fixture\nfunc Find() { Find() }\n"), 0600); err != nil {
		t.Fatal(err)
	}
	// Rust's implementation site can be file-owned even with an explicit
	// source name; validating the snapshot must preserve that pinned behavior.
	if err := os.WriteFile(filepath.Join(root, "fixture.rs"), []byte(relationshipFixtures["fixture.rs"]), 0600); err != nil {
		t.Fatal(err)
	}
	index, err := ops.BuildIndex(context.Background(), "project", root)
	if err != nil {
		t.Fatal(err)
	}
	if err := ValidateCodeIndex(*index, "project", index.Repository); err != nil {
		t.Fatal(err)
	}
	var original []relationship
	if err := json.Unmarshal(index.Files[0].Relationships, &original); err != nil || len(original) != 1 {
		t.Fatalf("source relationships: %+v, %v", original, err)
	}
	for _, test := range []struct {
		name   string
		change func(*relationship)
	}{
		{"unknown source", func(r *relationship) { r.SourceStableKey = "missing:fn" }},
		{"mismatched source", func(r *relationship) { r.SourceSymbol = "Other" }},
		{"unknown kind", func(r *relationship) { r.Kind = "unrecognized" }},
		{"untrusted resolution", func(r *relationship) { r.Confidence = "resolved" }},
		{"empty target", func(r *relationship) { r.Target = " " }},
		{"invalid lines", func(r *relationship) { r.EndLine = 0 }},
		{"invalid bytes", func(r *relationship) { r.EndByte = r.StartByte - 1 }},
	} {
		t.Run(test.name, func(t *testing.T) {
			bad := *index
			bad.Files = append([]storage.CodeIndexFile(nil), index.Files...)
			edge := original[0]
			test.change(&edge)
			bad.Files[0].Relationships, err = json.Marshal([]relationship{edge})
			if err != nil {
				t.Fatal(err)
			}
			if err := ValidateCodeIndex(bad, "project", index.Repository); err == nil {
				t.Fatal("malformed relationship was accepted")
			}
		})
	}
}
