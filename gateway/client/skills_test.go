package client

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nitecon/amux/gateway"
	"github.com/nitecon/amux/storage"
)

func TestSkillTransportRealGateway(t *testing.T) {
	ctx := t.Context()
	store, err := storage.Open(ctx, filepath.Join(t.TempDir(), "gateway.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	handler, err := gateway.NewHandler(store, "fixture-key")
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(handler)
	defer server.Close()
	defer handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())
	client, err := New(server.URL, "fixture-key", server.Client())
	if err != nil {
		t.Fatal(err)
	}
	unauthorized, err := New(server.URL, "wrong-key", server.Client())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := unauthorized.ListSkills(ctx); err == nil {
		t.Fatal("unauthorized list succeeded")
	}
	for _, tc := range []struct {
		name, kind string
		data       []byte
	}{{"skill", "skill", []byte("binary zip fixture")}, {"command", "command", []byte("command body")}, {"agent", "agent", []byte("agent body")}} {
		if err := client.UploadSkill(ctx, tc.name, tc.kind, tc.data); err != nil {
			t.Fatal(err)
		}
		kind, body, err := client.DownloadSkill(ctx, tc.name)
		if err != nil || kind != tc.kind || string(body) != string(tc.data) {
			t.Fatalf("%s kind=%s body=%q err=%v", tc.name, kind, body, err)
		}
	}
	items, err := client.ListSkills(ctx)
	if err != nil || len(items) != 3 {
		t.Fatalf("items=%v err=%v", items, err)
	}
	if err := client.DeleteSkill(ctx, "command"); err != nil {
		t.Fatal(err)
	}
	items, err = client.ListSkills(ctx)
	if err != nil || len(items) != 2 {
		t.Fatalf("after delete %v %v", items, err)
	}
}
func TestSkillMutationsUncertainWithoutRetryOrBodyLeak(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"name":"secret-fixture"}`)
	}))
	defer server.Close()
	c, err := New(server.URL, "fixture-key", server.Client())
	if err != nil {
		t.Fatal(err)
	}
	err = c.UploadSkill(t.Context(), "name", "command", []byte("body"))
	if err == nil || !strings.Contains(err.Error(), "uncertain") || strings.Contains(err.Error(), "secret-fixture") || calls.Load() != 1 {
		t.Fatalf("err=%v calls=%d", err, calls.Load())
	}
}
func TestSkillTransportUsesEnrolledCertificate(t *testing.T) {
	var peer atomic.Bool
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		peer.Store(r.TLS != nil && len(r.TLS.PeerCertificates) == 1 && r.Header.Get("Authorization") == "")
		body, _ := io.ReadAll(r.Body)
		sum := sha256.Sum256(body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"name":"item","kind":"command","size":%d,"checksum":"%s"}`, len(body), hex.EncodeToString(sum[:]))
	}))
	server.TLS = &tls.Config{MinVersion: tls.VersionTLS12, ClientAuth: tls.RequireAnyClientCert}
	server.StartTLS()
	defer server.Close()
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	c, err := NewEnrolled(server.URL, syntheticEnrolledClientCertificate(t), roots)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.UploadSkill(t.Context(), "item", "command", []byte("body")); err != nil || !peer.Load() {
		t.Fatalf("enrolled upload %v peer=%v", err, peer.Load())
	}
}
