package gateway

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/nitecon/amux/storage"
)

func TestPresenceRejectsMalformedSnapshots(t *testing.T) {
	s, err := openGatewayFixture(context.Background(), filepath.Join(t.TempDir(), "presence.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	h, err := NewHandler(s, "key")
	if err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{`null`, `[]`, `{}`, `{"source":"host","sequence":1,"agents":[],"unknown":true}`, `{"source":"host","sequence":1,"agents":[]} {}`, strings.Repeat(" ", 1<<20) + `{}`} {
		r := httptest.NewRequest("POST", "/v1/worker-presence", strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer key")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != 400 {
			t.Fatalf("malformed snapshot status=%d body=%s", w.Code, w.Body.String())
		}
	}
}

func TestWorkerPresencePrincipalComesFromServerAuthentication(t *testing.T) {
	s, err := openGatewayFixture(context.Background(), filepath.Join(t.TempDir(), "presence-principal.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	h, err := NewHandler(s, "key")
	if err != nil {
		t.Fatal(err)
	}
	spoofed := httptest.NewRequest("POST", "/v1/worker-presence", strings.NewReader(`{"source":"api-source","sequence":1,"principal":"spoofed","agents":[]}`))
	spoofed.Header.Set("Authorization", "Bearer key")
	spoofed.Header.Set("X-Authenticated-Principal", "header-principal")
	spoofedResult := httptest.NewRecorder()
	h.ServeHTTP(spoofedResult, spoofed)
	if spoofedResult.Code != 400 {
		t.Fatalf("body principal accepted: status=%d body=%s", spoofedResult.Code, spoofedResult.Body.String())
	}
	for i, headerPrincipal := range []string{"first-untrusted-header", "second-untrusted-header"} {
		sequence := []string{"1", "2"}[i]
		body := `{"source":"api-source","sequence":` + sequence + `,"agents":[]}`
		req := httptest.NewRequest("POST", "/v1/worker-presence", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer key")
		req.Header.Set("X-Authenticated-Principal", headerPrincipal)
		req.Header.Set("X-Gateway-User", headerPrincipal)
		req.Header.Set("X-Gateway-User-Role", "admin")
		result := httptest.NewRecorder()
		h.ServeHTTP(result, req)
		if result.Code != 200 {
			t.Fatalf("server principal changed with untrusted header %q: status=%d body=%s", headerPrincipal, result.Code, result.Body.String())
		}
	}
}

func TestPresenceSummaryRoute(t *testing.T) {
	ctx := context.Background()
	s, err := openGatewayFixture(ctx, filepath.Join(t.TempDir(), "presence-summary.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	handler, err := NewHandler(s, "key")
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("GET", "/v1/presence/summary", nil)
	req.Header.Set("Authorization", "Bearer key")
	res := httptest.NewRecorder()
	handler.ServeHTTP(res, req)
	if res.Code != 200 {
		t.Fatalf("summary status=%d body=%s", res.Code, res.Body.String())
	}
	var got map[string]any
	if err := json.Unmarshal(res.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"machines": float64(0), "os": []any{}, "agents": float64(0), "active": float64(0), "idle": float64(0), "gateway_version": "source"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("summary=%v want=%v", got, want)
	}
	req = httptest.NewRequest("GET", "/v1/presence/summary?hostname=local-machine", nil)
	req.Header.Set("Authorization", "Bearer key")
	res = httptest.NewRecorder()
	handler.ServeHTTP(res, req)
	var summary storage.PresenceSummary
	if res.Code != 200 || json.Unmarshal(res.Body.Bytes(), &summary) != nil || summary.ThisMachine == nil || *summary.ThisMachine != (storage.MachineAgentCounts{}) {
		t.Fatalf("summary with hostname status=%d body=%s", res.Code, res.Body)
	}
}
