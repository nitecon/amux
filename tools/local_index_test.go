package tools_test

import (
	"context"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nitecon/amux/gateway"
	gatewayclient "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/tools"
)

func TestAdhocLocalIndexSearchAndIsolation(t *testing.T) {
	ctx := t.Context()
	store, err := storage.Open(ctx, filepath.Join(t.TempDir(), "gateway.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.InsertProject(ctx, storage.Project{Ident: "local", ChannelName: "local", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	api, err := gateway.NewHandler(store, "local-test-key")
	if err != nil {
		t.Fatal(err)
	}
	host := httptest.NewServer(api)
	defer host.Close()
	defer api.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())
	client, err := gatewayclient.New(host.URL, "local-test-key", host.Client())
	if err != nil {
		t.Fatal(err)
	}
	first, second := t.TempDir(), t.TempDir()
	for dir, source := range map[string]string{first: "package fixture\nfunc FirstLocal() {}\n", second: "package fixture\nfunc SecondLocal() {}\n"} {
		if err := os.WriteFile(filepath.Join(dir, "code.go"), []byte(source), 0600); err != nil {
			t.Fatal(err)
		}
	}
	a, err := tools.Index(ctx, client, "local", first)
	if err != nil {
		t.Fatal(err)
	}
	b, err := tools.Index(ctx, client, "local", second)
	if err != nil {
		t.Fatal(err)
	}
	if a.CheckoutID == b.CheckoutID || a.Repository != "" || b.Repository != "" || a.Revision != a.ContentFingerprint || b.Revision != b.ContentFingerprint {
		t.Fatalf("bad local identity first=%+v second=%+v", a, b)
	}
	for _, tc := range []struct{ dir, query, want, not string }{{first, "Local", "FirstLocal", "SecondLocal"}, {second, "Local", "SecondLocal", "FirstLocal"}} {
		out, err := tools.Search(ctx, client, "local", tc.dir, tc.query, tools.SearchOptions{Limit: 20})
		if err != nil || !strings.Contains(out, tc.want) || strings.Contains(out, tc.not) {
			t.Fatalf("search %s output=%q err=%v", tc.dir, out, err)
		}
	}
	if err := os.WriteFile(filepath.Join(first, "code.go"), []byte("package fixture\nfunc EditedLocal() {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	source, err := tools.SymbolLookup(ctx, client, "local", first, "EditedLocal", "")
	if err != nil || !strings.Contains(source, "EditedLocal") {
		t.Fatalf("edited lookup=%q err=%v", source, err)
	}
	saved, err := client.CodeIndex(ctx, "local", a.CheckoutID)
	if err != nil || saved == nil || saved.ContentFingerprint == a.ContentFingerprint || saved.Revision != saved.ContentFingerprint {
		t.Fatalf("edited snapshot=%+v err=%v", saved, err)
	}
	old, err := client.CodeIndex(ctx, "local", b.CheckoutID)
	if err != nil || old == nil || old.ContentFingerprint != b.ContentFingerprint {
		t.Fatalf("other root changed=%+v err=%v", old, err)
	}
	forged := *saved
	forged.Revision = strings.Repeat("0", 64)
	if err := client.SaveCodeIndex(ctx, forged); err == nil {
		t.Fatal("local revision mismatch accepted")
	}
	forged = *saved
	forged.Repository = "github.com/example/other"
	if err := client.SaveCodeIndex(ctx, forged); err == nil {
		t.Fatal("repository metadata accepted for local mode")
	}
}

func TestAdhocIndexesExactSelectedRootForGitWithoutOrigin(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git unavailable")
	}
	for _, committed := range []bool{false, true} {
		t.Run(map[bool]string{false: "unborn", true: "committed"}[committed], func(t *testing.T) {
			root := t.TempDir()
			git := func(args ...string) {
				t.Helper()
				cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
				cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_AUTHOR_NAME=Fixture", "GIT_AUTHOR_EMAIL=fixture@example.invalid", "GIT_COMMITTER_NAME=Fixture", "GIT_COMMITTER_EMAIL=fixture@example.invalid")
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("git %v: %s %v", args, out, err)
				}
			}
			git("init", "-q")
			if err := os.WriteFile(filepath.Join(root, "outer.go"), []byte("package fixture\nfunc OuterOnly() {}\n"), 0600); err != nil {
				t.Fatal(err)
			}
			nested := filepath.Join(root, "nested")
			if err := os.Mkdir(nested, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(nested, "inner.go"), []byte("package fixture\nfunc InnerOnly() {}\n"), 0600); err != nil {
				t.Fatal(err)
			}
			if committed {
				git("add", ".")
				git("commit", "-qm", "fixture")
			}
			gateway := &localGatewayFixture{indexes: map[string]storage.CodeIndex{}}
			out, err := tools.Search(t.Context(), gateway, "local", nested, "Only", tools.SearchOptions{Limit: 20})
			if err != nil || !strings.Contains(out, "InnerOnly") || strings.Contains(out, "OuterOnly") {
				t.Fatalf("nested search=%q err=%v", out, err)
			}
		})
	}
}

type localGatewayFixture struct{ indexes map[string]storage.CodeIndex }

func (*localGatewayFixture) Projects(context.Context) ([]storage.ProjectOverview, error) {
	return []storage.ProjectOverview{{Project: storage.Project{Ident: "local", Kind: "adhoc"}}}, nil
}
func (g *localGatewayFixture) SaveCodeIndex(_ context.Context, index storage.CodeIndex) error {
	g.indexes[index.CheckoutID] = index
	return nil
}
func (g *localGatewayFixture) CodeIndex(_ context.Context, _ string, id string) (*storage.CodeIndex, error) {
	index, ok := g.indexes[id]
	if !ok {
		return nil, nil
	}
	return &index, nil
}
