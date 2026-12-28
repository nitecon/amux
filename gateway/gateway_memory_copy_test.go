package gateway

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nitecon/amux/memory"
	"github.com/nitecon/amux/storage"
)

func TestGatewayMemoryCopyRoute(t *testing.T) {
	ctx := t.Context()
	store, err := openGatewayFixture(ctx, filepath.Join(t.TempDir(), "copy.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	for _, ident := range []string{"alpha", "beta"} {
		if err = store.InsertProject(ctx, storage.Project{Ident: ident, ChannelName: ident, Kind: "adhoc"}); err != nil {
			t.Fatal(err)
		}
	}
	mux := http.NewServeMux()
	(&Gateway{store: store}).registerGatewayMemoryCopyRoutes(mux)
	server := httptest.NewServer(mux)
	defer server.Close()
	body, typ := "gateway copy", "user"
	created, err := memory.Push(ctx, store, "alpha", memory.PushSource{}, []memory.PushItem{{Content: &body, MemoryType: &typ}})
	if err != nil {
		t.Fatal(err)
	}
	id := *created.Results[0].GatewayMemoryID
	rev := *created.Results[0].ServerRevision
	post := func(revision int64) *http.Response {
		data := fmt.Sprintf(`{"gateway_memory_id":%q,"target_project":"beta","base_gateway_revision":%d}`, id, revision)
		response, e := http.Post(server.URL+"/v1/projects/alpha/memories/copy", "application/json", strings.NewReader(data))
		if e != nil {
			t.Fatal(e)
		}
		return response
	}
	stale := post(rev + 1)
	stale.Body.Close()
	if stale.StatusCode != http.StatusConflict {
		t.Fatalf("stale: %d", stale.StatusCode)
	}
	response := post(rev)
	defer response.Body.Close()
	var copied memory.CopyResponse
	if response.StatusCode != http.StatusOK || json.NewDecoder(response.Body).Decode(&copied) != nil || len(copied.Items) != 1 {
		t.Fatalf("copy status=%d response=%+v", response.StatusCode, copied)
	}
	if copied.Items[0].GatewayMemoryID == id {
		t.Fatal("copy reused source id")
	}
	source, found := readMovedGatewayMemory(t, store, "alpha", id)
	if !found || source.ServerRevision != rev {
		t.Fatalf("source changed: %+v", source)
	}
	target, found := readMovedGatewayMemory(t, store, "beta", copied.Items[0].GatewayMemoryID)
	if !found || target.Content != body {
		t.Fatalf("target %+v", target)
	}
}
