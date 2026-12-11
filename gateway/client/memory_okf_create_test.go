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

func TestCreateMemoryOKFPreviewAndUncertainReceipt(t *testing.T) {
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Method != "POST" || r.URL.Path != "/v1/projects/alpha/memories/okf-create" || r.Header.Get("Authorization") != "Bearer key" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		if calls == 1 {
			fmt.Fprint(w, `{"semantic_revision":1,"created":true,"dry_run":true}`)
		} else {
			fmt.Fprint(w, `{"semantic_revision":1,"created":true,"dry_run":false}`)
		}
	}))
	defer server.Close()
	c, err := New(server.URL, "key", nil)
	if err != nil {
		t.Fatal(err)
	}
	request := memory.OKFCreateRequest{Document: "---\ntype: Decision\n---\nbody", DryRun: true}
	preview, err := c.CreateMemoryOKF(context.Background(), "alpha", request)
	if err != nil || !preview.DryRun || preview.GatewayMemoryID != "" {
		t.Fatalf("preview %+v %v", preview, err)
	}
	request.DryRun = false
	_, err = c.CreateMemoryOKF(context.Background(), "alpha", request)
	if err == nil || !strings.Contains(err.Error(), "uncertain") || calls != 2 {
		t.Fatalf("err=%v calls=%d", err, calls)
	}
}
