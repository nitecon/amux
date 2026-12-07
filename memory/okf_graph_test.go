package memory

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nitecon/amux/storage"
)

func TestCurrentOKFGraphUsesVerifiedResolvedTargets(t *testing.T) {
	store := searchFixtureStore(t)
	a := importFixture("a36b4afa-be55-4436-8449-a9bb94df2372")
	b := importFixture("b36b4afa-be55-4436-8449-a9bb94df2372")
	edge := fmt.Sprintf(`"relationships":[{"dst_memory_id":"%s","dst_ref":"%s","relation":"links_to","confidence":"asserted","producer":"curated","ordinal":0,"metadata":{}},{"dst_memory_id":null,"dst_ref":"https://example.test","relation":"cites","confidence":"asserted","producer":"curated","ordinal":1,"metadata":{}}]`, b.LegacyID, b.LegacyID)
	a.SnapshotJSON = strings.Replace(a.SnapshotJSON, `"relationships":[]`, edge, 1)
	sum := sha256.Sum256([]byte(a.SnapshotJSON))
	a.SemanticHash = fmt.Sprintf("%x", sum)
	req := ImportCurrentRequest{SourceNamespace: "fixture", SourceSHA256: strings.Repeat("a", 64), Memories: []ImportCurrentItem{a, b}}
	result, err := ImportCurrent(t.Context(), store, "alpha", req)
	if err != nil || len(result.Results) != 2 || result.Results[0].Action != "created" || result.Results[1].Action != "created" {
		t.Fatalf("import=%+v err=%v", result, err)
	}
	gateway := &structuredFixtureTransport{store: store}
	bundle, err := LoadOKFCurrentBundle(t.Context(), gateway, "alpha")
	if err != nil {
		t.Fatal(err)
	}
	got, err := bundle.Graph(t.Context(), a.LegacyID, OKFGraphOptions{Direction: "outgoing", Depth: 2, Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got, a.LegacyID+" -> "+b.LegacyID) || !strings.Contains(got, `reference="https://example.test"`) {
		t.Fatalf("graph=%s", got)
	}
	reverse, err := bundle.Graph(t.Context(), b.LegacyID, OKFGraphOptions{Direction: "incoming", Depth: 1, Limit: 100})
	if err != nil || !strings.Contains(reverse, b.LegacyID+" -> "+a.LegacyID) {
		t.Fatalf("reverse=%s err=%v", reverse, err)
	}
	relation := "cites"
	filtered, err := bundle.Graph(t.Context(), a.LegacyID, OKFGraphOptions{Direction: "outgoing", Relation: &relation, Depth: 1, Limit: 100})
	if err != nil || strings.Contains(filtered, "okf_graph_path") || !strings.Contains(filtered, "okf_graph_unresolved") {
		t.Fatalf("filtered=%s err=%v", filtered, err)
	}
	// Without a verified source snapshot, an identifier-looking reference
	// remains unresolved even when a record with that ID happens to exist.
	envelopeOnly := *bundle
	envelopeOnly.records = append([]storage.GatewayMemory(nil), bundle.records...)
	for i := range envelopeOnly.records {
		if envelopeOnly.records[i].ID == a.LegacyID {
			envelopeOnly.records[i].Provenance = nil
		}
	}
	unresolved, err := envelopeOnly.Graph(t.Context(), a.LegacyID, OKFGraphOptions{Direction: "outgoing", Depth: 1, Limit: 100})
	if err != nil || strings.Contains(unresolved, "okf_graph_path") || !strings.Contains(unresolved, b.LegacyID) {
		t.Fatalf("envelope-only=%s err=%v", unresolved, err)
	}
	for i := range envelopeOnly.records {
		if envelopeOnly.records[i].ID != a.LegacyID {
			continue
		}
		var envelope map[string]any
		if err := json.Unmarshal(envelopeOnly.records[i].OKF, &envelope); err != nil {
			t.Fatal(err)
		}
		envelope["document"] = fmt.Sprintf("---\ntype: Example\nx-agent-memory:\n  edges:\n    - target: explicit-reference\n      dst_memory_id: %s\n      relation: cites\n---\nbody\n", b.LegacyID)
		value, err := json.Marshal(envelope)
		if err != nil {
			t.Fatal(err)
		}
		envelopeOnly.records[i].OKF = value
	}
	unresolved, err = envelopeOnly.Graph(t.Context(), a.LegacyID, OKFGraphOptions{Direction: "outgoing", Depth: 1, Limit: 100})
	if err != nil || strings.Contains(unresolved, "okf_graph_path") || !strings.Contains(unresolved, "explicit-reference") {
		t.Fatalf("unverified explicit ID=%s err=%v", unresolved, err)
	}

	// A verified legacy source ID can map to a different canonical gateway ID.
	remapped := *bundle
	remapped.records = append([]storage.GatewayMemory(nil), bundle.records...)
	const mappedID = "c36b4afa-be55-4436-8449-a9bb94df2372"
	for i := range remapped.records {
		if remapped.records[i].ID == b.LegacyID {
			remapped.records[i].ID = mappedID
		}
	}
	resolved, err := remapped.Graph(t.Context(), a.LegacyID, OKFGraphOptions{Direction: "outgoing", Depth: 1, Limit: 100})
	if err != nil || !strings.Contains(resolved, a.LegacyID+" -> "+mappedID) {
		t.Fatalf("mapped alias=%s err=%v", resolved, err)
	}
	remapped.records = append(remapped.records, storage.GatewayMemory{ID: b.LegacyID, ProjectIdent: "alpha"})
	if _, err := remapped.Graph(t.Context(), a.LegacyID, OKFGraphOptions{Direction: "outgoing", Depth: 1, Limit: 100}); err == nil || !strings.Contains(err.Error(), "duplicate current source memory identity") {
		t.Fatalf("alias collision error=%v", err)
	}
	if binary := os.Getenv("AMUX_REFERENCE_MEMORY"); binary != "" {
		root := t.TempDir()
		for _, id := range []string{b.LegacyID, a.LegacyID} {
			doc, err := bundle.Document(id)
			if err != nil {
				t.Fatal(err)
			}
			file := filepath.Join(root, id+".md")
			if err := os.WriteFile(file, []byte(doc), 0600); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(binary, "okf", "put", "--file", file, id)
			cmd.Dir = root
			cmd.Env = isolatedReferenceMemoryEnv(root)
			if output, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("reference put: %v: %s", err, output)
			}
		}
		// Install relationships into only the disposable legacy database. The
		// put handler itself intentionally does not restore projected edges.
		db, err := sql.Open("sqlite", filepath.Join(root, "memory.db"))
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range []struct {
			id            string
			destination   any
			ref, relation string
			ordinal       int
		}{
			{"edge-resolved", b.LegacyID, b.LegacyID, "links_to", 0},
			{"edge-unresolved", nil, "https://example.test", "cites", 1},
		} {
			_, err := db.Exec(`INSERT INTO memory_relationships (id,src_memory_id,dst_memory_id,dst_ref,relation,confidence,producer,source_revision,ordinal,metadata_json,created_at) VALUES (?,?,?,?,?,?,?,1,?,'{}','2026-01-01')`, row.id, a.LegacyID, row.destination, row.ref, row.relation, "asserted", "curated", row.ordinal)
			if err != nil {
				db.Close()
				t.Fatal(err)
			}
		}
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
		cases := []struct {
			target string
			args   []string
			want   string
		}{
			{a.LegacyID, nil, got}, {b.LegacyID, []string{"--direction", "in", "--depth", "1"}, reverse}, {a.LegacyID, []string{"--relation", "cites", "--depth", "1"}, filtered},
		}
		for _, c := range cases {
			cmd := exec.Command(binary, append([]string{"okf", "graph", c.target}, c.args...)...)
			cmd.Dir = root
			cmd.Env = isolatedReferenceMemoryEnv(root)
			output, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("reference graph: %v: %s", err, output)
			}
			if string(output) != c.want {
				t.Fatalf("graph %v: native=%s reference=%s", c.args, c.want, output)
			}
		}
	}
}

func TestCurrentOKFGraphNativeCopyOfPlainMemory(t *testing.T) {
	store := searchFixtureStore(t)
	body, typ := "a plain memory", "user"
	created, err := Push(t.Context(), store, "alpha", PushSource{}, []PushItem{{Content: &body, MemoryType: &typ}})
	if err != nil || len(created.Results) != 1 || created.Results[0].GatewayMemoryID == nil || created.Results[0].ServerRevision == nil {
		t.Fatalf("create=%+v err=%v", created, err)
	}
	id := *created.Results[0].GatewayMemoryID
	copied, err := Copy(t.Context(), store, "alpha", CopyRequest{GatewayMemoryID: id, TargetProject: "alpha", BaseRevision: *created.Results[0].ServerRevision})
	if err != nil || len(copied.Items) != 1 {
		t.Fatalf("copy=%+v err=%v", copied, err)
	}
	bundle, err := LoadOKFCurrentBundle(t.Context(), &structuredFixtureTransport{store: store}, "alpha")
	if err != nil {
		t.Fatal(err)
	}
	copyID := copied.Items[0].GatewayMemoryID
	graph, err := bundle.Graph(t.Context(), copyID, OKFGraphOptions{Direction: "outgoing", Depth: 1, Limit: 100})
	if err != nil || !strings.Contains(graph, copyID+" -> "+id) || strings.Contains(graph, "okf_graph_unresolved") {
		t.Fatalf("graph=%s err=%v", graph, err)
	}
}

func TestCurrentOKFGraphCancelledBeforeLookup(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := (&OKFCurrentBundle{}).Graph(ctx, "missing", OKFGraphOptions{})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("graph cancellation: %v", err)
	}
}
