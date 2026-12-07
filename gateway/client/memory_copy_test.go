package client

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nitecon/amux/memory"
)

func TestCopyMemoryPreviewAndUncertainReceipt(t *testing.T) {
	const id = "a36b4afa-be55-4436-8449-a9bb94df2372"
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Method != "POST" || r.URL.Path != "/v1/projects/alpha/memories/copy" || r.Header.Get("Authorization") != "Bearer key" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		if calls == 1 {
			fmt.Fprintf(w, `{"source_project":"alpha","project_ident":"beta","dry_run":true,"count":1,"items":[{"source_id":%q}]}`, id)
		} else {
			fmt.Fprint(w, `{"source_project":"alpha","project_ident":"beta","dry_run":false,"count":1,"items":[{}]}`)
		}
	}))
	defer server.Close()
	c, err := New(server.URL, "key", nil)
	if err != nil {
		t.Fatal(err)
	}
	request := memory.CopyRequest{GatewayMemoryID: id, TargetProject: "beta", BaseRevision: 1, DryRun: true}
	preview, err := c.CopyMemory(context.Background(), "alpha", request)
	if err != nil || !preview.DryRun || preview.Count != 1 {
		t.Fatalf("preview %+v %v", preview, err)
	}
	request.DryRun = false
	_, err = c.CopyMemory(context.Background(), "alpha", request)
	if err == nil || !strings.Contains(err.Error(), "outcome uncertain") || calls != 2 {
		t.Fatalf("invalid receipt err=%v requests=%d", err, calls)
	}
	request.GatewayMemoryID = "invalid"
	_, err = c.CopyMemory(context.Background(), "alpha", request)
	if err == nil || calls != 2 {
		t.Fatalf("invalid input err=%v requests=%d", err, calls)
	}
}
