package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/nitecon/amux/config"
	"github.com/nitecon/amux/memory"
)

func TestMemoryRetrievalCommandsUseExplicitGatewayScope(t *testing.T) {
	t.Setenv("AMUX_GATEWAY_PROJECT", "")
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("AMUX_MEMORY_SEARCH_TEST_KEY", "search-secret")
	var mu sync.Mutex
	var requests []string
	var retrievals []memory.RetrievalRequest
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer search-secret" {
			t.Errorf("missing bearer authorization")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		mu.Lock()
		requests = append(requests, r.URL.Path)
		mu.Unlock()
		if r.Method != http.MethodPost {
			t.Errorf("method %s", r.Method)
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/projects/demo/memories/search":
			var request memory.RetrievalRequest
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				t.Error(err)
			}
			if request.Query == "blue whale" && (request.Limit != 7 || request.ConceptType != "Concept" || request.Tag != "sea" || request.Rerank == nil || *request.Rerank || request.OnlyProject != "demo" || !request.NoProjectBoost || request.GraphDepth == nil || *request.GraphDepth != 2) {
				t.Errorf("request: %+v", request)
			} else if request.Query == "defaults" && (request.Limit != 10 || request.Rerank != nil || request.OnlyProject != "" || request.NoProjectBoost || (request.GraphDepth != nil && *request.GraphDepth != 0)) {
				t.Errorf("request: %+v", request)
			} else if (request.Query == "context-defaults" || request.Query == "context-zero") && request.Limit != 5 {
				t.Errorf("context default request: %+v", request)
			} else if request.Query == "context-override" && request.Limit != 8 {
				t.Errorf("request: %+v", request)
			}
			mu.Lock()
			retrievals = append(retrievals, request)
			mu.Unlock()
			_, _ = w.Write([]byte(`{"project_ident":"demo","model_identity":"fixture","results":[]}`))
		case "/v1/projects/__global__/memories/rebuild":
			_, _ = w.Write([]byte(`{"project_ident":"__global__","indexed":0,"skipped":0,"conflicts":0}`))
		default:
			t.Errorf("unexpected route %q", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer host.Close()
	path, err := config.DefaultClientPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := config.SaveClient(path, config.Client{GatewayEndpoint: host.URL, APIKeyEnv: "AMUX_MEMORY_SEARCH_TEST_KEY"}); err != nil {
		t.Fatal(err)
	}
	output, err := runMemoryCLI(t.Context(), "memory", "search", "--project", "demo", "--limit", "7", "--concept-type", "Concept", "--tag", "sea", "--rerank=false", "--only", "demo", "--no-project-boost", "--graph-depth", "2", "blue whale")
	if err != nil || !strings.Contains(output, `"project_ident":"demo"`) {
		t.Fatalf("search output=%q err=%v", output, err)
	}
	if output, err = runMemoryCLI(t.Context(), "memory", "search", "--project", "demo", "defaults"); err != nil || !strings.Contains(output, `"project_ident":"demo"`) {
		t.Fatalf("default search output=%q err=%v", output, err)
	}
	if output, err = runMemoryCLI(t.Context(), "memory", "context", "--project", "demo", "--graph-depth", "0", "context-defaults"); err != nil {
		t.Fatalf("context options output=%q err=%v", output, err)
	}
	if output, err = runMemoryCLI(t.Context(), "memory", "context", "--project", "demo", "--limit", "8", "context-override"); err != nil {
		t.Fatalf("context limit override output=%q err=%v", output, err)
	}
	if output, err = runMemoryCLI(t.Context(), "memory", "context", "--project", "demo", "--limit", "0", "context-zero"); err != nil {
		t.Fatalf("context zero limit output=%q err=%v", output, err)
	}
	output, err = runMemoryCLI(t.Context(), "memory", "rebuild-search", "--scope", "global")
	if err != nil || !strings.Contains(output, `"project_ident":"__global__"`) {
		t.Fatalf("rebuild output=%q err=%v", output, err)
	}
	for _, args := range [][]string{{"memory", "search", "--project", "demo", "--limit", "101", "query"}, {"memory", "search", "--project", "demo", "--graph-depth", "-1", "query"}, {"memory", "search", "--project", "demo"}, {"memory", "search", "query"}, {"memory", "rebuild-search", "--project", "demo", "extra"}} {
		if output, err := runMemoryCLI(t.Context(), args...); err == nil || output != "" {
			t.Fatalf("args %v output=%q err=%v", args, output, err)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(requests) != 6 || len(retrievals) != 5 || retrievals[2].GraphDepth == nil || *retrievals[2].GraphDepth != 0 || retrievals[2].Limit != 5 || retrievals[3].Limit != 8 || retrievals[4].Limit != 5 {
		t.Fatalf("invalid invocations made requests: %v", requests)
	}
}
