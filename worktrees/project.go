package worktrees

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/nitecon/amux/client/control"
	"github.com/nitecon/amux/config"
	projectid "github.com/nitecon/amux/identity/project"
)

// ErrNoProject reports that no gateway project could be selected.
var ErrNoProject = errors.New("no gateway project selected: pass --project, run inside a bound Amux worker (AMUX_GATEWAY_PROJECT), or run from an Amux-owned project checkout or task worktree")

// ErrCheckoutInUse reports a checkout another run holds. It frees itself when that run ends.
var ErrCheckoutInUse = errors.New("checkout is in use")

// ResolveProject selects the gateway project for a command. An explicit
// project wins, then the bound worker environment, then the Amux-owned
// checkout containing the working directory.
func ResolveProject(ctx context.Context, explicit string) (string, error) {
	if project := projectid.NormalizeIdent(explicit); project != "" {
		return project, nil
	}
	if project := projectid.NormalizeIdent(os.Getenv("AMUX_GATEWAY_PROJECT")); project != "" {
		return project, nil
	}
	if project := checkoutProject(ctx); project != "" {
		return project, nil
	}
	return "", ErrNoProject
}

// checkoutProject maps the working directory to a gateway project through the
// records Amux itself keeps: managed task worktrees, the device's project
// checkouts, and the running client's resolved bindings. It never reads the
// directory name of a checkout or its Git remote.
func checkoutProject(ctx context.Context) string {
	directory, err := os.Getwd()
	if err != nil {
		return ""
	}
	if directory, err = projectid.CanonicalDirectory(directory); err != nil {
		return ""
	}
	// Commands resolve the project before they load the active settings, so
	// read the device files directly instead of publishing them here.
	path, err := config.DefaultClientPath()
	if err != nil {
		return ""
	}
	settings, err := config.ReadClient(path)
	if err != nil {
		return ""
	}
	if project := taskWorktreeProject(ctx, settings, directory); project != "" {
		return project
	}
	if project := containingCheckout(settings.Projects, directory); project != "" {
		return project
	}
	// Checkouts matched under projects_directory are bound by the running
	// client and are not written to the device file.
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	workspace, err := control.LoadWorkspace(ctx, path)
	if err != nil {
		return ""
	}
	return containingCheckout(workspace.Projects, directory)
}

// taskWorktreeProject recognizes ROOT/PROJECT/TASK as provisioned by
// TaskWorktreePath and confirms the managed worktree marker.
func taskWorktreeProject(ctx context.Context, settings config.Client, directory string) string {
	roots := make([]string, 0, 2)
	if root, err := WorktreeRoot(settings.ProjectsDirectory, settings.WorktreesDirectory); err == nil {
		roots = append(roots, root)
	}
	if fallback, err := WorktreeRoot("", ""); err == nil {
		roots = append(roots, fallback)
	}
	for _, root := range roots {
		if resolved, err := filepath.EvalSymlinks(root); err == nil {
			root = resolved
		}
		relative, err := filepath.Rel(root, directory)
		if err != nil || !filepath.IsLocal(relative) {
			continue
		}
		parts := strings.Split(relative, string(filepath.Separator))
		if len(parts) < 2 {
			continue
		}
		if id, err := uuid.Parse(parts[1]); err != nil || id.String() != parts[1] {
			continue
		}
		if New(filepath.Join(root, parts[0], parts[1])).IsManagedWorktree(ctx) {
			return projectid.NormalizeIdent(parts[0])
		}
	}
	return ""
}

// containingCheckout returns the project whose checkout contains directory,
// preferring the deepest checkout.
func containingCheckout(checkouts map[string]string, directory string) string {
	project, depth := "", -1
	for id, checkout := range checkouts {
		if resolved, err := filepath.EvalSymlinks(checkout); err == nil {
			checkout = resolved
		}
		if filepathWithin(checkout, directory) && len(checkout) > depth {
			project, depth = projectid.NormalizeIdent(id), len(checkout)
		}
	}
	return project
}
