package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nitecon/amux/auth"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/tools"
)

func TestCodeIndexSnapshotsAreScopedToAuthenticatedOwner(t *testing.T) {
	ctx := context.Background()
	repository := "github.com/example/scoped"
	checkout := t.TempDir()
	runGit := func(args ...string) {
		t.Helper()
		command := exec.CommandContext(ctx, "git", append([]string{"-C", checkout}, args...)...)
		command.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_AUTHOR_NAME=Fixture", "GIT_AUTHOR_EMAIL=fixture@example.test", "GIT_COMMITTER_NAME=Fixture", "GIT_COMMITTER_EMAIL=fixture@example.test")
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v (%s)", args, err, output)
		}
	}
	runGit("init", "--initial-branch=main")
	runGit("remote", "add", "origin", "git@github.com:example/scoped.git")
	file := filepath.Join(checkout, "code.go")
	if err := os.WriteFile(file, []byte("package fixture\nfunc MachineA() {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	runGit("add", ".")
	runGit("commit", "-m", "initial")
	first, err := tools.BuildIndex(ctx, "scoped", checkout)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("package fixture\nfunc MachineB() {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	second, err := tools.BuildIndex(ctx, "scoped", checkout)
	if err != nil {
		t.Fatal(err)
	}
	if first.CheckoutID != second.CheckoutID || first.ContentFingerprint == second.ContentFingerprint {
		t.Fatalf("fixture does not model colliding checkout identities: first=%+v second=%+v", first, second)
	}

	store, err := storage.Open(ctx, filepath.Join(t.TempDir(), "gateway.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.InsertProject(ctx, storage.Project{Ident: "scoped", ChannelName: "scoped", Kind: "repo", CanonicalRemote: &repository}); err != nil {
		t.Fatal(err)
	}
	api := &Gateway{store: store}
	mux := http.NewServeMux()
	api.registerCodeIndexRoutes(mux)
	path := "/v1/projects/scoped/tools/indexes/" + first.CheckoutID
	request := func(method, machine string, body string, extraHeader string) *httptest.ResponseRecorder {
		t.Helper()
		requestContext := auth.WithPrincipal(ctx, machine)
		requestContext = auth.WithEnrolledMachine(requestContext, machine)
		req := httptest.NewRequestWithContext(requestContext, method, path, strings.NewReader(body))
		if extraHeader != "" {
			req.Header.Set("X-Owner-Scope", extraHeader)
		}
		response := httptest.NewRecorder()
		mux.ServeHTTP(response, req)
		return response
	}
	put := func(machine string, index *storage.CodeIndex, extraHeader string) *httptest.ResponseRecorder {
		t.Helper()
		body, err := json.Marshal(index)
		if err != nil {
			t.Fatal(err)
		}
		return request(http.MethodPut, machine, string(body), extraHeader)
	}
	if response := put("machine-a", first, "machine-b"); response.Code != http.StatusNoContent {
		t.Fatalf("save machine A index: %d %s", response.Code, response.Body.String())
	}
	if response := put("machine-b", second, ""); response.Code != http.StatusNoContent {
		t.Fatalf("save machine B index: %d %s", response.Code, response.Body.String())
	}
	get := func(machine string) storage.CodeIndex {
		t.Helper()
		response := request(http.MethodGet, machine, "", "")
		if response.Code != http.StatusOK {
			t.Fatalf("get machine %s index: %d %s", machine, response.Code, response.Body.String())
		}
		if strings.Contains(response.Body.String(), "owner_scope") {
			t.Fatalf("owner scope leaked on wire: %s", response.Body.String())
		}
		var got storage.CodeIndex
		if err := json.Unmarshal(response.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		return got
	}
	if got := get("machine-a"); got.ContentFingerprint != first.ContentFingerprint || got.Files[0].Symbols == nil {
		t.Fatalf("machine A received another snapshot: %+v", got)
	}
	if got := get("machine-b"); got.ContentFingerprint != second.ContentFingerprint {
		t.Fatalf("machine B received another snapshot: %+v", got)
	}
	spoof := `{"project_ident":"scoped","owner_scope":"machine-b"}`
	if response := request(http.MethodPut, "machine-a", spoof, ""); response.Code != http.StatusBadRequest {
		t.Fatalf("caller-supplied owner scope was accepted: %d %s", response.Code, response.Body.String())
	}
	if got := get("machine-a"); got.ContentFingerprint != first.ContentFingerprint {
		t.Fatalf("scope spoof changed machine A snapshot: %+v", got)
	}
	if response := request(http.MethodDelete, "machine-a", "", ""); response.Code != http.StatusNoContent {
		t.Fatalf("delete machine A index: %d %s", response.Code, response.Body.String())
	}
	if response := request(http.MethodGet, "machine-a", "", ""); response.Code != http.StatusOK || strings.TrimSpace(response.Body.String()) != "null" {
		t.Fatalf("machine A snapshot remained after delete: %d %s", response.Code, response.Body.String())
	}
	if got := get("machine-b"); got.ContentFingerprint != second.ContentFingerprint {
		t.Fatalf("deleting machine A changed machine B snapshot: %+v", got)
	}
}

type localCodeIndexWriter struct{}

func (localCodeIndexWriter) Projects(context.Context) ([]storage.ProjectOverview, error) {
	return []storage.ProjectOverview{{Project: storage.Project{Ident: "local", Kind: "adhoc"}}}, nil
}
func (localCodeIndexWriter) SaveCodeIndex(context.Context, storage.CodeIndex) error { return nil }

func TestLocalCodeIndexRequiresAdhocBindingAndOwner(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "local.go"), []byte("package fixture\nfunc Local() {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	index, err := tools.Index(ctx, localCodeIndexWriter{}, "local", dir)
	if err != nil {
		t.Fatal(err)
	}
	store, err := storage.Open(ctx, filepath.Join(t.TempDir(), "gateway.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	remote := "github.com/example/repo"
	empty := ""
	for _, project := range []storage.Project{{Ident: "local", ChannelName: "local", Kind: "adhoc"}, {Ident: "repo", ChannelName: "repo", Kind: "repo", CanonicalRemote: &remote}, {Ident: "other", ChannelName: "other", Kind: "adhoc"}, {Ident: "invalid-binding", ChannelName: "invalid-binding", Kind: "repo", CanonicalRemote: &empty}} {
		if err := store.InsertProject(ctx, project); err != nil {
			t.Fatal(err)
		}
	}
	api := &Gateway{store: store}
	mux := http.NewServeMux()
	api.registerCodeIndexRoutes(mux)
	request := func(method, project, owner string, item *storage.CodeIndex) *httptest.ResponseRecorder {
		t.Helper()
		body := ""
		if item != nil {
			data, err := json.Marshal(item)
			if err != nil {
				t.Fatal(err)
			}
			body = string(data)
		}
		reqCtx := auth.WithPrincipal(ctx, owner)
		reqCtx = auth.WithEnrolledMachine(reqCtx, owner)
		req := httptest.NewRequestWithContext(reqCtx, method, "/v1/projects/"+project+"/tools/indexes/"+index.CheckoutID, strings.NewReader(body))
		response := httptest.NewRecorder()
		mux.ServeHTTP(response, req)
		return response
	}
	if r := request(http.MethodPut, "local", "machine-a", index); r.Code != http.StatusNoContent {
		t.Fatalf("local put: %d %s", r.Code, r.Body.String())
	}
	if r := request(http.MethodGet, "local", "machine-b", nil); r.Code != http.StatusOK || strings.TrimSpace(r.Body.String()) != "null" {
		t.Fatalf("owner isolation: %d %s", r.Code, r.Body.String())
	}
	forged := *index
	forged.ProjectIdent = "repo"
	if r := request(http.MethodPut, "repo", "machine-a", &forged); r.Code != http.StatusBadRequest {
		t.Fatalf("empty repo accepted for bound project: %d %s", r.Code, r.Body.String())
	}
	forged.ProjectIdent = "invalid-binding"
	if r := request(http.MethodPut, "invalid-binding", "machine-a", &forged); r.Code != http.StatusNotFound {
		t.Fatalf("empty canonical binding accepted for repository project: %d %s", r.Code, r.Body.String())
	}
	if r := request(http.MethodPut, "other", "machine-a", index); r.Code != http.StatusBadRequest {
		t.Fatalf("cross-project accepted: %d %s", r.Code, r.Body.String())
	}
	forged = *index
	forged.Revision = strings.Repeat("0", 64)
	if r := request(http.MethodPut, "local", "machine-a", &forged); r.Code != http.StatusBadRequest {
		t.Fatalf("forged local revision accepted: %d %s", r.Code, r.Body.String())
	}
}
