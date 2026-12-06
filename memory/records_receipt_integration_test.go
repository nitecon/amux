package memory_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	gatewayclient "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/memory"
)

func TestCurrentMemoryRejectsMalformedPushReceiptsWithoutRetry(t *testing.T) {
	const (
		project = "fixture"
		current = "00000000-0000-4000-8000-000000000001"
		other   = "00000000-0000-4000-8000-000000000002"
		hash    = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	)
	for _, tc := range []struct {
		name      string
		receipt   string
		operation string
		wantError string
		wantPulls int
	}{
		{name: "store missing id", receipt: `{"action":"created","server_revision":1,"content_hash":"` + hash + `"}`, operation: "store", wantError: "missing its gateway memory ID"},
		{name: "store missing revision", receipt: `{"action":"created","gateway_memory_id":"` + current + `","content_hash":"` + hash + `"}`, operation: "store", wantError: "missing a positive server revision"},
		{name: "store malformed hash", receipt: `{"action":"created","gateway_memory_id":"` + current + `","server_revision":1,"content_hash":"bad"}`, operation: "store", wantError: "invalid content hash"},
		{name: "update mismatched id", receipt: `{"action":"updated","gateway_memory_id":"` + other + `","server_revision":2,"content_hash":"` + hash + `"}`, operation: "update", wantError: "does not match the requested memory", wantPulls: 1},
		{name: "forget mismatched id", receipt: `{"action":"tombstoned","gateway_memory_id":"` + other + `","server_revision":2,"content_hash":"` + hash + `"}`, operation: "forget", wantError: "does not match the requested memory", wantPulls: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			postCount, pullCount := 0, 0
			host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/v1/projects/fixture/memories/pull":
					pullCount++
					w.Header().Set("Content-Type", "application/json")
					_, _ = fmt.Fprintf(w, `{"project_ident":"fixture","server_revision":1,"since_revision":0,"next_since_revision":0,"has_more":false,"memories":[{"gateway_memory_id":"%s","project_ident":"fixture","server_revision":1,"content":"original content","memory_type":"user","tags":[],"content_hash":"%s","created_at":1,"updated_at":1}],"tombstones":[],"conflicts":[]}`, current, hash)
				case "/v1/projects/fixture/memories/push":
					postCount++
					w.Header().Set("Content-Type", "application/json")
					_, _ = fmt.Fprintf(w, `{"project_ident":"fixture","results":[%s]}`, tc.receipt)
				default:
					http.NotFound(w, r)
				}
			}))
			defer host.Close()
			client, err := gatewayclient.New(host.URL, "fixture-key", host.Client())
			if err != nil {
				t.Fatal(err)
			}
			ctx := t.Context()
			var mutationErr error
			switch tc.operation {
			case "store":
				_, mutationErr = memory.StoreCurrent(ctx, client, project, "new content", "user", nil)
			case "update":
				content := "updated content"
				_, mutationErr = memory.UpdateCurrent(ctx, client, project, current, &content, nil, nil)
			case "forget":
				_, mutationErr = memory.ForgetCurrent(ctx, client, project, current)
			}
			if mutationErr == nil || !strings.Contains(mutationErr.Error(), tc.wantError) {
				t.Fatalf("mutation error=%v, want substring %q", mutationErr, tc.wantError)
			}
			if postCount != 1 || pullCount != tc.wantPulls {
				t.Fatalf("HTTP calls: push=%d pull=%d, want push=1 pull=%d", postCount, pullCount, tc.wantPulls)
			}
		})
	}
}
