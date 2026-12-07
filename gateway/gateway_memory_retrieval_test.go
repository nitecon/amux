package gateway

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nitecon/amux/memory"
	"github.com/nitecon/amux/storage"
)

func TestMemoryGetAggregatesReadsWithoutChangingContentRevision(t *testing.T) {
	store, handler := taskAPI(t)
	if err := store.InsertProject(t.Context(), storage.Project{Ident: "other", ChannelName: "none", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	content, memoryType := "shared lesson", "project"
	created, err := memory.Push(t.Context(), store, "tasks", memory.PushSource{}, []memory.PushItem{{Content: &content, MemoryType: &memoryType}})
	if err != nil {
		t.Fatal(err)
	}
	id := *created.Results[0].GatewayMemoryID
	call := func(project, recordID, device, token string) int {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, "/v1/projects/"+project+"/memories/"+recordID, nil)
		r.Header.Set("X-Memory-Client-ID", device)
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w.Code
	}
	for _, device := range []string{"machine-one", "machine-two"} {
		if status := call("tasks", id, device, "task-key"); status != http.StatusOK {
			t.Fatalf("get from %s: %d", device, status)
		}
	}
	for _, tc := range []struct {
		project, id, token string
		status             int
	}{
		{"other", id, "task-key", http.StatusNotFound},
		{"tasks", id, "", http.StatusUnauthorized},
		{"tasks", "not-an-id", "task-key", http.StatusBadRequest},
	} {
		if status := call(tc.project, tc.id, "machine-three", tc.token); status != tc.status {
			t.Fatalf("get %+v: %d", tc, status)
		}
	}
	if _, err := memory.Search(t.Context(), store, "tasks", memory.SearchFilters{}); err != nil {
		t.Fatal(err)
	}
	if _, err := memory.Pull(t.Context(), store, "tasks", memory.PullRequest{}); err != nil {
		t.Fatal(err)
	}
	err = store.WithGatewayMemoryTx(t.Context(), func(tx *storage.GatewayMemoryTx) error {
		access, found, err := tx.MemoryAccess(t.Context(), "tasks", id)
		if err != nil {
			return err
		}
		if !found || access.Count != 2 || access.BaselineKnown {
			t.Errorf("aggregate=%+v found=%v", access, found)
		}
		record, _, err := tx.Memory(t.Context(), "tasks", id)
		if record.ServerRevision != 1 || record.Content != content || record.CreatedAt != record.UpdatedAt {
			t.Errorf("read changed canonical record: %+v", record)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := memory.Push(t.Context(), store, "tasks", memory.PushSource{}, []memory.PushItem{{GatewayMemoryID: &id, BaseRevision: created.Results[0].ServerRevision, Deleted: true}}); err != nil {
		t.Fatal(err)
	}
	if status := call("tasks", id, "machine-one", "task-key"); status != http.StatusNotFound {
		t.Fatalf("deleted read=%d", status)
	}
}

func TestMemoryRetrievalRoutesValidateBeforeProjectAndInference(t *testing.T) {
	_, handler := taskAPI(t)
	call := func(path, body, token string) int {
		t.Helper()
		r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w.Code
	}
	base := "/v1/projects/not-found/memories/"
	for _, body := range []string{"", "null", "[]", `{"query":"test","limit":101}`, `{"query":"test","limit":1,"unknown":true}`, `{"query":"test","limit":1} {}`, `{"query":"x","tag":"` + strings.Repeat("x", 512<<10) + `"}`} {
		if got := call(base+"search", body, "task-key"); got != http.StatusBadRequest {
			t.Errorf("search body %q: status %d", body[:min(len(body), 80)], got)
		}
	}
	if got := call(base+"search", `{"query":"test","limit":1}`, "task-key"); got != http.StatusNotFound {
		t.Fatalf("valid missing project: %d", got)
	}
	if got := call(base+"search", `{"query":"`+strings.Repeat(`\u0001`, 64<<10)+`"}`, "task-key"); got != http.StatusNotFound {
		t.Fatalf("escaped maximum-size query: %d", got)
	}
	for _, body := range []string{"", "null", "[]", `{"unknown":true}`, `{} {}`} {
		if got := call(base+"rebuild", body, "task-key"); got != http.StatusBadRequest {
			t.Errorf("rebuild body %q status %d", body, got)
		}
	}
	if got := call(base+"rebuild", `{}`, "task-key"); got != http.StatusNotFound {
		t.Fatalf("rebuild missing project: %d", got)
	}
	if got := call(base+"search", `{"query":"test","limit":1}`, ""); got != http.StatusUnauthorized {
		t.Fatalf("unauthenticated search: %d", got)
	}
	if got := call(base+"rebuild", `{}`, ""); got != http.StatusUnauthorized {
		t.Fatalf("unauthenticated rebuild: %d", got)
	}
}

func TestMemoryRetrievalErrorsDoNotExposeNativeDetails(t *testing.T) {
	for _, tc := range []struct {
		err  error
		code string
	}{
		{memory.ErrSearchIndexIncomplete, "memory_search_index_incomplete"},
		{memory.ErrSearchUnavailable, "memory_search_unavailable"},
	} {
		w := httptest.NewRecorder()
		memoryRetrievalError(w, fmt.Errorf("%w: private-native-detail", tc.err))
		if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), tc.code) || strings.Contains(w.Body.String(), "private-native-detail") {
			t.Fatalf("response %d: %s", w.Code, w.Body.String())
		}
	}
}

func TestMemoryRetrievalErrorStatuses(t *testing.T) {
	for _, tc := range []struct {
		err    error
		status int
	}{
		{memory.ErrSearchRequest, http.StatusBadRequest},
		{memory.ErrSearchIndexIncomplete, http.StatusServiceUnavailable},
		{memory.ErrSearchUnavailable, http.StatusServiceUnavailable},
		{errors.New("internal detail"), http.StatusInternalServerError},
	} {
		w := httptest.NewRecorder()
		memoryRetrievalError(w, tc.err)
		if w.Code != tc.status || strings.Contains(w.Body.String(), "internal detail") {
			t.Errorf("%v: status=%d body=%q", tc.err, w.Code, w.Body.String())
		}
	}
}

func TestMemoryRetrievalResponseWireBound(t *testing.T) {
	store, _ := taskAPI(t)
	content, kind := "retrieval fixture", "project"
	created, err := memory.Push(t.Context(), store, "tasks", memory.PushSource{}, []memory.PushItem{{Content: &content, MemoryType: &kind}})
	if err != nil {
		t.Fatal(err)
	}
	id := *created.Results[0].GatewayMemoryID
	api := newAPI(store, "task-key")
	request := httptest.NewRequest(http.MethodGet, "/", nil)
	refs := []memory.AccessRef{{Project: "tasks", ID: id}, {Project: "tasks", ID: id}}
	count := func() int64 {
		t.Helper()
		var access storage.GatewayMemoryAccess
		if err := store.WithGatewayMemoryTx(t.Context(), func(tx *storage.GatewayMemoryTx) error {
			var err error
			access, _, err = tx.MemoryAccess(t.Context(), "tasks", id)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return access.Count
	}
	w := httptest.NewRecorder()
	api.writeMemoryRetrievalResponse(w, request, map[string]string{"value": strings.Repeat("x", 5<<20)}, refs)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "reduce the result limit") {
		t.Fatalf("oversized response: status=%d body=%q", w.Code, w.Body.String())
	}
	if got := count(); got != 0 {
		t.Fatalf("oversized response counted %d accesses", got)
	}
	w = httptest.NewRecorder()
	api.writeMemoryRetrievalResponse(w, request, map[string]string{"value": "ok"}, refs)
	if w.Code != http.StatusOK || w.Body.String() != `{"value":"ok"}` {
		t.Fatalf("valid response: status=%d body=%q", w.Code, w.Body.String())
	}
	if got := count(); got != 1 {
		t.Fatalf("accepted duplicate results counted %d accesses", got)
	}
}
