package client

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nitecon/amux/memory"
)

func TestImportCurrentMemoriesRejectsUncertainReceiptWithoutRetry(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		_, _ = w.Write([]byte(`{"project_ident":"tasks","server_revision":1,"results":[{"legacy_id":"bad","action":"created"}],"private":"secret"}`))
	}))
	defer server.Close()
	c, err := New(server.URL, "fixture", server.Client())
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.ImportCurrentMemories(t.Context(), "tasks", memory.ImportCurrentRequest{Memories: []memory.ImportCurrentItem{{LegacyID: "source"}}})
	if err == nil || !strings.Contains(err.Error(), "uncertain") || strings.Contains(err.Error(), "secret") || requests != 1 {
		t.Fatalf("err=%v requests=%d", err, requests)
	}
}
