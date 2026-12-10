package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/nitecon/amux/config"
	"github.com/nitecon/amux/memory"
	"github.com/urfave/cli/v3"
)

func TestMemoryContextUsesSharedRetrievalAndPropagatesErrors(t *testing.T) {
	t.Setenv("AMUX_GATEWAY_PROJECT", "")
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("AMUX_CONTEXT_KEY", "context-key")
	var calls int
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Method != http.MethodPost || r.Header.Get("Authorization") != "Bearer context-key" {
			t.Errorf("request %s auth=%q", r.Method, r.Header.Get("Authorization"))
		}
		var request memory.RetrievalRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
		}
		if request.Query == "fail" {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"code":"memory_search_unavailable"}`))
			return
		}
		if r.URL.Path == "/v1/projects/demo/memories/search" {
			if request.Query != "context query" || request.Limit != 7 || request.ConceptType != "Guide" || request.Tag != "exact" || request.Rerank == nil || *request.Rerank {
				t.Errorf("request=%+v", request)
			}
			_, _ = w.Write([]byte(`{"project_ident":"demo","results":[{"memory":{"project_ident":"demo","content":"local"}},{"memory":{"project_ident":"__global__","content":"global"}},{"memory":{"project_ident":"elsewhere","content":"prior"}}]}`))
			return
		}
		if r.URL.Path == "/v1/projects/__global__/memories/search" {
			_, _ = w.Write([]byte(`{"project_ident":"__global__","results":[{"memory":{"project_ident":"__global__","content":"global"}}]}`))
			return
		}
		t.Errorf("unexpected path %s", r.URL.Path)
		w.WriteHeader(http.StatusNotFound)
	}))
	defer host.Close()
	path, err := config.DefaultClientPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := config.SaveClient(path, config.Client{GatewayEndpoint: host.URL, APIKeyEnv: "AMUX_CONTEXT_KEY"}); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) (string, error) {
		t.Helper()
		var out bytes.Buffer
		command := &cli.Command{Name: "memory", Writer: &out, ErrWriter: &bytes.Buffer{}, Commands: []*cli.Command{memoryContextCommand()}}
		err := command.Run(t.Context(), append([]string{"memory", "context"}, args...))
		return out.String(), err
	}
	out, err := run("--project", "demo", "--limit", "7", "--concept-type", "Guide", "--tag", "exact", "--rerank=false", "context query")
	want := "[bound project: demo] local\n[global: __global__] global\n[prior art: elsewhere] prior\n"
	if err != nil || out != want {
		t.Fatalf("context=%q err=%v", out, err)
	}
	out, err = run("--scope", "global", "query")
	if err != nil || out != "[global: __global__] global\n" {
		t.Fatalf("global=%q err=%v", out, err)
	}
	out, err = run("--project", "demo", "fail")
	if !errors.Is(err, memory.ErrSearchUnavailable) || out != "" {
		t.Fatalf("failure=%q err=%v", out, err)
	}
	before := calls
	for _, args := range [][]string{{"--project", "demo", "--limit", "101", "query"}, {"--project", "demo"}, {"query"}} {
		if out, err := run(args...); err == nil || out != "" {
			t.Fatalf("invalid %v=%q %v", args, out, err)
		}
	}
	if calls != before {
		t.Fatalf("invalid requests reached gateway: %d -> %d", before, calls)
	}
}
