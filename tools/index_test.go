package tools_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/nitecon/amux/gateway"
	"github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/tools"
)

func TestCodeIndexTracksWorktreeContentThroughGateway(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	git := func(dir string, args ...string) {
		t.Helper()
		command := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
		command.Env = append(os.Environ(), "GIT_AUTHOR_NAME=Fixture", "GIT_AUTHOR_EMAIL=fixture@example.test", "GIT_COMMITTER_NAME=Fixture", "GIT_COMMITTER_EMAIL=fixture@example.test")
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v (%s)", args, err, output)
		}
	}
	write := func(dir, file, body string) {
		t.Helper()
		path := filepath.Join(dir, file)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	git(root, "init", "--initial-branch=main")
	git(root, "remote", "add", "origin", "git@github.com:example/index.git")
	write(root, "nested/code.go", "package example\nfunc FromMain() {}\n")
	write(root, ".gitignore", "ignored.go\n")
	git(root, "add", ".")
	git(root, "commit", "-m", "initial")
	worktree := filepath.Join(t.TempDir(), "task")
	git(root, "worktree", "add", "-b", "task", worktree)
	write(worktree, "nested/code.go", "package example\n\nfunc FromTask() {}\n")
	git(worktree, "add", ".")
	git(worktree, "commit", "-m", "task change")
	write(root, "ignored.go", "package example\nfunc Ignored() {}\n")
	store, err := storage.Open(ctx, filepath.Join(t.TempDir(), "gateway.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	repository := "github.com/example/index"
	if err := store.InsertProject(ctx, storage.Project{Ident: "index", ChannelName: "index", Kind: "repo", CanonicalRemote: &repository}); err != nil {
		t.Fatal(err)
	}
	handler, err := gateway.NewHandler(store, "index-secret")
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(handler)
	defer server.Close()
	defer handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())
	remote, err := client.New(server.URL, "index-secret", nil)
	if err != nil {
		t.Fatal(err)
	}
	build := func(directory string) *storage.CodeIndex {
		t.Helper()
		index, err := tools.Index(ctx, remote, "index", directory)
		if err != nil {
			t.Fatal(err)
		}
		if err := tools.ValidateCodeIndex(*index, "index", repository); err != nil {
			t.Fatal(err)
		}
		got, err := remote.CodeIndex(ctx, "index", index.CheckoutID)
		if err != nil || !reflect.DeepEqual(got, index) {
			t.Fatalf("gateway roundtrip: %+v, %v", got, err)
		}
		return index
	}
	mainIndex, taskIndex := build(root), build(worktree)
	if mainIndex.CheckoutID == taskIndex.CheckoutID || mainIndex.Revision == taskIndex.Revision || mainIndex.ContentFingerprint == taskIndex.ContentFingerprint {
		t.Fatal("worktrees share stale index identity")
	}
	assertSymbol := func(index *storage.CodeIndex, path, name string) {
		t.Helper()
		if index == nil || len(index.Files) != 1 || index.Files[0].Path != path {
			t.Fatalf("index files: %+v", index)
		}
		var symbols []tools.SymbolRecord
		if err := json.Unmarshal(index.Files[0].Symbols, &symbols); err != nil || len(symbols) != 1 || symbols[0].Name != name {
			t.Fatalf("index symbols: %+v, %v", symbols, err)
		}
	}
	assertSymbol(mainIndex, "nested/code.go", "FromMain")
	assertSymbol(taskIndex, "nested/code.go", "FromTask")
	write(root, "nested/code.go", "package example\nfunc Edited() {}\n")
	edited := build(root)
	if edited.Revision != mainIndex.Revision || edited.ContentFingerprint == mainIndex.ContentFingerprint {
		t.Fatal("uncommitted edit failed to invalidate source positions")
	}
	assertSymbol(edited, "nested/code.go", "Edited")
	if err := os.Rename(filepath.Join(root, "nested/code.go"), filepath.Join(root, "renamed.go")); err != nil {
		t.Fatal(err)
	}
	renamed := build(root)
	assertSymbol(renamed, "renamed.go", "Edited")
	t.Run("unreadable directory preserves published snapshot", func(t *testing.T) {
		blocked := filepath.Join(root, "blocked")
		write(root, "blocked/hidden.go", "package example\nfunc Hidden() {}\n")
		defer os.RemoveAll(blocked)
		if err := os.Chmod(blocked, 0000); err != nil {
			t.Fatal(err)
		}
		defer os.Chmod(blocked, 0700)
		if _, err := os.ReadDir(blocked); err == nil {
			t.Skip("filesystem permits reading directories with no permission bits")
		}
		if _, err := tools.Index(ctx, remote, "index", root); err == nil {
			t.Fatal("published an incomplete snapshot after a directory read failure")
		}
		got, err := remote.CodeIndex(ctx, "index", renamed.CheckoutID)
		if err != nil || got == nil || got.ContentFingerprint != renamed.ContentFingerprint {
			t.Fatalf("failed traversal replaced the published snapshot: %+v, %v", got, err)
		}
	})
	git(root, "worktree", "remove", worktree)
	retained, err := remote.CodeIndex(ctx, "index", taskIndex.CheckoutID)
	if err != nil {
		t.Fatal(err)
	}
	assertSymbol(retained, "nested/code.go", "FromTask")
	path := "/v1/projects/index/tools/indexes/" + mainIndex.CheckoutID
	response, err := http.Get(server.URL + path)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated index read: %d", response.StatusCode)
	}
	invalid := *edited
	invalid.ProjectIdent = "other"
	body, _ := json.Marshal(invalid)
	request, err := http.NewRequestWithContext(ctx, http.MethodPut, server.URL+path, strings.NewReader(string(body)))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer index-secret")
	response, err = http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusBadRequest {
		t.Fatalf("cross-project index accepted: %d", response.StatusCode)
	}
	wrongRepository := "github.com/example/other"
	if err := store.InsertProject(ctx, storage.Project{Ident: "wrong-binding", ChannelName: "wrong-binding", Kind: "repo", CanonicalRemote: &wrongRepository}); err != nil {
		t.Fatal(err)
	}
	if _, err := tools.Graph(ctx, remote, "wrong-binding", root, "repo://github.com/example/index/nested/code.go", tools.GraphOptions{Depth: 1, Limit: 20}); err == nil {
		t.Fatal("graph accepted checkout with a different authenticated repository binding")
	}
	if err := remote.DeleteCodeIndex(ctx, "index", mainIndex.CheckoutID); err != nil {
		t.Fatal(err)
	}
	deleted, err := remote.CodeIndex(ctx, "index", mainIndex.CheckoutID)
	if err != nil || deleted != nil {
		t.Fatalf("deleted index: %+v, %v", deleted, err)
	}
	retained, err = remote.CodeIndex(ctx, "index", taskIndex.CheckoutID)
	if err != nil {
		t.Fatal(err)
	}
	assertSymbol(retained, "nested/code.go", "FromTask")
	t.Run("relationship snapshot exceeds old request bound", func(t *testing.T) {
		write(root, "large.go", "package example\nfunc Many() {\n"+strings.Repeat("FromMain()\n", 40000)+"}\n")
		index, err := tools.BuildIndex(ctx, "index", root)
		if err != nil {
			t.Fatal(err)
		}
		data, err := json.Marshal(index)
		if err != nil {
			t.Fatal(err)
		}
		if len(data) <= 5<<20 {
			t.Fatalf("fixture is below the old request bound: %d bytes", len(data))
		}
		if err := remote.SaveCodeIndex(ctx, *index); err != nil {
			t.Fatal(err)
		}
		got, err := remote.CodeIndex(ctx, "index", index.CheckoutID)
		if err != nil || !reflect.DeepEqual(index, got) {
			t.Fatalf("large snapshot roundtrip differs: %v", err)
		}
	})
}
