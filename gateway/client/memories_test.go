package client

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"testing"

	"github.com/nitecon/amux/memory"
	"github.com/nitecon/amux/worker/identity/agent"
)

func TestSearchMemoriesUsesGatewayFiltersAndBearerTransport(t *testing.T) {
	since, limit := int64(7), uint64(12)
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/projects/demo/memories" {
			t.Errorf("request = %s %s", r.Method, r.URL.RequestURI())
		}
		if r.Header.Get("Authorization") != "Bearer memory-key" {
			t.Errorf("Authorization = %q", r.Header.Get("Authorization"))
		}
		want := url.Values{
			"q": {"C++ memory"}, "type": {"reference"}, "tag": {"go & rust"},
			"since_revision": {"7"}, "limit": {"12"}, "include_tombstones": {"true"},
		}
		if !reflect.DeepEqual(r.URL.Query(), want) {
			t.Errorf("query = %v, want %v", r.URL.Query(), want)
		}
		_, _ = fmt.Fprint(w, `{"project_ident":"demo","server_revision":9,"memories":[]}`)
	}))
	defer host.Close()
	client, err := New(host.URL, "memory-key", nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := client.SearchMemories(context.Background(), "demo", memory.SearchFilters{
		Query: "C++ memory", MemoryType: "reference", Tag: "go & rust",
		SinceRevision: &since, Limit: &limit, IncludeTombstones: true,
	})
	if err != nil || response.ProjectIdent != "demo" || response.ServerRevision != 9 || len(response.Memories) != 0 {
		t.Fatalf("response=%+v err=%v", response, err)
	}
}

func TestPushMemoriesUsesGatewayPushWire(t *testing.T) {
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/projects/demo/memories/push" {
			t.Errorf("request = %s %s", r.Method, r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer memory-key" {
			t.Errorf("Authorization = %q", r.Header.Get("Authorization"))
		}
		var body struct {
			Memories []memory.PushItem `json:"memories"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode body: %v", err)
		}
		if len(body.Memories) != 1 || body.Memories[0].LocalMemoryID == nil || *body.Memories[0].LocalMemoryID != "local-1" || body.Memories[0].Content == nil || *body.Memories[0].Content != "lesson" {
			t.Errorf("push body = %+v", body)
		}
		_, _ = fmt.Fprint(w, `{"project_ident":"demo","server_revision":1,"results":[{"action":"created","gateway_memory_id":"gateway-1","server_revision":1}]}`)
	}))
	defer host.Close()
	client, err := New(host.URL, "memory-key", nil)
	if err != nil {
		t.Fatal(err)
	}
	localID, content, typ := "local-1", "lesson", "project"
	response, err := client.PushMemories(context.Background(), "demo", []memory.PushItem{{LocalMemoryID: &localID, Content: &content, MemoryType: &typ}})
	if err != nil || response.ProjectIdent != "demo" || response.ServerRevision != 1 || len(response.Results) != 1 || response.Results[0].Action != "created" || response.Results[0].GatewayMemoryID == nil || *response.Results[0].GatewayMemoryID != "gateway-1" {
		t.Fatalf("response=%+v err=%v", response, err)
	}
}

func TestPushMemoriesWithSourceSendsClientLinkAndHostname(t *testing.T) {
	source := memory.PushSource{AgentID: ptrString("agent"), Hostname: ptrString("host"), ClientID: ptrString("client"), ClientVersion: ptrString("1.2")}
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, machine := agent.MachineMetadata()
		hostname := ""
		if machine != nil {
			hostname = *machine
		}
		for name, want := range map[string]string{
			"X-Agent-ID": "", "X-Agent-Hostname": hostname,
			"X-Memory-Client-ID": "client", "X-Memory-Client-Version": "1.2",
		} {
			if got := r.Header.Get(name); got != want {
				t.Errorf("%s = %q, want %q", name, got, want)
			}
		}
		_, _ = fmt.Fprint(w, `{"project_ident":"demo","server_revision":1,"results":[{"action":"created"}]}`)
	}))
	defer host.Close()
	client, err := New(host.URL, "memory-key", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.PushMemoriesWithSource(context.Background(), "demo", source, []memory.PushItem{{}}); err != nil {
		t.Fatal(err)
	}
}

func TestPullMemoriesUsesSnakeCaseRouteWireAndDecodesResponse(t *testing.T) {
	since, pageSize := int64(4), uint64(5)
	includeTombstones := false
	known := []memory.KnownRevision{{GatewayMemoryID: "gateway-1", ServerRevision: 3}}
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/projects/demo/memories/pull" {
			t.Errorf("request = %s %s", r.Method, r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer memory-key" {
			t.Errorf("Authorization = %q", r.Header.Get("Authorization"))
		}
		if got := r.Header.Get("X-Memory-Capabilities"); got != "okf-markdown-v1" {
			t.Errorf("X-Memory-Capabilities = %q", got)
		}
		var body map[string]json.RawMessage
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode body: %v", err)
		}
		if _, ok := body["include_tombstones"]; !ok {
			t.Error("pull body omitted include_tombstones")
		}
		var gotSince, gotPage uint64
		var gotKnown []memory.KnownRevision
		var gotTombstones bool
		_ = json.Unmarshal(body["since_revision"], &gotSince)
		_ = json.Unmarshal(body["page_size"], &gotPage)
		_ = json.Unmarshal(body["known"], &gotKnown)
		_ = json.Unmarshal(body["include_tombstones"], &gotTombstones)
		if gotSince != 4 || gotPage != 5 || gotTombstones || !reflect.DeepEqual(gotKnown, known) {
			t.Errorf("pull body=%s", memoryMustJSON(t, body))
		}
		_, _ = fmt.Fprint(w, `{"project_ident":"demo","server_revision":8,"since_revision":4,"next_since_revision":8,"has_more":false,"memories":[],"tombstones":[],"conflicts":[]}`)
	}))
	defer host.Close()
	client, err := New(host.URL, "memory-key", nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := client.PullMemories(context.Background(), "demo", memory.PullRequest{
		SinceRevision: &since, Known: known, PageSize: &pageSize, IncludeTombstones: includeTombstones,
	})
	if err != nil || response.ProjectIdent != "demo" || response.ServerRevision != 8 || response.SinceRevision != 4 || response.NextSinceRevision != 8 || response.HasMore || len(response.Memories) != 0 || len(response.Tombstones) != 0 || len(response.Conflicts) != 0 {
		t.Fatalf("response=%+v err=%v", response, err)
	}
}

func TestMemoryTransportRejectsEmptyProjectWithoutRequest(t *testing.T) {
	requests := 0
	host := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { requests++ }))
	defer host.Close()
	client, err := New(host.URL, "memory-key", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.SearchMemories(context.Background(), " ", memory.SearchFilters{}); err != ErrInvalidMemoryProject {
		t.Fatalf("search empty project error=%v", err)
	}
	if _, err := client.PushMemories(context.Background(), "", nil); err != ErrInvalidMemoryProject {
		t.Fatalf("push empty project error=%v", err)
	}
	if _, err := client.PullMemories(context.Background(), "", memory.PullRequest{}); err != ErrInvalidMemoryProject {
		t.Fatalf("pull empty project error=%v", err)
	}
	if requests != 0 {
		t.Fatalf("empty project made %d requests", requests)
	}
}

func memoryMustJSON(t *testing.T, value any) string {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}
