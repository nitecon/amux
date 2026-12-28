package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nitecon/amux/auth"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/tools"
)

// The route adapter stores snapshots by the exact key supplied by the caller.
// Route tests can exercise scoping without opening a SQLite connection.
type codeIndexFixture struct {
	projects map[string]storage.Project
	indexes  map[storage.CodeIndexKey]storage.CodeIndex
}

func (f *codeIndexFixture) Project(ctx context.Context, ident string) (*storage.Project, error) {
	project, ok := f.projects[ident]
	if !ok {
		return nil, ctx.Err()
	}
	return &project, ctx.Err()
}

func (f *codeIndexFixture) CodeIndex(ctx context.Context, key storage.CodeIndexKey) (*storage.CodeIndex, error) {
	index, ok := f.indexes[key]
	if !ok {
		return nil, ctx.Err()
	}
	return cloneIndexFixture(index), ctx.Err()
}

func (f *codeIndexFixture) SaveCodeIndex(ctx context.Context, index storage.CodeIndex) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if f.indexes == nil {
		f.indexes = make(map[storage.CodeIndexKey]storage.CodeIndex)
	}
	key := storage.CodeIndexKey{ProjectIdent: index.ProjectIdent, OwnerScope: index.OwnerScope, CheckoutID: index.CheckoutID}
	f.indexes[key] = *cloneIndexFixture(index)
	return nil
}

func (f *codeIndexFixture) DeleteCodeIndex(ctx context.Context, key storage.CodeIndexKey) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	delete(f.indexes, key)
	return nil
}

func cloneIndexFixture(index storage.CodeIndex) *storage.CodeIndex {
	index.Files = slices.Clone(index.Files)
	for i := range index.Files {
		index.Files[i].Symbols = slices.Clone(index.Files[i].Symbols)
		index.Files[i].Relationships = slices.Clone(index.Files[i].Relationships)
	}
	return &index
}

func TestCodeIndexSnapshotsAreScopedToAuthenticatedOwner(t *testing.T) {
	ctx := context.Background()
	repository := "github.com/example/scoped"
	checkout := t.TempDir()
	file := filepath.Join(checkout, "code.go")
	if err := os.WriteFile(file, []byte("package fixture\nfunc MachineA() {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	first, err := tools.Index(ctx, localCodeIndexWriter{}, "local", checkout)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("package fixture\nfunc MachineB() {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	second, err := tools.Index(ctx, localCodeIndexWriter{}, "local", checkout)
	if err != nil {
		t.Fatal(err)
	}
	if first.CheckoutID != second.CheckoutID || first.ContentFingerprint == second.ContentFingerprint {
		t.Fatalf("fixture does not model colliding checkout identities: first=%+v second=%+v", first, second)
	}
	for _, index := range []*storage.CodeIndex{first, second} {
		index.ProjectIdent = "scoped"
		index.Repository = repository
		index.Revision = strings.Repeat("a", 40)
	}

	store := &codeIndexFixture{projects: map[string]storage.Project{
		"scoped": {Ident: "scoped", Kind: "repo", CanonicalRemote: &repository},
	}}
	mux := http.NewServeMux()
	registerCodeIndexRoutes(mux, store)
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
	remote := "github.com/example/repo"
	empty := ""
	store := &codeIndexFixture{projects: map[string]storage.Project{
		"local":           {Ident: "local", Kind: "adhoc"},
		"repo":            {Ident: "repo", Kind: "repo", CanonicalRemote: &remote},
		"other":           {Ident: "other", Kind: "adhoc"},
		"invalid-binding": {Ident: "invalid-binding", Kind: "repo", CanonicalRemote: &empty},
	}}
	mux := http.NewServeMux()
	registerCodeIndexRoutes(mux, store)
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
	tests := []struct {
		name, routeProject, indexProject, owner, revision string
		want                                              int
	}{
		{name: "repository-backed project requires repository", routeProject: "repo", indexProject: "repo", owner: "machine-a", want: http.StatusBadRequest},
		{name: "empty canonical binding", routeProject: "invalid-binding", indexProject: "invalid-binding", owner: "machine-a", want: http.StatusNotFound},
		{name: "cross-project write", routeProject: "other", indexProject: "local", owner: "machine-a", want: http.StatusBadRequest},
		{name: "forged revision", routeProject: "local", indexProject: "local", owner: "machine-a", revision: strings.Repeat("0", 64), want: http.StatusBadRequest},
		{name: "missing owner", routeProject: "local", indexProject: "local", want: http.StatusUnauthorized},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			item := *index
			item.ProjectIdent = tt.indexProject
			if tt.revision != "" {
				item.Revision = tt.revision
			}
			if r := request(http.MethodPut, tt.routeProject, tt.owner, &item); r.Code != tt.want {
				t.Errorf("PUT index for %q\n Recv: %d %s\n Want: %d", tt.routeProject, r.Code, r.Body.String(), tt.want)
			}
		})
	}
}
