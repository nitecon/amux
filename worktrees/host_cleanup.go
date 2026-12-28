package worktrees

import (
	"context"
	"errors"

	"github.com/nitecon/amux/config"
)

// CleanupHost retires the idle task worktrees of every project checkout on this host.
// branches also deletes the origin branches of finished tasks.
func CleanupHost(ctx context.Context, client CleanupClient, branches bool) error {
	settings := config.Get()
	root, err := WorktreeRoot(settings.ProjectsDirectory, settings.WorktreesDirectory)
	if err != nil {
		return err
	}
	roots := []string{root}
	if settings.WorktreesDirectory == "" && settings.ProjectsDirectory != "" {
		fallback, fallbackErr := WorktreeRoot("", "")
		if fallbackErr != nil {
			return fallbackErr
		}
		roots = append(roots, fallback)
	}
	var errs []error
	for _, root := range roots {
		for project, checkout := range settings.Projects {
			options := CleanupOptions{Client: client, Root: root, Project: project, Branches: branches}
			if err := New(checkout).Cleanup(ctx, options); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}
