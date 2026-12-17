package tools

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	projectid "github.com/nitecon/amux/identity/project"
	"github.com/nitecon/amux/storage"
)

type graphTestGateway struct{ index *storage.CodeIndex }

func (*graphTestGateway) Projects(context.Context) ([]storage.ProjectOverview, error) {
	return []storage.ProjectOverview{{Project: storage.Project{Ident: "demo", Kind: "repo"}}}, nil
}

func (g *graphTestGateway) SaveCodeIndex(_ context.Context, index storage.CodeIndex) error {
	g.index = &index
	return nil
}
func (g *graphTestGateway) CodeIndex(_ context.Context, project, checkout string) (*storage.CodeIndex, error) {
	if g.index == nil || g.index.ProjectIdent != project || g.index.CheckoutID != checkout {
		return nil, nil
	}
	return g.index, nil
}

func graphFixture(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git unavailable")
	}
	dir := t.TempDir()
	env := referenceAgentToolsEnv(t, "GIT_AUTHOR_NAME=Fixture", "GIT_AUTHOR_EMAIL=fixture@example.invalid", "GIT_COMMITTER_NAME=Fixture", "GIT_COMMITTER_EMAIL=fixture@example.invalid")
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = env
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %s %v", args, out, err)
		}
	}
	git("init", "-q")
	git("remote", "add", "origin", "https://github.com/example/demo")
	writeGraphFixture(t, dir)
	git("add", ".")
	git("commit", "-qm", "fixture")
	return dir
}

func writeGraphFixture(t *testing.T, dir string) {
	t.Helper()
	writeFixture(t, dir, "main.go", "package demo\nimport \"./helper\"\nfunc Foo() { Bar(); Missing() }\n")
	writeFixture(t, dir, "helper.go", "package demo\nfunc Bar() { Baz() }\nfunc Baz() {}\n")
	writeFixture(t, dir, "service.ts", "interface ITask {}\nclass Worker implements ITask { run() {} }\nclass Base {}\nclass Child extends Base {}\n")
}

func graphCheckoutFixture(t *testing.T) (string, CheckoutTools) {
	t.Helper()
	if os.Getenv("AMUX_REFERENCE_AGENT_TOOLS") != "" {
		return graphFixture(t), CheckoutTools{}
	}
	dir := t.TempDir()
	writeGraphFixture(t, dir)
	return dir, CheckoutTools{Git: &checkoutFixtureGit{
		origin: "https://github.com/example/demo", revision: strings.Repeat("a", 40),
	}}
}

func TestCodeGraphReferenceParity(t *testing.T) {
	binary := os.Getenv("AMUX_REFERENCE_AGENT_TOOLS")
	if binary == "" {
		t.Skip("AMUX_REFERENCE_AGENT_TOOLS not set")
	}
	binary, err := filepath.Abs(binary)
	if err != nil {
		t.Fatal(err)
	}
	dir := graphFixture(t)
	env := referenceAgentToolsEnv(t)
	cmd := exec.Command(binary, "--version")
	cmd.Env = env
	version, err := cmd.Output()
	if err != nil || strings.TrimSpace(string(version)) != "agent-tools 2.0.0" {
		t.Fatalf("version=%q %v", version, err)
	}
	gateway := &graphTestGateway{}
	ctx := context.Background()
	prefix := "symbol://github.com/example/demo/"
	foo := prefix + "main.go#Foo:fn"
	bar := prefix + "helper.go#Bar:fn"
	itask := prefix + "service.ts#ITask:interface"
	child := prefix + "service.ts#Child:class"
	mainFile := "repo://github.com/example/demo/main.go"
	tests := []struct {
		name string
		args []string
		run  func() (string, error)
	}{
		{"refs all", []string{"refs", foo, "--all"}, func() (string, error) { return Refs(ctx, gateway, "demo", dir, foo, 20, true) }},
		{"refs hidden", []string{"refs", foo}, func() (string, error) { return Refs(ctx, gateway, "demo", dir, foo, 20, false) }},
		{"refs incoming", []string{"refs", bar}, func() (string, error) { return Refs(ctx, gateway, "demo", dir, bar, 20, false) }},
		{"refs limit", []string{"refs", foo, "--all", "--limit", "1"}, func() (string, error) { return Refs(ctx, gateway, "demo", dir, foo, 1, true) }},
		{"imports", []string{"imports", mainFile}, func() (string, error) { return Imports(ctx, gateway, "demo", dir, mainFile, 20) }},
		{"imports incoming", []string{"imports", "repo://github.com/example/demo/helper.go"}, func() (string, error) {
			return Imports(ctx, gateway, "demo", dir, "repo://github.com/example/demo/helper.go", 20)
		}},
		{"implements incoming", []string{"impls", itask}, func() (string, error) { return Implementations(ctx, gateway, "demo", dir, itask, 20) }},
		{"inherits outgoing", []string{"impls", child}, func() (string, error) { return Implementations(ctx, gateway, "demo", dir, child, 20) }},
		{"graph depth", []string{"graph", foo, "--relation", "calls", "--depth", "2"}, func() (string, error) {
			return Graph(ctx, gateway, "demo", dir, foo, GraphOptions{Relation: "calls", Direction: "both", Depth: 2, Limit: 20})
		}},
		{"graph no edges", []string{"graph", foo, "--depth", "0"}, func() (string, error) {
			return Graph(ctx, gateway, "demo", dir, foo, GraphOptions{Direction: "both", Depth: 0, Limit: 20})
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cmd := exec.Command(binary, tt.args...)
			cmd.Dir = dir
			cmd.Env = env
			want, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("reference %q: %v", want, err)
			}
			got, err := tt.run()
			if err != nil || got != string(want) {
				t.Fatalf("native=%q err=%v\nreference=%q", got, err, want)
			}
		})
	}
}

func TestCodeGraphUsesFreshCheckoutSnapshot(t *testing.T) {
	dir, ops := graphCheckoutFixture(t)
	gateway := &graphTestGateway{}
	ctx := context.Background()
	foo := "symbol://github.com/example/demo/main.go#Foo:fn"
	before, err := ops.Refs(ctx, gateway, "demo", dir, foo, 20, true)
	if err != nil || !strings.Contains(before, "#Bar:fn [resolved]") {
		t.Fatalf("initial graph=%q err=%v", before, err)
	}
	writeFixture(t, dir, "helper.go", "package demo\nfunc Baz() {}\n")
	after, err := ops.Refs(ctx, gateway, "demo", dir, foo, 20, true)
	if err != nil || !strings.Contains(after, "-> ?Bar [extracted]") || strings.Contains(after, "#Bar:fn [resolved]") {
		t.Fatalf("edited graph=%q err=%v", after, err)
	}
	if _, err := ops.Graph(ctx, gateway, "demo", dir, "Foo", GraphOptions{Depth: 1, Limit: 20}); err == nil || !strings.Contains(err.Error(), "ambiguous") {
		t.Fatalf("name lookup=%v", err)
	}
	writeFixture(t, dir, ".agents/knowledge/flow.md", "---\ntype: Runbook\ntitle: Local call map\n---\n# Local call map\n[Foo]("+foo+")\n")
	if got, err := ops.Graph(ctx, gateway, "demo", dir, "Local call map", GraphOptions{Depth: 1, Limit: 20}); err != nil || !strings.Contains(got, "cites") || !strings.Contains(got, foo) {
		t.Fatalf("authored graph=%q err=%v", got, err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := ops.Refs(canceled, gateway, "demo", dir, foo, 20, true); err != context.Canceled {
		t.Fatalf("canceled=%v", err)
	}
}

func TestCodeGraphAmbiguousTarget(t *testing.T) {
	dir, ops := graphCheckoutFixture(t)
	writeFixture(t, dir, "other.go", "package demo\nfunc Bar() {}\n")
	gateway := &graphTestGateway{}
	foo := "symbol://github.com/example/demo/main.go#Foo:fn"
	got, err := ops.Refs(context.Background(), gateway, "demo", dir, foo, 20, true)
	if err != nil || !strings.Contains(got, "-> ?Bar [ambiguous]") {
		t.Fatalf("graph=%s err=%v", fmt.Sprint(got), err)
	}
	if binary := os.Getenv("AMUX_REFERENCE_AGENT_TOOLS"); binary != "" {
		binary, err = filepath.Abs(binary)
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(binary, "refs", foo, "--all")
		cmd.Dir, cmd.Env = dir, referenceAgentToolsEnv(t)
		want, err := cmd.CombinedOutput()
		if err != nil || got != string(want) {
			t.Fatalf("native=%q reference=%q err=%v", got, want, err)
		}
	}
}

func TestGraphParentRelativeImportAmbiguity(t *testing.T) {
	dir, ops := graphCheckoutFixture(t)
	writeFixture(t, dir, "app/caller.go", "package app\nimport \"../duplicate\"\n")
	writeFixture(t, dir, "duplicate.go", "package root\n")
	writeFixture(t, dir, "other/duplicate.go", "package other\n")
	gateway := &graphTestGateway{}
	uri := "repo://github.com/example/demo/app/caller.go"
	got, err := ops.Imports(t.Context(), gateway, "demo", dir, uri, 20)
	if err != nil || !strings.Contains(got, "-> ?../duplicate [ambiguous]") {
		t.Fatalf("graph=%q err=%v", got, err)
	}
	if binary := os.Getenv("AMUX_REFERENCE_AGENT_TOOLS"); binary != "" {
		binary, err = filepath.Abs(binary)
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(binary, "imports", uri)
		cmd.Dir, cmd.Env = dir, referenceAgentToolsEnv(t)
		want, err := cmd.CombinedOutput()
		if err != nil || got != string(want) {
			t.Fatalf("native=%q reference=%q err=%v", got, want, err)
		}
	}
}

func TestCodeGraphPublicOriginReferenceParity(t *testing.T) {
	binary := os.Getenv("AMUX_REFERENCE_AGENT_TOOLS")
	if binary == "" {
		t.Skip("AMUX_REFERENCE_AGENT_TOOLS not set")
	}
	binary, err := filepath.Abs(binary)
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct{ name, origin, public, replace string }{
		{"https", "https://github.com/Example/Mixed.git", "github.com/Example/Mixed.git", ""},
		{"scp", "git@github.com:Example/Mixed.git", "github.com/Example/Mixed.git", ""},
		{"ssh user", "ssh://alice@github.com/Example/Mixed.git", "github.com/Example/Mixed.git", ""},
		{"insteadOf", "https://github.com/Example/Mixed.git", "github.com/Rewritten/Repo.git", "https://github.com/Rewritten/Repo.git"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := graphFixture(t)
			env := referenceAgentToolsEnv(t)
			git := func(args ...string) {
				t.Helper()
				cmd := exec.Command("git", args...)
				cmd.Dir = dir
				cmd.Env = env
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("git %v: %s %v", args, out, err)
				}
			}
			git("remote", "set-url", "origin", tc.origin)
			if tc.replace != "" {
				git("config", "--local", "url."+tc.replace+".insteadOf", tc.origin)
			}
			ctx := t.Context()
			gateway := &graphTestGateway{}
			foo := "symbol://" + tc.public + "/main.go#Foo:fn"
			main := "repo://" + tc.public + "/main.go"
			for _, c := range []struct {
				name string
				args []string
				call func() (string, error)
			}{
				{"refs", []string{"refs", foo, "--all"}, func() (string, error) { return Refs(ctx, gateway, "demo", dir, foo, 20, true) }},
				{"graph", []string{"graph", foo, "--relation", "calls", "--depth", "2"}, func() (string, error) {
					return Graph(ctx, gateway, "demo", dir, foo, GraphOptions{Relation: "calls", Direction: "both", Depth: 2, Limit: 20})
				}},
				{"imports", []string{"imports", main}, func() (string, error) { return Imports(ctx, gateway, "demo", dir, main, 20) }},
			} {
				cmd := exec.Command(binary, c.args...)
				cmd.Dir, cmd.Env = dir, env
				want, err := cmd.CombinedOutput()
				if err != nil {
					t.Fatalf("%s reference=%q err=%v", c.name, want, err)
				}
				got, err := c.call()
				if err != nil || got != string(want) {
					t.Fatalf("%s native=%q err=%v reference=%q", c.name, got, err, want)
				}
			}
			canonicalQuery := "symbol://github.com/example/mixed/main.go#Foo:fn"
			if _, err := Refs(ctx, gateway, "demo", dir, canonicalQuery, 20, true); err == nil {
				t.Fatal("canonical binding spelling unexpectedly resolved as public resource")
			}
		})
	}
}

func TestGraphPublicOriginSanitizesSecrets(t *testing.T) {
	for _, tc := range []struct{ origin, want string }{
		{"https://http://example.com/Repo.git", "http///example.com/Repo.git"},
		{"https://alice:password@github.com/Example/Mixed.git?token=secret#hidden", "github.com/Example/Mixed.git"},
		{"ssh://alice@github.com/Example/Mixed.git?token=secret#hidden", "github.com/Example/Mixed.git"},
		{"alice@github.com:Example/Mixed.git?token=secret#hidden", "github.com/Example/Mixed.git"},
	} {
		got, err := graphPublicRepository(tc.origin)
		if err != nil || got != tc.want {
			t.Fatalf("safe namespace got=%q err=%v want=%q", got, err, tc.want)
		}
		for _, secret := range []string{"alice", "password", "secret", "hidden"} {
			if strings.Contains(got, secret) {
				t.Fatalf("namespace leaked %q", secret)
			}
		}
	}
	if got, err := graphPublicRepository("ssh://alice:password@/bad?secret=token"); err == nil || strings.Contains(fmt.Sprint(err), "password") || got != "" {
		t.Fatalf("unsafe origin got=%q err=%v", got, err)
	}
}

func TestCodeGraphRewrittenOriginNeverLeaksSecrets(t *testing.T) {
	dir := t.TempDir()
	writeGraphFixture(t, dir)
	ops := CheckoutTools{Git: &checkoutFixtureGit{
		origin:          "https://github.com/example/demo",
		rewrittenOrigin: "https://alice:password@github.com/Example/Mixed.git?token=secret#hidden",
		revision:        strings.Repeat("a", 40),
	}}
	checkCodeGraphRewrittenOrigin(t, dir, ops)
}

func TestCodeGraphNativeRewrittenOrigin(t *testing.T) {
	requireKnowledgeGitIntegration(t)
	dir := graphFixture(t)
	env := referenceAgentToolsEnv(t)
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = env
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git config failed: %s %v", out, err)
		}
	}
	git("config", "--local", "url.https://alice:password@github.com/Example/Mixed.git?token=secret#hidden.insteadOf", "https://github.com/example/demo")
	checkCodeGraphRewrittenOrigin(t, dir, CheckoutTools{})
}

func checkCodeGraphRewrittenOrigin(t *testing.T, dir string, ops CheckoutTools) {
	t.Helper()
	query := "symbol://github.com/Example/Mixed.git/main.go#Foo:fn"
	output, err := ops.Refs(t.Context(), &graphTestGateway{}, "demo", dir, query, 20, true)
	if err != nil || !strings.Contains(output, "github.com/Example/Mixed.git") {
		t.Fatalf("safe graph output=%q err=%v", output, err)
	}
	for _, secret := range []string{"alice", "password", "secret", "hidden", "token"} {
		if strings.Contains(output, secret) || strings.Contains(fmt.Sprint(err), secret) {
			t.Fatalf("origin leaked %q", secret)
		}
	}
}

type graphOriginChangeGateway struct {
	graphTestGateway
	git *checkoutFixtureGit
}

func (g *graphOriginChangeGateway) CodeIndex(ctx context.Context, project, checkout string) (*storage.CodeIndex, error) {
	saved, err := g.graphTestGateway.CodeIndex(ctx, project, checkout)
	if err != nil {
		return nil, err
	}
	g.git.origin = "https://github.com/Other/Repo.git"
	return saved, nil
}
func TestCodeGraphRejectsOriginChangeAfterIndexing(t *testing.T) {
	dir := t.TempDir()
	writeGraphFixture(t, dir)
	git := &checkoutFixtureGit{origin: "https://github.com/example/demo", revision: strings.Repeat("a", 40)}
	ops := CheckoutTools{Git: git}
	gateway := &graphOriginChangeGateway{git: git}
	_, err := ops.Refs(t.Context(), gateway, "demo", dir, "symbol://github.com/example/demo/main.go#Foo:fn", 20, true)
	if err == nil || !strings.Contains(err.Error(), "checkout repository changed after indexing") {
		t.Fatalf("origin change error=%v", err)
	}
}

func TestLocalGraphPublicNamespaceFallbackAndErrors(t *testing.T) {
	tests := []struct {
		name, observation  string
		gitErr, wantErr    error
		canceled, fallback bool
	}{
		{name: "missing origin", gitErr: errors.New("origin missing"), fallback: true},
		{name: "corrupt git", gitErr: errors.New("corrupt Git directory"), fallback: true},
		{name: "successful empty origin", observation: "  ", fallback: true},
		{name: "malformed origin", observation: "invalid-origin"},
		{name: "output limit", gitErr: projectid.ErrGitOutputLimit, wantErr: projectid.ErrGitOutputLimit},
		{name: "cancellation", canceled: true, wantErr: context.Canceled},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := t.Context()
			if tt.canceled {
				canceled, cancel := context.WithCancel(ctx)
				cancel()
				ctx = canceled
			}
			root := t.TempDir()
			ops := CheckoutTools{Git: &checkoutFixtureGit{origin: tt.observation, originErr: tt.gitErr}}
			got, err := ops.graphPublicNamespace(ctx, root, true)
			if tt.fallback {
				want, wantErr := localGraphNamespace(root)
				if wantErr != nil || err != nil || got != want {
					t.Errorf("local namespace\n Recv: %q, %v\n Want: %q, %v", got, err, want, wantErr)
				}
			} else if got != "" || err == nil || tt.wantErr != nil && !errors.Is(err, tt.wantErr) {
				t.Errorf("local namespace = %q, %v, want empty namespace and error %v", got, err, tt.wantErr)
			}
			if got, err := ops.graphPublicNamespace(ctx, root, false); got != "" || err == nil {
				t.Errorf("repository namespace = %q, %v, want empty namespace and error", got, err)
			}
		})
	}
}

func TestLocalGraphNativePublicNamespaceFallbackAndErrors(t *testing.T) {
	requireKnowledgeGitIntegration(t)
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git unavailable")
	}
	makeGit := func(t *testing.T) string {
		t.Helper()
		root := t.TempDir()
		cmd := exec.Command("git", "-C", root, "init", "-q")
		cmd.Env = referenceAgentToolsEnv(t)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git init %s %v", out, err)
		}
		identity, err := projectid.FromParts(root, "")
		if err != nil {
			t.Fatal(err)
		}
		return identity.Directory
	}
	configure := func(t *testing.T, root, origin string) {
		t.Helper()
		cmd := exec.Command("git", "-C", root, "config", "--local", "remote.origin.url", origin)
		cmd.Env = referenceAgentToolsEnv(t)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git config: %s %v", out, err)
		}
	}
	tests := []struct {
		name          string
		origin        string
		corruptGit    bool
		canceled      bool
		wantErr       error
		invalidOrigin bool
	}{
		{name: "missing origin"},
		{name: "corrupt git", corruptGit: true},
		{name: "malformed origin", origin: "invalid-origin", invalidOrigin: true},
		{name: "output limit", origin: "https://github.com/" + strings.Repeat("a", 4100), wantErr: projectid.ErrGitOutputLimit},
		{name: "cancellation", canceled: true, wantErr: context.Canceled},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := t.Context()
			var root string
			switch {
			case tt.corruptGit:
				root = t.TempDir()
				if err := os.WriteFile(filepath.Join(root, ".git"), []byte("invalid gitdir"), 0600); err != nil {
					t.Fatal(err)
				}
				identity, err := projectid.FromParts(root, "")
				if err != nil {
					t.Fatal(err)
				}
				root = identity.Directory
			case tt.canceled:
				root = t.TempDir()
				canceled, cancel := context.WithCancel(ctx)
				cancel()
				ctx = canceled
			default:
				root = makeGit(t)
			}
			if tt.origin != "" {
				configure(t, root, tt.origin)
			}
			var want string
			if !tt.invalidOrigin && tt.wantErr == nil {
				var err error
				want, err = localGraphNamespace(root)
				if err != nil {
					t.Fatal(err)
				}
			}
			got, err := graphPublicNamespace(ctx, root, true)
			if tt.invalidOrigin {
				if got != "" || err == nil {
					t.Errorf("malformed origin namespace\n Recv: %q, %v\n Want: empty namespace and error", got, err)
				}
			} else if got != want || !errors.Is(err, tt.wantErr) {
				t.Errorf("graphPublicNamespace\n Recv: %q, %v\n Want: %q, %v", got, err, want, tt.wantErr)
			}
		})
	}
	t.Run("successful empty origin", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("POSIX synthetic Git executable")
		}
		bin := t.TempDir()
		if err := os.WriteFile(filepath.Join(bin, "git"), []byte("#!/bin/sh\nprintf '  \\n'\n"), 0700); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", bin)
		root := t.TempDir()
		got, err := graphPublicNamespace(t.Context(), root, true)
		if err != nil || got != root {
			t.Fatalf("local empty origin=%q err=%v", got, err)
		}
		if got, err := graphPublicNamespace(t.Context(), root, false); err == nil || got != "" {
			t.Fatalf("repository empty origin=%q err=%v", got, err)
		}
	})
}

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
