package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/nitecon/amux/identity/agent"
	projectid "github.com/nitecon/amux/identity/project"
)

// TaskCheckoutBinding records the Git destination selected before first publication.
type TaskCheckoutBinding struct {
	Repository      string `json:"repository"`
	Remote          string `json:"remote"`
	Branch          string `json:"branch"`
	Prefix          string `json:"prefix"`
	DefaultBranch   string `json:"default_branch"`
	LargeRepository bool   `json:"large_repository"`
	Published       bool   `json:"published"`
}

func migrateTaskCheckoutBindings(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS task_checkout_bindings (
 task_id TEXT PRIMARY KEY REFERENCES tasks(id) ON DELETE CASCADE, repository TEXT NOT NULL,
 remote TEXT NOT NULL, branch TEXT NOT NULL, prefix TEXT NOT NULL, default_branch TEXT NOT NULL,
 large_repository INTEGER NOT NULL, published INTEGER NOT NULL);
 CREATE TABLE IF NOT EXISTS large_project_repositories (
 project_ident TEXT NOT NULL REFERENCES projects(ident) ON DELETE CASCADE, repository TEXT NOT NULL,
 PRIMARY KEY (project_ident,repository))`)
	return err
}

// ObserveLargeRepository records the measured size class for the project's
// current repository. A host with fewer downloaded objects cannot clear it.
func (s *Store) ObserveLargeRepository(ctx context.Context, project, repository string) error {
	return s.taskMutation(ctx, nil, func(tx *sql.Tx, _ *agent.Origin) error {
		selected, err := getProject(ctx, tx, project)
		if err != nil {
			return err
		}
		if selected == nil || selected.ArchivedAt != nil || repository == "" || repository != canonicalProjectRepository(selected) {
			return ErrTargetBinding
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO large_project_repositories(project_ident,repository)
 VALUES(?,?) ON CONFLICT(project_ident,repository) DO NOTHING`, project, repository)
		return err
	})
}

func canonicalProjectRepository(project *Project) string {
	if project.CanonicalRemote == nil {
		return ""
	}
	repository, _ := projectid.CanonicalRemote(*project.CanonicalRemote)
	return repository
}

func isLargeProjectRepository(ctx context.Context, q queryer, project, repository string) (bool, error) {
	var large bool
	err := q.QueryRowContext(ctx, `SELECT EXISTS (
 SELECT 1 FROM large_project_repositories WHERE project_ident=? AND repository=?)`, project, repository).Scan(&large)
	return large, err
}

func readTaskCheckoutBinding(ctx context.Context, q queryer, project, id string) (*TaskCheckoutBinding, error) {
	var b TaskCheckoutBinding
	err := q.QueryRowContext(ctx, `SELECT b.repository,b.remote,b.branch,b.prefix,b.default_branch,b.large_repository,b.published
 FROM tasks t JOIN task_checkout_bindings b ON b.task_id=t.id WHERE t.project_ident=? AND t.id=?`, project, id).Scan(&b.Repository, &b.Remote, &b.Branch, &b.Prefix, &b.DefaultBranch, &b.LargeRepository, &b.Published)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &b, nil
}

func (s *Store) TaskCheckoutBinding(ctx context.Context, project, id string) (*TaskCheckoutBinding, error) {
	task, err := readTask(ctx, s.db, project, id)
	if err != nil {
		return nil, err
	}
	if task == nil {
		return nil, ErrTaskNotFound
	}
	return readTaskCheckoutBinding(ctx, s.db, project, id)
}

func (s *Store) BindTaskCheckout(ctx context.Context, project, id string, b TaskCheckoutBinding, actor *agent.Origin) (*TaskCheckoutBinding, error) {
	if b.Repository == "" || b.Remote == "" || b.DefaultBranch == "" || b.Branch == "" ||
		(b.LargeRepository && b.Branch != b.DefaultBranch) || (!b.LargeRepository && b.Branch != b.Prefix+id) {
		return nil, fmt.Errorf("%w: invalid task checkout destination", ErrTaskConflict)
	}
	err := s.taskMutation(ctx, actor, func(tx *sql.Tx, owner *agent.Origin) error {
		task, err := readTask(ctx, tx, project, id)
		if err != nil {
			return err
		}
		if task == nil {
			return ErrTaskNotFound
		}
		if owner == nil || task.OwnerOrigin == nil || *owner != *task.OwnerOrigin || !IsActiveTaskStatus(task.Status) {
			return ErrTaskOwnership
		}
		repo, err := getProject(ctx, tx, task.ProjectIdent)
		if err != nil {
			return err
		}
		if repo == nil || (repo.CanonicalRemote != nil && canonicalProjectRepository(repo) != b.Repository) {
			return fmt.Errorf("%w: checkout repository differs from the assigned project", ErrTaskConflict)
		}
		old, err := readTaskCheckoutBinding(ctx, tx, project, id)
		if err != nil {
			return err
		}
		if old != nil {
			published := old.Published
			old.Published = b.Published
			if *old != b {
				return fmt.Errorf("%w: checkout destination is already bound", ErrTaskConflict)
			}
			if published || !b.Published {
				b.Published = published
				return nil
			}
		}
		if !b.LargeRepository {
			large, err := isLargeProjectRepository(ctx, tx, project, b.Repository)
			if err != nil {
				return err
			}
			if large {
				return fmt.Errorf("%w: project now uses its default branch", ErrTaskConflict)
			}
		}
		if old != nil {
			_, err = tx.ExecContext(ctx, "UPDATE task_checkout_bindings SET published=1 WHERE task_id=?", id)
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO task_checkout_bindings(task_id,repository,remote,branch,prefix,default_branch,large_repository,published) VALUES(?,?,?,?,?,?,?,?)`, id, b.Repository, b.Remote, b.Branch, b.Prefix, b.DefaultBranch, b.LargeRepository, b.Published)
		return err
	})
	if err != nil {
		return nil, err
	}
	return &b, nil
}
