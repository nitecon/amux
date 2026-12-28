package tools

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/nitecon/amux/storage"
)

// ImportKnowledgeBundle previews or creates source bundle files in the selected
// Git checkout's conventional authored knowledge root. It does not commit.
func ImportKnowledgeBundle(ctx context.Context, gateway IndexWriter, project, directory, source string, apply bool) (string, error) {
	return (CheckoutTools{}).ImportKnowledgeBundle(ctx, gateway, project, directory, source, apply)
}

func (ops CheckoutTools) ImportKnowledgeBundle(ctx context.Context, gateway IndexWriter, project, directory, source string, apply bool) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if gateway == nil || project == "" || source == "" {
		return "", fmt.Errorf("gateway, project and source bundle are required")
	}
	selected, err := selectedIndexProject(ctx, gateway, project)
	if err != nil {
		return "", err
	}
	if selected.Kind != "repo" || selected.CanonicalRemote == nil || *selected.CanonicalRemote == "" {
		return "", fmt.Errorf("knowledge import requires a repository-backed project")
	}
	checkout, err := ops.git().Resolve(ctx, directory)
	if err != nil {
		return "", err
	}
	if checkout.Upstream == "" || checkout.Upstream != *selected.CanonicalRemote {
		return "", fmt.Errorf("checkout origin does not match selected project")
	}
	public, err := ops.graphPublicNamespace(ctx, checkout.Directory, false)
	if err != nil {
		return "", err
	}
	sourcePath, err := checkoutPath(directory, source)
	if err != nil {
		return "", err
	}
	bundle, err := LoadKnowledgeBundle(ctx, sourcePath)
	if err != nil {
		return "", err
	}
	sourceRoot, err := resolveFilesystemPath(sourcePath)
	if err != nil {
		return "", err
	}
	files := make(map[string][]byte, len(bundle.Documents))
	var out strings.Builder
	for _, doc := range bundle.Documents {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		if strings.TrimSpace(doc.Kind) == "" || strings.TrimSpace(doc.Title) == "" || (doc.Status != "draft" && doc.Status != "stable" && doc.Status != "deprecated") {
			return "", fmt.Errorf("source knowledge %q has invalid kind, title or status", doc.ID)
		}
		if err := knowledgeValidatePath(doc.ID); err != nil {
			return "", err
		}
		name := filepath.FromSlash(doc.ID)
		if _, exists := files[name]; exists {
			return "", fmt.Errorf("duplicate source knowledge path %q", doc.ID)
		}
		data, err := storage.ReadBoundedRegularFile(ctx, sourceRoot, name, knowledgeMaxDocumentBytes)
		if err != nil {
			return "", fmt.Errorf("read source knowledge %s: %w", doc.ID, err)
		}
		latest, err := ParseKnowledgeDocument(doc.ID, string(data))
		if err != nil {
			return "", err
		}
		if RenderKnowledgeDocument(latest) != RenderKnowledgeDocument(doc) {
			return "", fmt.Errorf("source knowledge changed while reading: %s", doc.ID)
		}
		files[name] = data
	}
	origin, err := conventionalImportOrigin(checkout.Directory)
	if err != nil {
		return "", err
	}
	if err := storage.CheckNewFiles(ctx, checkout.Directory, origin, files); err != nil {
		return "", err
	}
	paths := make([]string, 0, len(files))
	for name := range files {
		paths = append(paths, filepath.Join(origin, name))
	}
	checkIgnored := func() error {
		if ops.CheckIgnored != nil {
			return ops.CheckIgnored(ctx, checkout.Directory, paths)
		}
		return checkKnowledgeGitIgnore(ctx, knowledgeGitRead(ctx, checkout.Directory, "check-ignore", "--no-index", "-q", "--stdin", "-z"), paths)
	}
	if err := checkIgnored(); err != nil {
		return "", err
	}
	for _, doc := range bundle.Documents {
		fmt.Fprintf(&out, "%s -> okf://%s/%s/%s\n", doc.ID, public, filepath.ToSlash(origin), doc.ID)
	}
	if apply {
		current, err := ops.git().Resolve(ctx, directory)
		if err != nil {
			return "", err
		}
		if current.ID != checkout.ID || current.Upstream != checkout.Upstream {
			return "", fmt.Errorf("checkout repository changed before import")
		}
		currentPublic, err := ops.graphPublicNamespace(ctx, current.Directory, false)
		if err != nil {
			return "", err
		}
		if currentPublic != public {
			return "", fmt.Errorf("checkout origin changed before import")
		}
		again, err := conventionalImportOrigin(checkout.Directory)
		if err != nil {
			return "", err
		}
		if again != origin {
			return "", fmt.Errorf("knowledge destination changed after preview")
		}
		if err := checkIgnored(); err != nil {
			return "", err
		}
		if err := storage.WriteNewFiles(ctx, checkout.Directory, origin, files); err != nil {
			return "", err
		}
		fmt.Fprintf(&out, "Imported %d concepts into %s; commit the files to retain them.\n", len(files), filepath.ToSlash(origin))
	} else {
		fmt.Fprintf(&out, "Preview: %d concepts; pass --apply to create files.\n", len(files))
	}
	return out.String(), nil
}

// conventionalImportOrigin matches the authored loader's physical origin,
// including an in-checkout symlink, without creating missing directories.
func conventionalImportOrigin(checkout string) (string, error) {
	parent := filepath.Join(checkout, ".agents")
	if _, err := os.Lstat(parent); err == nil {
		resolved, err := resolveFilesystemPath(parent)
		if err != nil {
			return "", err
		}
		parent = resolved
	} else if !os.IsNotExist(err) {
		return "", err
	}
	if !knowledgeContained(checkout, parent) {
		return "", fmt.Errorf("conventional knowledge bundle is outside the selected checkout")
	}
	target := filepath.Join(parent, "knowledge")
	if _, err := os.Lstat(target); err == nil {
		resolved, err := resolveFilesystemPath(target)
		if err != nil {
			return "", err
		}
		target = resolved
	} else if !os.IsNotExist(err) {
		return "", err
	}
	if !knowledgeContained(checkout, target) {
		return "", fmt.Errorf("conventional knowledge bundle is outside the selected checkout")
	}
	info, err := os.Stat(target)
	if err == nil && !info.IsDir() {
		return "", fmt.Errorf("conventional knowledge bundle is not a directory")
	}
	if err != nil && !os.IsNotExist(err) {
		return "", err
	}
	origin, err := filepath.Rel(checkout, target)
	if err != nil {
		return "", err
	}
	return origin, nil
}

// checkKnowledgeGitIgnore checks literal checkout-relative paths using the
// caller's read-only git command and its intended environment.
func checkKnowledgeGitIgnore(ctx context.Context, command *exec.Cmd, paths []string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(paths) == 0 {
		return nil
	}
	var input bytes.Buffer
	for _, path := range paths {
		input.WriteString(path)
		input.WriteByte(0)
	}
	command.Stdin = &input
	if err := command.Run(); err == nil {
		return errors.New("a knowledge import file is Git-ignored")
	} else {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 1 {
			return fmt.Errorf("check knowledge file ignore: %w", err)
		}
	}
	return nil
}
