package gateway

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nitecon/amux/memory"
)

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
	w := httptest.NewRecorder()
	writeMemoryRetrievalResponse(w, map[string]string{"value": strings.Repeat("x", 5<<20)})
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "reduce the result limit") {
		t.Fatalf("oversized response: status=%d body=%q", w.Code, w.Body.String())
	}
	w = httptest.NewRecorder()
	writeMemoryRetrievalResponse(w, map[string]string{"value": "ok"})
	if w.Code != http.StatusOK || w.Body.String() != `{"value":"ok"}` {
		t.Fatalf("valid response: status=%d body=%q", w.Code, w.Body.String())
	}
}
