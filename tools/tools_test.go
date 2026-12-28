package tools

import (
	"bytes"
	"context"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	projectid "github.com/nitecon/amux/identity/project"
)

const document = "---\r\ntitle: X\r\n---\r\n# Top\r\nbody\r\nSetext\r\n======\r\n## Repeat\r\n```\r\n# fake\r\n```\r\nchild\r\n### Nested\r\nmore\r\n## Repeat\r\nlast"

func fixture(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "doc.md"), []byte(document), 0600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestCheckoutTools(t *testing.T) {
	dir := fixture(t)
	ctx := context.Background()
	if got, err := Read(ctx, dir, "doc.md", "4:5"); err != nil || got != "# Top\r\nbody\r\n" {
		t.Fatalf("Read: %q %v", got, err)
	}
	if got, err := Read(ctx, dir, "doc.md", "99:"); err != nil || got != "" {
		t.Fatalf("Read beyond end: %q %v", got, err)
	}
	wantOutline := "# Top (L4)\n  ## Repeat (L8)\n    ### Nested (L13)\n  ## Repeat (L15)\n"
	if got, err := Outline(ctx, dir, "doc.md"); err != nil || got != wantOutline {
		t.Fatalf("Outline: %q %v", got, err)
	}
	wantSection := "## Repeat\n```\n# fake\n```\nchild\n### Nested\nmore\n"
	if got, err := Section(ctx, dir, "doc.md", "repeat"); err != nil || got != wantSection {
		t.Fatalf("Section: %q %v", got, err)
	}
	if _, err := Section(ctx, dir, "doc.md", "absent"); err == nil || !strings.Contains(err.Error(), "section 'absent' not found") {
		t.Fatalf("Section missing: %v", err)
	}
	ctx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := Read(ctx, dir, "doc.md", ""); err != context.Canceled {
		t.Fatalf("canceled read: %v", err)
	}
}

// Set AMUX_REFERENCE_AGENT_TOOLS to the pinned v2.0.0 binary to compare actual output.
func TestReferenceParity(t *testing.T) {
	binary := os.Getenv("AMUX_REFERENCE_AGENT_TOOLS")
	if binary == "" {
		t.Skip("AMUX_REFERENCE_AGENT_TOOLS not set")
	}
	binary, err := filepath.Abs(binary)
	if err != nil {
		t.Fatal(err)
	}
	env := referenceAgentToolsEnv(t)
	versionCmd := exec.Command(binary, "--version")
	versionCmd.Env = env
	version, err := versionCmd.Output()
	if err != nil || strings.TrimSpace(string(version)) != "agent-tools 2.0.0" {
		t.Fatalf("reference version %q: %v", version, err)
	}
	dir := fixture(t)
	if err := os.WriteFile(filepath.Join(dir, "invalid"), []byte{0xff}, 0600); err != nil {
		t.Fatal(err)
	}
	large := strings.Repeat("long line λ\r\n", 450000)
	if err := os.WriteFile(filepath.Join(dir, "large"), []byte(large), 0600); err != nil {
		t.Fatal(err)
	}
	unicodeDoc := "# Café\nfirst\n# CAFÉ\nsecond\n# café\nthird\n````\n## hidden\n```\n## still hidden\n````\n# end\n"
	if err := os.WriteFile(filepath.Join(dir, "unicode.md"), []byte(unicodeDoc), 0600); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "outside")
	if err := os.WriteFile(outside, []byte("outside checkout\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "outside-link")); err != nil {
		t.Logf("outside symlink unavailable: %v", err)
	}
	if err := os.Symlink("doc.md", filepath.Join(dir, "link")); err != nil {
		t.Logf("symlink unavailable: %v", err)
	}
	ctx := context.Background()
	tests := []struct {
		name string
		args []string
		run  func() (string, error)
	}{
		{"read", []string{"read", "doc.md"}, func() (string, error) { return Read(ctx, dir, "doc.md", "") }},
		{"range", []string{"read", "doc.md", "--lines", "4:5"}, func() (string, error) { return Read(ctx, dir, "doc.md", "4:5") }},
		{"open", []string{"read", "doc.md", "--lines", ":3"}, func() (string, error) { return Read(ctx, dir, "doc.md", ":3") }},
		{"plus", []string{"read", "doc.md", "--lines", "+1"}, func() (string, error) { return Read(ctx, dir, "doc.md", "+1") }},
		{"colon", []string{"read", "doc.md", "--lines", ":"}, func() (string, error) { return Read(ctx, dir, "doc.md", ":") }},
		{"comma", []string{"read", "doc.md", "--lines", "2,4"}, func() (string, error) { return Read(ctx, dir, "doc.md", "2,4") }},
		{"zero", []string{"read", "doc.md", "--lines", "0"}, func() (string, error) { return Read(ctx, dir, "doc.md", "0") }},
		{"dollar", []string{"read", "doc.md", "--lines", "$"}, func() (string, error) { return Read(ctx, dir, "doc.md", "$") }},
		{"whitespace", []string{"read", "doc.md", "--lines", " 2:4 "}, func() (string, error) { return Read(ctx, dir, "doc.md", " 2:4 ") }},
		{"internal-whitespace", []string{"read", "doc.md", "--lines", "2: 4"}, func() (string, error) { return Read(ctx, dir, "doc.md", "2: 4") }},
		{"large-range", []string{"read", "doc.md", "--lines", "18446744073709551615"}, func() (string, error) { return Read(ctx, dir, "doc.md", "18446744073709551615") }},
		{"out-of-range", []string{"read", "doc.md", "--lines", "99:"}, func() (string, error) { return Read(ctx, dir, "doc.md", "99:") }},
		{"invalid-range", []string{"read", "doc.md", "--lines", "4:2"}, func() (string, error) { return Read(ctx, dir, "doc.md", "4:2") }},
		{"invalid-utf8", []string{"read", "invalid"}, func() (string, error) { return Read(ctx, dir, "invalid", "") }},
		{"directory", []string{"read", "."}, func() (string, error) { return Read(ctx, dir, ".", "") }},
		{"large", []string{"read", "large"}, func() (string, error) { return Read(ctx, dir, "large", "") }},
		{"missing", []string{"read", "absent"}, func() (string, error) { return Read(ctx, dir, "absent", "") }},
		{"missing-document", []string{"doc", "outline", "absent"}, func() (string, error) { return Outline(ctx, dir, "absent") }},
		{"outline", []string{"doc", "outline", "doc.md"}, func() (string, error) { return Outline(ctx, dir, "doc.md") }},
		{"unicode-outline", []string{"doc", "outline", "unicode.md"}, func() (string, error) { return Outline(ctx, dir, "unicode.md") }},
		{"unicode-section", []string{"doc", "section", "unicode.md", "CAFÉ"}, func() (string, error) { return Section(ctx, dir, "unicode.md", "CAFÉ") }},
		{"section", []string{"doc", "section", "doc.md", "repeat"}, func() (string, error) { return Section(ctx, dir, "doc.md", "repeat") }},
		{"missing-section", []string{"doc", "section", "doc.md", "missing"}, func() (string, error) { return Section(ctx, dir, "doc.md", "missing") }},
		{"absolute", []string{"read", filepath.Join(dir, "doc.md")}, func() (string, error) { return Read(ctx, dir, filepath.Join(dir, "doc.md"), "") }},
	}
	if _, err := os.Lstat(filepath.Join(dir, "link")); err == nil {
		tests = append(tests, struct {
			name string
			args []string
			run  func() (string, error)
		}{"symlink", []string{"read", "link"}, func() (string, error) { return Read(ctx, dir, "link", "") }})
	}
	if _, err := os.Lstat(filepath.Join(dir, "outside-link")); err == nil {
		tests = append(tests, struct {
			name string
			args []string
			run  func() (string, error)
		}{"outside-symlink", []string{"read", "outside-link"}, func() (string, error) { return Read(ctx, dir, "outside-link", "") }})
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cmd := exec.Command(binary, tt.args...)
			cmd.Dir = dir
			cmd.Env = env
			var stdout, stderr bytes.Buffer
			cmd.Stdout, cmd.Stderr = &stdout, &stderr
			refErr := cmd.Run()
			output := stdout.String()
			if refErr != nil {
				output += stderr.String()
			}
			got, err := tt.run()
			if (err != nil) != (refErr != nil) {
				t.Fatalf("error mismatch: native=%v reference=%v (%s)", err, refErr, output)
			}
			if err != nil {
				got = err.Error()
			}
			if got != output {
				t.Fatalf("native %q != reference %q", got, output)
			}
		})
	}
}

type checkoutFixtureGit struct {
	root, origin, rewrittenOrigin, revision string
	originErr                               error
	staged, head                            map[string]string
}

func (repo *checkoutFixtureGit) Resolve(ctx context.Context, directory string) (projectid.Identity, error) {
	if err := ctx.Err(); err != nil {
		return projectid.Identity{}, err
	}
	if repo.root != "" {
		selected, err := projectid.FromParts(directory, "")
		if err != nil {
			return projectid.Identity{}, err
		}
		root, err := projectid.FromParts(repo.root, "")
		if err != nil {
			return projectid.Identity{}, err
		}
		if !withinDirectory(root.Directory, selected.Directory) {
			return projectid.Identity{}, fmt.Errorf("fixture checkout %q does not contain %q", root.Directory, selected.Directory)
		}
		directory = root.Directory
	}
	return projectid.FromParts(directory, repo.origin)
}

func (repo *checkoutFixtureGit) Observe(ctx context.Context, _ string, args ...string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	switch {
	case slices.Equal(args, []string{"remote", "get-url", "origin"}):
		if repo.originErr != nil {
			return "", repo.originErr
		}
		if repo.rewrittenOrigin != "" {
			return repo.rewrittenOrigin + "\n", nil
		}
		return repo.origin + "\n", nil
	case slices.Equal(args, []string{"rev-parse", "HEAD"}):
		return repo.revision + "\n", nil
	default:
		return "", fmt.Errorf("unexpected Git observation %q", args)
	}
}

func (repo *checkoutFixtureGit) ReadIndex(ctx context.Context, _ string, args ...string) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	switch {
	case slices.Equal(args, []string{"ls-files", "-z", "--cached", "--", "."}):
		var out strings.Builder
		for _, path := range slices.Sorted(maps.Keys(repo.staged)) {
			out.WriteString(path)
			out.WriteByte(0)
		}
		return []byte(out.String()), nil
	case len(args) == 2 && args[0] == "show":
		for _, ref := range []struct {
			prefix string
			files  map[string]string
		}{{":./", repo.staged}, {"HEAD:./", repo.head}} {
			if path, ok := strings.CutPrefix(args[1], ref.prefix); ok {
				if content, found := ref.files[path]; found {
					return []byte(content), nil
				}
				return nil, fmt.Errorf("fixture path does not exist in %s: %q", ref.prefix, path)
			}
		}
	}
	return nil, fmt.Errorf("unexpected Git index read %q", args)
}
