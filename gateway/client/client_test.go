package client

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/nitecon/amux/memory"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/testfixture"
	"github.com/nitecon/amux/worker/identity/agent"
)

var openGatewayClientFixture = testfixture.CloneDatabase(storage.Open)

func TestGatewayClientRejectsUnsafeOriginsAndRedirects(t *testing.T) {
	for _, endpoint := range []string{"http://example.com", "https://user:password@example.com", "https://example.com/path", "https://example.com/?token=secret", "https://example.com/#fragment", "file:///tmp/state"} {
		if _, err := New(endpoint, "secret", nil); err == nil {
			t.Fatalf("unsafe endpoint accepted: %s", endpoint)
		}
	}
	if _, err := New("https://example.com/", "secret", nil); err != nil {
		t.Fatalf("root path rejected: %v", err)
	}
	if _, err := New("http://127.0.0.1:7913", "secret\r\nInjected: header", nil); err == nil {
		t.Fatal("invalid credential accepted")
	}
	var forwarded atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { forwarded.Add(1); w.WriteHeader(200) }))
	defer target.Close()
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
	}))
	defer source.Close()
	client, err := New(source.URL, "secret", nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.Conversation(context.Background(), "demo", "id")
	var response *HTTPError
	if !errors.As(err, &response) || response.Status != 307 || forwarded.Load() != 0 {
		t.Fatalf("redirect followed: %v; forwarded=%d", err, forwarded.Load())
	}
}
func TestGatewayErrorsExcludeResponsePayloadAndCredential(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(503)
		w.Write([]byte("secret-key and private tool payload"))
	}))
	defer srv.Close()
	client, err := New(srv.URL, "secret-key", nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.Conversation(context.Background(), "demo", "id")
	if err == nil || !Retryable(err) || strings.Contains(err.Error(), "secret") || strings.Contains(err.Error(), "payload") {
		t.Fatalf("unsafe error: %v", err)
	}
}

func TestWithCallerAttachesTheBoundOriginToUnattributedCalls(t *testing.T) {
	origin := agent.Origin{SessionID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", InstanceID: "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb", Provider: "claude", OS: "linux"}
	var sessions []string
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		session := r.Header.Get("X-Agent-Session-Id")
		if session != "" && (r.Header.Get("X-Agent-Instance-Id") != origin.InstanceID || r.Header.Get("X-Agent-Provider") != "claude" || r.Header.Get("X-Agent-OS") != "linux") {
			t.Errorf("incomplete origin: %v", r.Header)
		}
		sessions = append(sessions, session+r.Header.Get("X-Agent-Conversation-Id"))
		switch r.URL.Path {
		case "/v1/patterns":
			if want := map[bool]string{true: "cccccccc-cccc-4ccc-8ccc-cccccccccccc"}[session != ""]; r.Header.Get("X-Agent-Conversation-Id") != want {
				t.Errorf("pattern conversation = %q, want %q", r.Header.Get("X-Agent-Conversation-Id"), want)
			}
			author := "user"
			if id := r.Header.Get("X-Agent-Id"); id != "" {
				author = id
			}
			_, _ = fmt.Fprintf(w, `{"id":"p1","slug":"p","author":%q}`, author)
		default:
			_, _ = fmt.Fprint(w, `{"memories":[]}`)
		}
	}))
	defer host.Close()
	plain, err := New(host.URL, "key", nil)
	if err != nil {
		t.Fatal(err)
	}
	bound := plain.WithCaller(&origin, "cccccccc-cccc-4ccc-8ccc-cccccccccccc")
	ctx := context.Background()
	for _, client := range []*Client{plain, bound, plain.WithCaller(nil, ""), plain.WithCaller(&agent.Origin{SessionID: "incomplete"}, "ignored")} {
		if _, err := client.SearchMemories(ctx, "demo", memory.SearchFilters{}); err != nil {
			t.Fatal(err)
		}
	}
	if fmt.Sprint(sessions) != fmt.Sprint([]string{"", origin.SessionID + "cccccccc-cccc-4ccc-8ccc-cccccccccccc", "", ""}) {
		t.Fatalf("sessions=%q", sessions)
	}
	created, err := bound.CreateStandalonePattern(ctx, PatternCreate{Title: "P", Body: "one"}, nil)
	if err != nil || created.Author != origin.SessionID {
		t.Fatalf("bound publish=%+v %v", created, err)
	}
	if created, err = plain.CreateStandalonePattern(ctx, PatternCreate{Title: "P", Body: "one"}, nil); err != nil || created.Author != "user" {
		t.Fatalf("human publish=%+v %v", created, err)
	}
}

func TestNewEnrolledUsesPinnedTLSForHTTPAndWebSocket(t *testing.T) {
	var redirect atomic.Bool
	var redirected atomic.Int32
	var sawPeer atomic.Bool
	var sawBearer atomic.Bool
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { redirected.Add(1) }))
	defer target.Close()
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS != nil && len(r.TLS.PeerCertificates) == 1 {
			sawPeer.Store(true)
		}
		if r.Header.Get("Authorization") != "" {
			sawBearer.Store(true)
		}
		if redirect.Load() && r.URL.Path == "/v1/projects" {
			http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
			return
		}
		if r.TLS == nil || len(r.TLS.PeerCertificates) != 1 || r.Header.Get("Authorization") != "" {
			http.Error(w, "missing certificate or bearer was added", http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/v1/projects":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte("[]"))
		case "/v1/navigation/stream":
			conn, err := websocket.Accept(w, r, nil)
			if err != nil {
				return
			}
			defer conn.CloseNow()
			_ = wsjson.Write(r.Context(), conn, map[string]any{"type": "ready", "version": 1})
		default:
			http.NotFound(w, r)
		}
	})
	srv := httptest.NewUnstartedServer(handler)
	srv.TLS = &tls.Config{MinVersion: tls.VersionTLS12, ClientAuth: tls.RequireAnyClientCert}
	srv.StartTLS()
	defer srv.Close()

	clientCertificate := syntheticEnrolledClientCertificate(t)
	roots := x509.NewCertPool()
	roots.AddCert(srv.Certificate())
	client, err := NewEnrolled(srv.URL, clientCertificate, roots)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.Projects(context.Background()); err != nil {
		t.Fatalf("certificate-authenticated HTTP request failed: %v (peer=%v bearer=%v)", err, sawPeer.Load(), sawBearer.Load())
	}
	stop := errors.New("stop after first WebSocket frame")
	err = client.WatchNavigation(context.Background(), func() error { return stop })
	if !errors.Is(err, stop) {
		t.Fatalf("certificate-authenticated WebSocket failed: %v", err)
	}
	redirect.Store(true)
	_, err = client.Projects(context.Background())
	var response *HTTPError
	if !errors.As(err, &response) || response.Status != http.StatusTemporaryRedirect || redirected.Load() != 0 {
		t.Fatalf("enrolled request followed redirect: err=%v target hits=%d", err, redirected.Load())
	}
}

func TestNewEnrolledRequiresHTTPSAndCredentials(t *testing.T) {
	certificate := syntheticEnrolledClientCertificate(t)
	roots := x509.NewCertPool()
	for _, endpoint := range []string{"http://localhost:1234", "http://127.0.0.1:1234"} {
		if _, err := NewEnrolled(endpoint, certificate, roots); err == nil {
			t.Fatalf("unencrypted enrolled endpoint accepted: %s", endpoint)
		}
	}
	if _, err := NewEnrolled("https://localhost:1234", tls.Certificate{}, roots); err == nil {
		t.Fatal("missing client certificate accepted")
	}
	if _, err := NewEnrolled("https://localhost:1234", certificate, nil); err == nil {
		t.Fatal("missing pinned trust roots accepted")
	}
}

func syntheticEnrolledClientCertificate(t *testing.T) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	template := &x509.Certificate{
		SerialNumber: big.NewInt(42), Subject: pkix.Name{CommonName: "enrolled-fixture"},
		NotBefore: now.Add(-time.Minute), NotAfter: now.Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

func TestHTTPErrorNamesTheRequestAndTheGatewayCode(t *testing.T) {
	tests := []struct {
		name string
		err  HTTPError
		want string
	}{
		{name: "status only", err: HTTPError{Status: 502}, want: "gateway request failed (HTTP 502)"},
		{name: "request", err: HTTPError{Status: 409, Request: "POST /v1/projects/amux/task-targets"}, want: "gateway request failed (HTTP 409) POST /v1/projects/amux/task-targets"},
		{name: "request and code", err: HTTPError{Status: 409, Request: "POST /v1/projects/amux/task-targets", Code: "agent_instance_retired"}, want: "gateway request failed (HTTP 409) POST /v1/projects/amux/task-targets: agent_instance_retired"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.err.Error(); got != tt.want {
				t.Errorf("Error()\n Recv: %#v\n Want %#v", got, tt.want)
			}
		})
	}
}

func TestServerVersionReadsTheGatewayRelease(t *testing.T) {
	tests := []struct {
		name    string
		status  int
		body    string
		want    string
		wantErr bool
	}{
		{name: "gateway reports its release", status: http.StatusOK, body: `{"version":"0.18.8"}`, want: "0.18.8"},
		{name: "older gateway has no version route", status: http.StatusNotFound, body: `{"error":"not found"}`, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/v1/server/version" {
					t.Errorf("path\n Recv: %#v\n Want %#v", r.URL.Path, "/v1/server/version")
				}
				w.WriteHeader(tt.status)
				w.Write([]byte(tt.body))
			}))
			defer host.Close()
			client, err := New(host.URL, "secret", nil)
			if err != nil {
				t.Fatal(err)
			}
			got, err := client.ServerVersion(context.Background())
			if got != tt.want || (err != nil) != tt.wantErr {
				t.Errorf("ServerVersion()\n Recv: %#v, %v\n Want %#v, error %v", got, err, tt.want, tt.wantErr)
			}
		})
	}
}
