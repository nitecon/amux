package client

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nitecon/amux/memory"
	"github.com/nitecon/amux/storage"
)

func TestEnrolledMemoryRecordsAcrossTwoProfiles(t *testing.T) {
	fixture := newManifestTransportFixture(t)
	invitation, err := fixture.enrollment.IssueInvitation(fixture.discoveryPort)
	if err != nil {
		t.Fatal(err)
	}
	peer, err := storage.PairRemote(t.Context(), t.TempDir(), fixture.secureURL, invitation.Invitation)
	if err != nil {
		t.Fatal(err)
	}
	if peer.ProfilePath == fixture.peer.ProfilePath || peer.Profile.NodeID == fixture.peer.Profile.NodeID {
		t.Fatal("expected independent enrolled profiles")
	}
	firstCert, err := storage.LoadPeerClientCredentials(fixture.peer.ProfilePath)
	if err != nil {
		t.Fatal(err)
	}
	secondCert, err := storage.LoadPeerClientCredentials(peer.ProfilePath)
	if err != nil {
		t.Fatal(err)
	}
	firstFingerprint, secondFingerprint := certificateFingerprint(firstCert.Certificate.Leaf), certificateFingerprint(secondCert.Certificate.Leaf)
	if firstFingerprint == secondFingerprint {
		t.Fatal("profiles share certificate")
	}
	a, err := NewEnrolledFromManifest("", fixture.peer.ProfilePath)
	if err != nil {
		t.Fatal(err)
	}
	b, err := NewEnrolledFromManifest("", peer.ProfilePath)
	if err != nil {
		t.Fatal(err)
	}
	if !a.UsesEnrollment() || !b.UsesEnrollment() {
		t.Fatal("client did not use enrollment")
	}
	if err = fixture.store.InsertProject(t.Context(), storage.Project{Ident: "memory-proof", ChannelName: "memory-proof", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	content, typ := "original plain record", "user"
	created, err := a.PushMemories(ctx, "memory-proof", []memory.PushItem{{Content: &content, MemoryType: &typ}})
	if err != nil || len(created.Results) != 1 || created.Results[0].Action != "created" || created.Results[0].GatewayMemoryID == nil || created.Results[0].ServerRevision == nil {
		t.Fatalf("create: %+v %v", created, err)
	}
	if fixture.lastFingerprint() != firstFingerprint {
		t.Fatal("first request did not use first enrolled certificate")
	}
	id := *created.Results[0].GatewayMemoryID
	oldRevision := *created.Results[0].ServerRevision
	createdRecord, err := memory.CurrentRecord(ctx, a, "memory-proof", id)
	if err != nil {
		t.Fatal(err)
	}
	docText := "---\ntype: Runbook\ntitle: Route\n---\nOriginal document.\n"
	hash := strings.Repeat("a", 64)
	docContent, docType := "document record", "reference"
	okf, err := json.Marshal(map[string]any{"version": 1, "format": "okf-markdown", "revision": 1, "semantic_hash": hash, "document": docText})
	if err != nil {
		t.Fatal(err)
	}
	doc, err := a.PushMemories(ctx, "memory-proof", []memory.PushItem{{Content: &docContent, MemoryType: &docType, ConceptHash: &hash, OKF: okf}})
	if err != nil || len(doc.Results) != 1 || doc.Results[0].Action != "created" || doc.Results[0].GatewayMemoryID == nil {
		t.Fatalf("document push: %+v %v", doc, err)
	}
	document, err := memory.CurrentOKFDocument(ctx, b, "memory-proof", *doc.Results[0].GatewayMemoryID)
	if err != nil || document != docText {
		t.Fatalf("document read: %q %v", document, err)
	}
	if fixture.lastFingerprint() != secondFingerprint {
		t.Fatal("second request did not use second enrolled certificate")
	}
	firstRead, err := a.GetMemory(ctx, "memory-proof", id)
	if err != nil || firstRead.Content != content || firstRead.ServerRevision != oldRevision {
		t.Fatalf("first enrolled profile get: %+v %v", firstRead, err)
	}
	if fixture.lastFingerprint() != firstFingerprint {
		t.Fatal("counted get did not use first enrolled certificate")
	}
	secondRead, err := b.GetMemory(ctx, "memory-proof", id)
	if err != nil || secondRead.Content != content || secondRead.ServerRevision != oldRevision {
		t.Fatalf("second enrolled profile get: %+v %v", secondRead, err)
	}
	if fixture.lastFingerprint() != secondFingerprint {
		t.Fatal("counted get did not use second enrolled certificate")
	}
	if firstRead.CreatedAt != createdRecord.CreatedAt || firstRead.UpdatedAt != createdRecord.UpdatedAt || secondRead.CreatedAt != createdRecord.CreatedAt || secondRead.UpdatedAt != createdRecord.UpdatedAt {
		t.Fatalf("counted gets changed record timestamps: first=%+v second=%+v original=%+v", firstRead, secondRead, createdRecord)
	}
	if err := fixture.store.WithGatewayMemoryTx(ctx, func(tx *storage.GatewayMemoryTx) error {
		access, found, err := tx.MemoryAccess(ctx, "memory-proof", id)
		if err != nil {
			return err
		}
		if !found || access.Count != 2 || access.BaselineKnown {
			t.Errorf("two enrolled profile gets produced access=%+v found=%v", access, found)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	replacement := "updated by second profile"
	updated, err := memory.UpdateCurrent(ctx, b, "memory-proof", id, &replacement, nil, nil)
	if err != nil || updated.Action != "updated" {
		t.Fatalf("update: %+v %v", updated, err)
	}
	stale := "stale write"
	conflict, err := a.PushMemories(ctx, "memory-proof", []memory.PushItem{{GatewayMemoryID: &id, BaseRevision: &oldRevision, Content: &stale}})
	if err != nil || len(conflict.Results) != 1 || conflict.Results[0].Action != "conflict" || conflict.Results[0].Conflict == nil {
		t.Fatalf("conflict: %+v %v", conflict, err)
	}
	current, err := memory.CurrentRecord(ctx, a, "memory-proof", id)
	if err != nil || current.Content != replacement {
		t.Fatalf("conflict changed record: %+v %v", current, err)
	}
	forgotten, err := memory.ForgetCurrent(ctx, b, "memory-proof", id)
	if err != nil || forgotten.Action != "tombstoned" {
		t.Fatalf("forget: %+v %v", forgotten, err)
	}
	if _, err = memory.CurrentRecord(ctx, a, "memory-proof", id); !errors.Is(err, memory.ErrRecordNotFound) {
		t.Fatalf("forgotten record: %v", err)
	}
	page, err := a.PullMemories(ctx, "memory-proof", memory.PullRequest{IncludeTombstones: true, Known: []memory.KnownRevision{{GatewayMemoryID: id}}})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Tombstones) != 0 || len(page.MissingIDs) != 1 || page.MissingIDs[0] != id {
		t.Fatalf("missing scoped record: %+v", page)
	}
	transport := &http.Transport{TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: fixture.roots}}
	defer transport.CloseIdleConnections()
	unauth := &http.Client{Transport: transport}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, fixture.secureURL+"/v1/projects/memory-proof/memories", nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := unauth.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("no certificate: status=%d", response.StatusCode)
	}
}
