package client

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/tools"
)

func TestKnowledgeAccessEnrolledProfilesShareCounts(t *testing.T) {
	f := newManifestTransportFixture(t)
	invitation, err := f.enrollment.IssueInvitation(f.discoveryPort)
	if err != nil {
		t.Fatal(err)
	}
	peer, err := storage.PairRemote(t.Context(), t.TempDir(), f.secureURL, invitation.Invitation)
	if err != nil {
		t.Fatal(err)
	}
	if peer.Profile.NodeID == f.peer.Profile.NodeID {
		t.Fatal("profiles must be independent")
	}
	a, err := NewEnrolledFromManifest("", f.peer.ProfilePath)
	if err != nil {
		t.Fatal(err)
	}
	b, err := NewEnrolledFromManifest("", peer.ProfilePath)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.store.InsertProject(t.Context(), storage.Project{Ident: "knowledge", ChannelName: "knowledge", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	request := tools.KnowledgeAccessRequest{Resources: []string{"opaque://doc"}, Increment: true}
	for i, c := range []*Client{a, b} {
		got, err := c.KnowledgeAccess(t.Context(), "knowledge", request)
		if err != nil || got.Resources["opaque://doc"].AccessCount != int64(i+1) {
			t.Fatalf("profile %d response=%+v err=%v", i, got, err)
		}
	}
	got, err := a.KnowledgeAccess(t.Context(), "knowledge", tools.KnowledgeAccessRequest{Resources: request.Resources})
	if err != nil || got.Resources["opaque://doc"].AccessCount != 2 {
		t.Fatalf("read=%+v err=%v", got, err)
	}
}

func TestKnowledgeAccessClientRejectsInvalidRequestsAndReceipts(t *testing.T) {
	var calls atomic.Int32
	var payload atomic.Value
	payload.Store(`{"resources":{"uri":{"access_count":1,"baseline_known":false}}}`)
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path != "/v1/projects/alpha/knowledge/access" || r.Method != http.MethodPost {
			t.Errorf("route %s %s", r.Method, r.URL.Path)
		}
		var req tools.KnowledgeAccessRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || !req.Increment {
			t.Errorf("request %+v %v", req, err)
		}
		_, _ = w.Write([]byte(payload.Load().(string)))
	}))
	defer s.Close()
	c, err := New(s.URL, "key", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.KnowledgeAccess(t.Context(), "alpha", tools.KnowledgeAccessRequest{}); err == nil || calls.Load() != 0 {
		t.Fatalf("invalid request %v calls %d", err, calls.Load())
	}
	request := tools.KnowledgeAccessRequest{Resources: []string{"uri"}, Increment: true}
	if _, err := c.KnowledgeAccess(t.Context(), "alpha", request); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{`{"resources":{"other":{"access_count":1,"baseline_known":false}}}`, `{"resources":{"uri":{"access_count":-1,"baseline_known":false}}}`, `{"resources":{"uri":{"access_count":1}}}`} {
		payload.Store(bad)
		before := calls.Load()
		if _, err := c.KnowledgeAccess(t.Context(), "alpha", request); err == nil || calls.Load() != before+1 {
			t.Fatalf("bad receipt %s err=%v calls=%d", bad, err, calls.Load()-before)
		}
	}
}
