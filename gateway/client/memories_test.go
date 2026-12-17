package client

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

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

func TestMemoryRebuildUsesCallerCancellation(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/projects/demo/memories/rebuild" || r.Header.Get("Authorization") != "Bearer key" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
		close(started)
		<-release
	}))
	defer host.Close()
	defer close(release)
	client, err := New(host.URL, "key", &http.Client{Timeout: time.Nanosecond})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := client.RebuildMemorySearch(ctx, "demo")
		done <- err
	}()
	select {
	case <-started:
	case err := <-done:
		t.Fatalf("request finished before cancellation: %v", err)
	case <-ctx.Done():
		t.Fatal("request never reached server")
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("rebuild error: %v", err)
	}
	if client.http.Timeout != time.Nanosecond {
		t.Fatalf("shared client timeout changed: %v", client.http.Timeout)
	}
}

func TestMemoryRetrievalErrorsAreAllowlistedAndRedacted(t *testing.T) {
	for _, tc := range []struct {
		name, code string
		status     int
		rebuild    bool
		want       error
		guidance   string
	}{
		{"incomplete", "memory_search_index_incomplete", 503, false, memory.ErrSearchIndexIncomplete, "retry"},
		{"unavailable", "memory_search_unavailable", 503, true, memory.ErrSearchUnavailable, "models"},
		{"oversize", "memory_search_response_too_large", 400, false, ErrResponseTooLarge, "reduce the result limit"},
		{"unknown", "private-secret", 503, false, nil, ""},
		{"wrong status", "memory_search_index_incomplete", 400, false, nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(`{"code":"` + tc.code + `","error":"private-secret"}`))
			}))
			defer host.Close()
			client, err := New(host.URL, "key", nil)
			if err != nil {
				t.Fatal(err)
			}
			if tc.rebuild {
				_, err = client.RebuildMemorySearch(t.Context(), "demo")
			} else {
				_, err = client.RetrieveMemories(t.Context(), "demo", memory.RetrievalRequest{})
			}
			var status *HTTPError
			if !errors.As(err, &status) || status.Status != tc.status || Retryable(err) != (tc.status == 503) {
				t.Fatalf("status/retryability: %v", err)
			}
			if tc.want != nil && (!errors.Is(err, tc.want) || !strings.Contains(err.Error(), tc.guidance)) {
				t.Fatalf("missing actionable error: %v", err)
			}
			if strings.Contains(err.Error(), "private-secret") || (tc.want == nil && status.Code != "") {
				t.Fatalf("untrusted response exposed: %v (%+v)", err, status)
			}
		})
	}
}

func TestMemoryRetrievalRejectsInvalidRequestBeforeNetwork(t *testing.T) {
	client, err := New("http://127.0.0.1:1", "key", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.RetrieveMemories(t.Context(), "demo", memory.RetrievalRequest{Limit: 101}); !errors.Is(err, memory.ErrSearchRequest) {
		t.Fatalf("invalid request error: %v", err)
	}
	if _, err := client.RetrieveMemories(t.Context(), " \t", memory.RetrievalRequest{}); !errors.Is(err, ErrInvalidMemoryProject) {
		t.Fatalf("invalid project error: %v", err)
	}
}
