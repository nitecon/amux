package worktrees

import (
	"context"

	projectid "github.com/nitecon/amux/identity/project"
)

// Worktrees manages task checkouts for a Git checkout.
type Worktrees struct {
	directory  string
	observeGit func(context.Context, string, ...string) (string, error)
}

// New binds worktree operations to a checkout directory.
func New(directory string) *Worktrees {
	return &Worktrees{directory: directory, observeGit: projectid.ObserveGit}
}

func (w *Worktrees) at(directory string) *Worktrees {
	return &Worktrees{directory: directory, observeGit: w.observeGit}
}

func (w *Worktrees) readGit(ctx context.Context, directory string, args ...string) (string, error) {
	if w.observeGit != nil {
		return w.observeGit(ctx, directory, args...)
	}
	return projectid.ObserveGit(ctx, directory, args...)
}
