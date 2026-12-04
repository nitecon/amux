package worktrees

// Worktrees manages task checkouts for a Git checkout.
type Worktrees struct {
	directory string
}

// New binds worktree operations to a checkout directory.
func New(directory string) *Worktrees {
	return &Worktrees{directory: directory}
}
