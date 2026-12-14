package worktrees

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"

	"github.com/nitecon/amux/config"
	"github.com/nitecon/amux/storage"
)

// CleanupHost applies the host's shared worktree limit across its project checkouts.
func CleanupHost(ctx context.Context, client CleanupClient, pools []storage.WorkerPool, run storage.WorkerRun) error {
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
	managedCount := 0
	for _, candidateRoot := range roots {
		for project := range settings.Projects {
			entries, readErr := os.ReadDir(filepath.Join(candidateRoot, project))
			if os.IsNotExist(readErr) {
				continue
			}
			if readErr != nil {
				return readErr
			}
			// Best-effort count for pressure only; Cleanup reports any worktree whose
			// inspection fails, with its path and Git operation.
			for _, entry := range entries {
				if entry.IsDir() && New(filepath.Join(candidateRoot, project, entry.Name())).IsManagedWorktree(ctx) {
					managedCount++
				}
			}
		}
	}
	slots := 0
	for _, pool := range pools {
		checkout, configured := settings.Projects[pool.Project]
		if configured && !settings.ExcludedProjects[pool.Project] &&
			filepath.Clean(checkout) == filepath.Clean(pool.Directory) && slices.Contains(settings.Providers, pool.Provider) {
			slots += pool.SlotCount
		}
	}
	var errs []error
	for _, root := range roots {
		for project, checkout := range settings.Projects {
			options := CleanupOptions{Client: client, Root: root, Project: project,
				Slots: slots, ManagedCount: managedCount, RetireBranches: run.ID == ""}
			if project == run.Project {
				options.Run = run
			}
			if err := New(checkout).Cleanup(ctx, options); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}
