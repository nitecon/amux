package tools

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	projectid "github.com/nitecon/amux/identity/project"
	"github.com/nitecon/amux/storage"
)

type localReferenceGateway struct{ index *storage.CodeIndex }

func (*localReferenceGateway) Projects(context.Context) ([]storage.ProjectOverview, error) {
	return []storage.ProjectOverview{{Project: storage.Project{Ident: "local", Kind: "adhoc"}}}, nil
}
func (g *localReferenceGateway) SaveCodeIndex(_ context.Context, index storage.CodeIndex) error {
	g.index = &index
	return nil
}
func (g *localReferenceGateway) CodeIndex(_ context.Context, project, id string) (*storage.CodeIndex, error) {
	if g.index == nil || g.index.ProjectIdent != project || g.index.CheckoutID != id {
		return nil, nil
	}
	return g.index, nil
}

func TestAdhocSelectedRootReferenceParity(t *testing.T) {
	binary := os.Getenv("AMUX_REFERENCE_AGENT_TOOLS")
	if binary == "" {
		t.Skip("AMUX_REFERENCE_AGENT_TOOLS not set")
	}
	binary, err := filepath.Abs(binary)
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"plain", "unborn", "committed", "origin"} {
		t.Run(mode, func(t *testing.T) {
			root := t.TempDir()
			env := referenceAgentToolsEnv(t, "GIT_AUTHOR_NAME=Fixture", "GIT_AUTHOR_EMAIL=fixture@example.invalid", "GIT_COMMITTER_NAME=Fixture", "GIT_COMMITTER_EMAIL=fixture@example.invalid")
			git := func(args ...string) {
				t.Helper()
				cmd := exec.Command("git", args...)
				cmd.Dir, cmd.Env = root, env
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("git %v: %s %v", args, out, err)
				}
			}
			if mode != "plain" {
				if _, err := exec.LookPath("git"); err != nil {
					t.Skip("git unavailable")
				}
				git("init", "-q")
			}
			if mode == "origin" {
				git("remote", "add", "origin", "https://github.com/Example/Mixed.git")
			}
			writeFixture(t, root, "outer.go", "package fixture\nfunc OuterOnly() {}\n")
			writeFixture(t, root, "nested/inner.go", "package fixture\nimport \"./helper\"\nfunc InnerOnly() { Helper() }\n")
			writeFixture(t, root, "nested/helper.go", "package fixture\nfunc Helper() {}\n")
			writeFixture(t, root, "nested/model.ts", "interface ITask {}\nclass Worker implements ITask {}\n")
			if mode == "committed" {
				git("add", ".")
				git("commit", "-qm", "fixture")
			}
			nested := filepath.Join(root, "nested")
			run := func(args ...string) string {
				t.Helper()
				cmd := exec.Command(binary, args...)
				cmd.Dir, cmd.Env = nested, env
				out, err := cmd.CombinedOutput()
				if err != nil {
					t.Fatalf("reference %v: %s %v", args, out, err)
				}
				return string(out)
			}
			run("index")
			g := &localReferenceGateway{}
			for _, tc := range []struct{ kind, query string }{{"symbol", "Only"}, {"file", "inner"}} {
				want := run("search", tc.query, "--type", tc.kind)
				got, err := Search(t.Context(), g, "local", nested, tc.query, SearchOptions{Type: tc.kind, Limit: 20})
				if err != nil || got != want {
					t.Fatalf("%s native=%q ref=%q err=%v", tc.kind, got, want, err)
				}
			}
			want := run("symbol", "InnerOnly")
			got, err := SymbolLookup(t.Context(), g, "local", nested, "InnerOnly", "")
			if err != nil || got != want {
				t.Fatalf("symbol native=%q ref=%q err=%v", got, want, err)
			}
			if g.index == nil || g.index.Repository != "" || g.index.Revision != g.index.ContentFingerprint {
				t.Fatal(fmt.Sprintf("invalid local snapshot %+v", g.index))
			}
			{
				identity, err := projectid.FromParts(nested, "")
				if err != nil {
					t.Fatal(err)
				}
				canonical, err := localGraphNamespace(identity.Directory)
				if err != nil {
					t.Fatal(err)
				}
				if mode == "origin" {
					canonical = "github.com/Example/Mixed.git"
				}
				uri := "symbol://" + canonical + "/inner.go#InnerOnly:fn"
				want := run("refs", uri, "--all")
				got, err := Refs(t.Context(), g, "local", nested, uri, 20, true)
				if err != nil || got != want {
					t.Fatalf("refs native=%q ref=%q err=%v", got, want, err)
				}
				if g.index.Repository != "" {
					t.Fatalf("public origin became local binding: %+v", g.index)
				}
				for _, tc := range []struct {
					args []string
					call func() (string, error)
				}{
					{[]string{"graph", uri, "--relation", "calls", "--depth", "2"}, func() (string, error) {
						return Graph(t.Context(), g, "local", nested, uri, GraphOptions{Relation: "calls", Direction: "both", Depth: 2, Limit: 20})
					}},
					{[]string{"imports", "repo://" + canonical + "/inner.go"}, func() (string, error) {
						return Imports(t.Context(), g, "local", nested, "repo://"+canonical+"/inner.go", 20)
					}},
					{[]string{"impls", "symbol://" + canonical + "/model.ts#ITask:interface"}, func() (string, error) {
						return Implementations(t.Context(), g, "local", nested, "symbol://"+canonical+"/model.ts#ITask:interface", 20)
					}},
				} {
					want := run(tc.args...)
					got, err := tc.call()
					if err != nil || got != want {
						t.Fatalf("%v native=%q reference=%q err=%v", tc.args, got, want, err)
					}
				}
			}
			if strings.Contains(want, "OuterOnly") {
				t.Fatal("reference unexpectedly selected outside root")
			}
		})
	}
}
