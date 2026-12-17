package project

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func initCheckout(t *testing.T, directory string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(directory, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
}

func TestDiscoverLocalCheckoutsListsImmediateCheckoutsReadOnly(t *testing.T) {
	parent := t.TempDir()
	alpha := filepath.Join(parent, "alpha with spaces")
	zeta := filepath.Join(parent, "zeta")
	invalid := filepath.Join(parent, "unsupported origin")
	initCheckout(t, alpha)
	initCheckout(t, zeta)
	initCheckout(t, invalid)
	initCheckout(t, filepath.Join(parent, "nested", "checkout"))
	git, observations := cloneFixture(t)
	for path, origin := range map[string]string{alpha: "https://github.com/example/alpha.git", invalid: "file:///tmp/not-a-supported-origin", zeta: ""} {
		directory, err := CanonicalDirectory(path)
		if err != nil {
			t.Fatal(err)
		}
		observations[directory] = cloneFixtureCheckout{origin: origin}
		if err := os.WriteFile(filepath.Join(path, ".git", "config"), []byte(origin), 0600); err != nil {
			t.Fatal(err)
		}
	}
	checkouts := discoverLocalCheckouts(context.Background(), parent, func(ctx context.Context, path string) (Identity, error) {
		return resolve(ctx, path, git.observe)
	})
	if len(checkouts) != 3 {
		t.Fatalf("discovered %d checkouts, want immediate alpha, unsupported origin, and zeta: %+v", len(checkouts), checkouts)
	}
	wantDirectories := []string{alpha, invalid, zeta}
	for i, want := range wantDirectories {
		resolved, err := filepath.EvalSymlinks(want)
		if err != nil {
			t.Fatal(err)
		}
		if checkouts[i].Directory != resolved {
			t.Fatalf("checkout[%d].Directory=%q, want %q", i, checkouts[i].Directory, resolved)
		}
	}
	if got := checkouts[0].CanonicalRemote; got == nil || *got != "github.com/example/alpha" {
		t.Fatalf("canonical remote=%v", got)
	}
	if checkouts[1].CanonicalRemote != nil || checkouts[2].CanonicalRemote != nil {
		t.Fatalf("unsupported or absent origins should remain unbound: %+v", checkouts)
	}
	after, err := os.ReadFile(filepath.Join(alpha, ".git", "config"))
	if err != nil || string(after) != "https://github.com/example/alpha.git" {
		t.Fatalf("discovery modified alpha config: err=%v", err)
	}
	after, err = os.ReadFile(filepath.Join(invalid, ".git", "config"))
	if err != nil || string(after) != "file:///tmp/not-a-supported-origin" {
		t.Fatalf("discovery modified invalid-origin config: err=%v", err)
	}
}

func TestDiscoverLocalCheckoutsMissingOrEmptyParent(t *testing.T) {
	if got := DiscoverLocalCheckouts(context.Background(), filepath.Join(t.TempDir(), "missing")); len(got) != 0 {
		t.Fatalf("missing parent returned checkouts: %+v", got)
	}
	if got := DiscoverLocalCheckouts(context.Background(), " "); len(got) != 0 {
		t.Fatalf("empty parent returned checkouts: %+v", got)
	}
}
