package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/tools"
)

func TestKnowledgeAccessRouteValidationAndAtomicity(t *testing.T) {
	ctx := t.Context()
	store, err := openGatewayFixture(ctx, filepath.Join(t.TempDir(), "gateway.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.InsertProject(ctx, storage.Project{Ident: "alpha", ChannelName: "alpha", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	h, err := NewHandler(store, "key")
	if err != nil {
		t.Fatal(err)
	}
	defer h.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())
	s := httptest.NewServer(h)
	defer s.Close()
	post := func(project, token string, body []byte) int {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.URL+"/v1/projects/"+project+"/knowledge/access", bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		return resp.StatusCode
	}
	for _, tc := range []struct {
		project, token, body string
		want                 int
	}{
		{"alpha", "", `{"resources":["uri"],"increment":true}`, 401},
		{"alpha", "key", `{"resources":["uri"],"increment":true,"extra":1}`, 400},
		{"alpha", "key", `{"resources":["uri"],"increment":true} {}`, 400},
		{"missing", "key", `{"resources":["uri"]}`, 404},
	} {
		if got := post(tc.project, tc.token, []byte(tc.body)); got != tc.want {
			t.Fatalf("%s status=%d want=%d", tc.body, got, tc.want)
		}
	}
	request := tools.KnowledgeAccessRequest{Resources: make([]string, 1000), Increment: true}
	for i := range request.Resources {
		request.Resources[i] = fmt.Sprintf("%04d%s", i, strings.Repeat("\x01", 1000))
	}
	data, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	if got := post("alpha", "key", data); got != http.StatusBadRequest {
		t.Fatalf("oversized response request status=%d", got)
	}
	if err := store.WithGatewayMemoryTx(ctx, func(tx *storage.GatewayMemoryTx) error {
		for _, uri := range []string{"uri", request.Resources[0]} {
			if _, found, err := tx.KnowledgeAccess(ctx, "alpha", uri); err != nil || found {
				t.Fatalf("unexpected write %q found=%v err=%v", uri, found, err)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	first := []byte(`{"imports":[{"resource_uri":"uri","source_namespace":"source","source_resource_id":"id","access_count":4}]}`)
	decreased := []byte(`{"imports":[{"resource_uri":"uri","source_namespace":"source","source_resource_id":"id","access_count":3}]}`)
	if got := post("alpha", "key", first); got != http.StatusOK {
		t.Fatalf("import status=%d", got)
	}
	if got := post("alpha", "key", decreased); got != http.StatusConflict {
		t.Fatalf("decreased count status=%d", got)
	}
	if err := store.WithGatewayMemoryTx(ctx, func(tx *storage.GatewayMemoryTx) error {
		v, found, err := tx.KnowledgeAccess(ctx, "alpha", "uri")
		if err != nil || !found || v.Count != 4 {
			t.Fatalf("conflict changed access=%+v found=%v err=%v", v, found, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
