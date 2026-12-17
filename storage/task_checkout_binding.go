package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	projectid "github.com/nitecon/amux/identity/project"
	"github.com/nitecon/amux/worker/identity/agent"
)

var ErrTaskCheckoutPrerequisite = errors.New("waiting for task checkout prerequisite")
var ErrTaskCheckoutEvidence = errors.New("cannot verify task checkout evidence")
var errMissingReviewSubmission = fmt.Errorf("%w: unreviewable", ErrTaskCheckoutEvidence)

// TaskCheckoutBinding records the Git destination selected before first publication.
type TaskCheckoutBinding struct {
	Repository        string `json:"repository"`
	Remote            string `json:"remote"`
	Branch            string `json:"branch"`
	Prefix            string `json:"prefix"`
	DefaultBranch     string `json:"default_branch"`
	LargeRepository   bool   `json:"large_repository"`
	Published         bool   `json:"published"`
	BaseBranch        string `json:"base_branch,omitempty"`
	RequiredCommit    string `json:"required_commit,omitempty"`
	IntegrationTarget string `json:"integration_target,omitempty"`
}

func migrateTaskCheckoutBindings(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS task_checkout_bindings (
 task_id TEXT PRIMARY KEY REFERENCES tasks(id) ON DELETE CASCADE, repository TEXT NOT NULL,
 remote TEXT NOT NULL, branch TEXT NOT NULL, prefix TEXT NOT NULL, default_branch TEXT NOT NULL,
 large_repository INTEGER NOT NULL, published INTEGER NOT NULL);
 CREATE TABLE IF NOT EXISTS large_project_repositories (
 project_ident TEXT NOT NULL REFERENCES projects(ident) ON DELETE CASCADE, repository TEXT NOT NULL,
 PRIMARY KEY (project_ident,repository));
 CREATE TABLE IF NOT EXISTS task_checkout_resolution (
 task_id TEXT PRIMARY KEY REFERENCES task_checkout_bindings(task_id) ON DELETE CASCADE,
 base_branch TEXT NOT NULL, required_commit TEXT NOT NULL, integration_target TEXT NOT NULL)`)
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
	err := q.QueryRowContext(ctx, `SELECT b.repository,b.remote,b.branch,b.prefix,b.default_branch,b.large_repository,b.published,
 COALESCE(r.base_branch,''),COALESCE(r.required_commit,''),COALESCE(r.integration_target,'')
 FROM tasks t JOIN task_checkout_bindings b ON b.task_id=t.id
 LEFT JOIN task_checkout_resolution r ON r.task_id=b.task_id WHERE t.project_ident=? AND t.id=?`, project, id).Scan(&b.Repository, &b.Remote, &b.Branch, &b.Prefix, &b.DefaultBranch, &b.LargeRepository, &b.Published, &b.BaseBranch, &b.RequiredCommit, &b.IntegrationTarget)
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
	var parked error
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
			if old.Repository != b.Repository || old.Remote != b.Remote || old.Branch != b.Branch ||
				old.Prefix != b.Prefix || old.DefaultBranch != b.DefaultBranch || old.LargeRepository != b.LargeRepository {
				return fmt.Errorf("%w: checkout destination is already bound", ErrTaskConflict)
			}
			b.Published = b.Published || old.Published
		}
		if old != nil && old.BaseBranch != "" {
			b.BaseBranch, b.RequiredCommit, b.IntegrationTarget = old.BaseBranch, old.RequiredCommit, old.IntegrationTarget
		} else if err := resolveTaskCheckout(ctx, tx, task, &b); err != nil {
			if errors.Is(err, errMissingReviewSubmission) {
				parked = err
				return parkMissingReview(ctx, tx, task)
			}
			return err
		}
		if err := CheckTaskBranchRetirement(ctx, tx, b.Repository, b.Branch, b.BaseBranch, b.IntegrationTarget); err != nil {
			if errors.Is(err, ErrTaskBranchRetired) {
				return fmt.Errorf("%w: %w", ErrTaskCheckoutEvidence, err)
			}
			return err
		}
		if !b.LargeRepository && (old == nil || !old.Published && b.Published) {
			large, err := isLargeProjectRepository(ctx, tx, project, b.Repository)
			if err != nil {
				return err
			}
			if large {
				return fmt.Errorf("%w: project now uses its default branch", ErrTaskConflict)
			}
		}
		if old != nil {
			_, err = tx.ExecContext(ctx, "UPDATE task_checkout_bindings SET published=? WHERE task_id=?", b.Published, id)
		} else {
			_, err = tx.ExecContext(ctx, `INSERT INTO task_checkout_bindings(task_id,repository,remote,branch,prefix,default_branch,large_repository,published) VALUES(?,?,?,?,?,?,?,?)`, id, b.Repository, b.Remote, b.Branch, b.Prefix, b.DefaultBranch, b.LargeRepository, b.Published)
		}
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO task_checkout_resolution(task_id,base_branch,required_commit,integration_target) VALUES(?,?,?,?)
 ON CONFLICT(task_id) DO NOTHING`, id, b.BaseBranch, b.RequiredCommit, b.IntegrationTarget)
		return err
	})
	if err != nil {
		return nil, err
	}
	if parked != nil {
		return nil, parked
	}
	return &b, nil
}

func legacyTaskSubmission(ctx context.Context, q queryer, id string) (string, error) {
	var line string
	err := q.QueryRowContext(ctx, `SELECT content FROM task_comments WHERE task_id=? AND author_type='agent'
 AND content LIKE 'Work submitted: %' ORDER BY created_at DESC,rowid DESC LIMIT 1`, id).Scan(&line)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	line, _, _ = strings.Cut(line, "\n")
	commit := strings.TrimSpace(strings.TrimPrefix(line, "Work submitted: "))
	if !gitCommitSHA.MatchString(commit) {
		return "", fmt.Errorf("%w: task %s has a legacy submission without a full commit ID", ErrTaskCheckoutEvidence, id)
	}
	return commit, nil
}

func resolveTaskCheckout(ctx context.Context, q *sql.Tx, task *Task, b *TaskCheckoutBinding) error {
	b.BaseBranch, b.RequiredCommit, b.IntegrationTarget = b.DefaultBranch, "", b.DefaultBranch
	if task.CheckoutCommit != "" && task.IntegrationEvaluation {
		b.BaseBranch, b.RequiredCommit = task.CheckoutBaseBranch, task.CheckoutCommit
		b.IntegrationTarget = task.CheckoutBaseBranch
		return nil
	}
	if task.Submission != nil {
		b.IntegrationTarget = task.Submission.Target
	}
	if task.Parent == nil || task.Parent.ProjectIdent != task.ProjectIdent {
		if task.CheckoutCommit != "" {
			b.BaseBranch, b.RequiredCommit = task.CheckoutBaseBranch, task.CheckoutCommit
		}
		return nil
	}
	parent, err := readTask(ctx, q, task.ProjectIdent, task.Parent.ID)
	if err != nil || parent == nil {
		return err
	}
	parentBinding, err := readTaskCheckoutBinding(ctx, q, parent.ProjectIdent, parent.ID)
	if err != nil {
		return err
	}
	if parentBinding != nil && (parentBinding.Repository != b.Repository || parentBinding.Remote != b.Remote) {
		return fmt.Errorf("%w: parent checkout repository differs", ErrTaskConflict)
	}
	review := hasLabel(task.Labels, "task-review")
	var commit string
	if task.CheckoutCommit != "" {
		commit = task.CheckoutCommit
	} else if parent.Submission != nil {
		commit = parent.Submission.Commit
	} else if review || parent.Status == "done" {
		commit, err = legacyTaskSubmission(ctx, q, parent.ID)
		if err != nil {
			return err
		}
	}
	switch {
	case review:
		if commit == "" {
			if parent.Status == "done" || parent.Status == "cancelled" {
				return fmt.Errorf("%w: parent task %s has no submitted commit", errMissingReviewSubmission, parent.ID)
			}
			return fmt.Errorf("%w: parent task %s has no submitted commit", ErrTaskCheckoutPrerequisite, parent.ID)
		}
		b.RequiredCommit = commit
		if parent.Submission != nil {
			b.IntegrationTarget = parent.Submission.Target
		} else if parentBinding != nil && parentBinding.IntegrationTarget != "" {
			b.IntegrationTarget = parentBinding.IntegrationTarget
		}
		b.IntegrationTarget, err = survivingTaskCheckoutTarget(ctx, q, parent, b.IntegrationTarget)
		if err != nil {
			return err
		}
		if parent.Status == "done" {
			b.BaseBranch = b.IntegrationTarget
		} else if task.CheckoutBaseBranch != "" {
			b.BaseBranch = task.CheckoutBaseBranch
		} else if parent.Submission != nil {
			b.BaseBranch = parent.Submission.Branch
		} else if parentBinding != nil && parentBinding.Published {
			b.BaseBranch = parentBinding.Branch
		} else if !b.LargeRepository && parent.Status != "done" {
			b.BaseBranch = b.Prefix + parent.ID
		}
	case parent.Status == "done":
		if parent.Submission == nil && commit == "" && parent.TaskType == "software" {
			return fmt.Errorf("%w: completed software parent task %s has no verifiable published submission", ErrTaskCheckoutEvidence, parent.ID)
		}
		b.RequiredCommit = commit
		if parent.MergedCommit != "" {
			b.RequiredCommit = parent.MergedCommit
		}
		if parent.Submission != nil {
			b.BaseBranch = parent.Submission.Target
		} else if parentBinding != nil && parentBinding.IntegrationTarget != "" {
			b.BaseBranch = parentBinding.IntegrationTarget
		}
		b.BaseBranch, err = survivingTaskCheckoutTarget(ctx, q, parent, b.BaseBranch)
		if err != nil {
			return err
		}
		if task.Submission == nil && !b.LargeRepository {
			b.IntegrationTarget = b.BaseBranch
		}
	case b.LargeRepository:
		return nil
	case parent.Status == "cancelled":
		return fmt.Errorf("%w: parent task %s was cancelled before the child checkout was resolved", ErrTaskCheckoutEvidence, parent.ID)
	case parentBinding != nil && parentBinding.Published:
		b.BaseBranch = parentBinding.Branch
		if task.Submission == nil {
			b.IntegrationTarget = b.BaseBranch
		}
	default:
		return fmt.Errorf("%w: parent task %s has no published checkout branch", ErrTaskCheckoutPrerequisite, parent.ID)
	}
	return nil
}

func survivingTaskCheckoutTarget(ctx context.Context, q queryer, parent *Task, target string) (string, error) {
	for parent.Parent != nil && parent.Parent.ProjectIdent == parent.ProjectIdent {
		ancestor, err := readTask(ctx, q, parent.ProjectIdent, parent.Parent.ID)
		if err != nil {
			return "", err
		}
		if ancestor == nil {
			break
		}
		parent = ancestor
		if ancestor.Status != "done" || ancestor.Submission == nil || ancestor.Submission.Branch != target ||
			ancestor.Submission.Target == target {
			continue
		}
		target = ancestor.Submission.Target
	}
	return target, nil
}

func parkMissingReview(ctx context.Context, tx *sql.Tx, task *Task) error {
	if _, err := resolveCheckoutQuestions(ctx, tx, task.ID); err != nil {
		return err
	}
	reason := fmt.Sprintf("Parent task %s has no submitted commit. Provide the commit to review or close this review.", task.Parent.ID)
	_, err := applyTaskWorkflow(ctx, tx, task, TaskWorkflowUpdate{Status: "user_review", ReviewAction: &reason}, task.OwnerOrigin, false)
	return err
}

// Recheck blocked reviews even if their worker has disappeared.
func parkBlockedReview(ctx context.Context, tx *sql.Tx, task *Task) (bool, error) {
	if task.CheckoutBlock == nil || task.Parent == nil || !hasLabel(task.Labels, "task-review") {
		return false, nil
	}
	binding, err := readTaskCheckoutBinding(ctx, tx, task.ProjectIdent, task.ID)
	if err != nil || (binding != nil && binding.RequiredCommit != "") {
		return false, err
	}
	probe := TaskCheckoutBinding{}
	parentBinding, err := readTaskCheckoutBinding(ctx, tx, task.Parent.ProjectIdent, task.Parent.ID)
	if err != nil {
		return false, err
	}
	if parentBinding != nil {
		probe.Repository = parentBinding.Repository
		probe.Remote = parentBinding.Remote
	}
	err = resolveTaskCheckout(ctx, tx, task, &probe)
	if errors.Is(err, errMissingReviewSubmission) {
		return true, parkMissingReview(ctx, tx, task)
	}
	if errors.Is(err, ErrTaskCheckoutEvidence) || errors.Is(err, ErrTaskCheckoutPrerequisite) || errors.Is(err, ErrTaskConflict) {
		return false, nil
	}
	return false, err
}
