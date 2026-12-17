package mcp

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	gatewayclient "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/tools"
	"github.com/nitecon/amux/worker"
	"github.com/nitecon/amux/worker/identity/agent"
)

func TestPatternPublishLookupErrorsDoNotWrite(t *testing.T) {
	for _, status := range []int{404, 401, 503} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			var writes atomic.Int32
			host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet {
					w.WriteHeader(status)
					return
				}
				writes.Add(1)
				_, _ = fmt.Fprint(w, `{"id":"one","slug":"new","author":"aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"}`)
			}))
			defer host.Close()
			c, err := gatewayclient.New(host.URL, "key", nil)
			if err != nil {
				t.Fatal(err)
			}
			dir := t.TempDir()
			if err = os.WriteFile(filepath.Join(dir, "one.json"), []byte(`{"title":"New","slug":"new","body":"text"}`), 0600); err != nil {
				t.Fatal(err)
			}
			actor := agent.Origin{SessionID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", InstanceID: "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb", Provider: "codex", OS: "linux"}
			result, err := tools.PublishPatterns(context.Background(), boundPatternGateway{c, worker.HandoffBinding{Owner: actor}}, dir, "one.json", tools.PatternOverrides{})
			if status == 404 {
				if err != nil || writes.Load() != 1 || result.Created != 1 {
					t.Fatalf("404 result=%+v writes=%d err=%v", result, writes.Load(), err)
				}
			} else if err == nil || writes.Load() != 0 {
				t.Fatalf("%d result=%+v writes=%d err=%v", status, result, writes.Load(), err)
			}
		})
	}
}
