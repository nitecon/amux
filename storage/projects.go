package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nitecon/amux/eventbus"
	projectid "github.com/nitecon/amux/identity/project"
)

// Project preserves the Rust gateway's project JSON and nullable metadata.
type Project struct {
	Ident           string  `json:"ident"`
	ChannelName     string  `json:"channel_name"`
	RoomID          string  `json:"room_id"`
	LastMsgID       *string `json:"last_msg_id"`
	CreatedAt       int64   `json:"created_at"`
	RepoProvider    *string `json:"repo_provider"`
	RepoNamespace   *string `json:"repo_namespace"`
	RepoName        *string `json:"repo_name"`
	RepoFullName    *string `json:"repo_full_name"`
	Kind            string  `json:"kind"`
	ArchivedAt      *int64  `json:"archived_at"`
	CanonicalRemote *string `json:"canonical_remote"`
	ReleasePending  bool    `json:"release_pending,omitempty"`
}

const projectColumns = "ident,channel_name,room_id,last_msg_id,created_at,repo_provider,repo_namespace,repo_name,repo_full_name,COALESCE(kind,'repo'),archived_at,canonical_remote,COALESCE((SELECT pending FROM project_release_waits WHERE project_ident=projects.ident),0)"

type scanner interface{ Scan(...any) error }

func scanProject(row scanner) (*Project, error) {
	var p Project
	err := row.Scan(&p.Ident, &p.ChannelName, &p.RoomID, &p.LastMsgID, &p.CreatedAt, &p.RepoProvider, &p.RepoNamespace, &p.RepoName, &p.RepoFullName, &p.Kind, &p.ArchivedAt, &p.CanonicalRemote, &p.ReleasePending)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &p, nil
}
func getProject(ctx context.Context, q queryer, ident string) (*Project, error) {
	return scanProject(q.QueryRowContext(ctx, "SELECT "+projectColumns+" FROM projects WHERE ident=?", projectid.NormalizeIdent(ident)))
}
func (s *Store) SetReleasePending(ctx context.Context, project string, pending bool) error {
	result, err := s.db.ExecContext(ctx, `INSERT INTO project_release_waits(project_ident,pending)
 SELECT ident,? FROM projects WHERE ident=? AND archived_at IS NULL
 ON CONFLICT(project_ident) DO UPDATE SET pending=excluded.pending`, pending, projectid.NormalizeIdent(project))
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err == nil && count == 0 {
		return ErrTaskNotFound
	}
	return err
}

// CreateReadyReleaseTasks consumes idle projects' release requests and records
// their tasks in the same transaction as the final queue check.
func (s *Store) CreateReadyReleaseTasks(ctx context.Context, title, specification string) error {
	tx, err := s.BeginTaskScheduleTx(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	rows, err := tx.tx.QueryContext(ctx, `DELETE FROM project_release_waits
 WHERE pending=1 AND NOT EXISTS (SELECT 1 FROM tasks
 WHERE tasks.project_ident=project_release_waits.project_ident AND status NOT IN ('done','cancelled'))
 AND NOT EXISTS (SELECT 1 FROM task_review_outbox o JOIN tasks t ON t.id=o.source_task_id
   WHERE t.project_ident=project_release_waits.project_ident)
 AND NOT EXISTS (SELECT 1 FROM router_task_outbox o JOIN tasks t ON t.id=json_extract(o.task_json,'$.id')
   WHERE o.project=project_release_waits.project_ident AND o.kind='completed' AND t.task_type='software'
     AND t.done_at=json_extract(o.task_json,'$.done_at'))
 AND NOT EXISTS (SELECT 1 FROM router_deliveries d JOIN router_events e ON e.seq=d.event_seq
   WHERE d.plugin='review' AND d.state IN ('pending','running','retrying') AND e.id='task.completed'
     AND json_extract(e.payload,'$.project')=project_release_waits.project_ident)
 RETURNING project_ident`)
	if err != nil {
		return err
	}
	defer rows.Close()
	var projects []string
	for rows.Next() {
		var project string
		if err := rows.Scan(&project); err != nil {
			return err
		}
		projects = append(projects, project)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, project := range projects {
		_, insertErr, txErr := tx.InsertTask(ctx, TaskInsert{Project: project, Title: title, Details: &specification, Reporter: "user"}, TaskRouting{Mode: "auto"})
		if err := errors.Join(insertErr, txErr); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) Project(ctx context.Context, ident string) (*Project, error) {
	return getProject(ctx, s.db, ident)
}
func readProjects(ctx context.Context, q queryer, hideGlobal bool) ([]Project, error) {
	statement := "SELECT " + projectColumns + " FROM projects"
	if hideGlobal {
		statement += " WHERE ident!='__global__'"
	}
	rows, err := q.QueryContext(ctx, statement)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []Project{}
	for rows.Next() {
		p, err := scanProject(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, *p)
	}
	return result, rows.Err()
}
func (s *Store) Projects(ctx context.Context) ([]Project, error) {
	return readProjects(ctx, s.db, true)
}

// AllProjects includes the reserved global project for server transport setup.
func (s *Store) AllProjects(ctx context.Context) ([]Project, error) {
	return readProjects(ctx, s.db, false)
}
func normalizeOptional(p *string) *string {
	if p == nil {
		return nil
	}
	s := projectid.NormalizeIdent(*p)
	if s == "" {
		return nil
	}
	return &s
}
func ptr(s string) *string { return &s }

func mappingAvailable(ctx context.Context, q queryer, ident string, provider, fullName *string) error {
	if fullName == nil {
		return nil
	}
	p := ""
	if provider != nil {
		p = *provider
	}
	var conflict string
	err := q.QueryRowContext(ctx, "SELECT ident FROM projects WHERE ident!=? AND COALESCE(repo_provider,'')=? AND repo_full_name=? LIMIT 1", ident, p, *fullName).Scan(&conflict)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return fmt.Errorf("repository already mapped to project %q", conflict)
}

// InsertProject atomically inserts its normalized identity and initial cursor.
// Re-registering an existing identity does not overwrite its stored data.
func (s *Store) InsertProject(ctx context.Context, p Project) error {
	return s.RegisterProject(ctx, p, false)
}

func (s *Store) RegisterProject(ctx context.Context, p Project, recreate bool) error {
	p.Ident = projectid.NormalizeIdent(p.Ident)
	p.RepoProvider = normalizeOptional(p.RepoProvider)
	p.RepoNamespace = normalizeOptional(p.RepoNamespace)
	p.RepoName = normalizeOptional(p.RepoName)
	p.RepoFullName = normalizeOptional(p.RepoFullName)
	if p.RepoFullName == nil && p.RepoNamespace != nil && p.RepoName != nil {
		p.RepoFullName = ptr(*p.RepoNamespace + "/" + *p.RepoName)
	}
	if p.Kind == "" {
		p.Kind = "repo"
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if recreate {
		if _, err := tx.ExecContext(ctx, "DELETE FROM amux_deleted_projects WHERE ident=?", p.Ident); err != nil {
			return err
		}
	} else {
		var deleted bool
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM amux_deleted_projects WHERE ident=?)", p.Ident).Scan(&deleted); err != nil {
			return err
		}
		if deleted {
			return ErrProjectDeleted
		}
	}
	if err := mappingAvailable(ctx, tx, p.Ident, p.RepoProvider, p.RepoFullName); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO projects(ident,channel_name,room_id,last_msg_id,created_at,repo_provider,repo_namespace,repo_name,repo_full_name,kind,archived_at,canonical_remote) VALUES(?,?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(ident) DO NOTHING`, p.Ident, p.ChannelName, p.RoomID, p.LastMsgID, p.CreatedAt, p.RepoProvider, p.RepoNamespace, p.RepoName, p.RepoFullName, p.Kind, p.ArchivedAt, p.CanonicalRemote); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO cursors(project_ident,last_read_id,updated_at) VALUES(?,0,?) ON CONFLICT(project_ident) DO NOTHING", p.Ident, p.CreatedAt); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	_ = s.bus.Publish(eventbus.Event{Topic: eventbus.ProjectChanged})
	return nil
}

func (s *Store) UpdateRepoMapping(ctx context.Context, ident, provider, namespace, name string) (*Project, error) {
	return s.updateRepoMapping(ctx, ident, provider, namespace, name, nil)
}

// UpdateRepository stores a complete, explicitly selected repository binding.
func (s *Store) UpdateRepository(ctx context.Context, ident string, repo projectid.RepoRef) (*Project, error) {
	return s.updateRepoMapping(ctx, ident, repo.Provider, repo.Namespace, repo.Name, &repo.Canonical)
}

func (s *Store) updateRepoMapping(ctx context.Context, ident, provider, namespace, name string, canonical *string) (*Project, error) {
	ident = projectid.NormalizeIdent(ident)
	provider = projectid.NormalizeIdent(provider)
	namespace = projectid.NormalizeIdent(namespace)
	name = projectid.NormalizeIdent(name)
	if (namespace == "") != (name == "") {
		return nil, fmt.Errorf("namespace and repo_name must be supplied together")
	}
	var p, ns, n, full *string
	kind := "adhoc"
	if namespace != "" {
		if provider == "" {
			provider = "github"
		}
		p = ptr(provider)
		ns = ptr(namespace)
		n = ptr(name)
		full = ptr(namespace + "/" + name)
		kind = "repo"
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if err := mappingAvailable(ctx, tx, ident, p, full); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE projects SET repo_provider=?,repo_namespace=?,repo_name=?,repo_full_name=?,kind=?,canonical_remote=COALESCE(?,canonical_remote) WHERE ident=?", p, ns, n, full, kind, canonical, ident); err != nil {
		return nil, err
	}
	result, err := getProject(ctx, tx, ident)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	_ = s.bus.Publish(eventbus.Event{Topic: eventbus.ProjectChanged})
	return result, nil
}

// BackfillRepo fills absent metadata, without changing a prior repository mapping.
func (s *Store) BackfillRepo(ctx context.Context, ident string, repo projectid.RepoRef) (bool, error) {
	ident = projectid.NormalizeIdent(ident)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	p, err := getProject(ctx, tx, ident)
	if err != nil || p == nil {
		return false, err
	}
	changed := false
	if p.CanonicalRemote == nil {
		p.CanonicalRemote = ptr(repo.Canonical)
		changed = true
	}
	full := repo.FullName()
	if p.RepoFullName == nil && mappingAvailable(ctx, tx, ident, &repo.Provider, &full) == nil {
		p.RepoProvider = ptr(repo.Provider)
		p.RepoNamespace = ptr(repo.Namespace)
		p.RepoName = ptr(repo.Name)
		p.RepoFullName = ptr(full)
		p.Kind = "repo"
		changed = true
	} else if p.Kind != "repo" && p.RepoFullName != nil {
		p.Kind = "repo"
		changed = true
	}
	if !changed {
		return false, nil
	}
	if _, err := tx.ExecContext(ctx, "UPDATE projects SET canonical_remote=?,repo_provider=?,repo_namespace=?,repo_name=?,repo_full_name=?,kind=? WHERE ident=?", p.CanonicalRemote, p.RepoProvider, p.RepoNamespace, p.RepoName, p.RepoFullName, p.Kind, ident); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	_ = s.bus.Publish(eventbus.Event{Topic: eventbus.ProjectChanged})
	return true, nil
}

func (s *Store) SetProjectArchived(ctx context.Context, ident string, archived bool) (*Project, error) {
	var at *int64
	if archived {
		now := time.Now().UnixMilli()
		at = &now
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if archived {
		if _, err := tx.ExecContext(ctx, "DELETE FROM project_release_waits WHERE project_ident=?", projectid.NormalizeIdent(ident)); err != nil {
			return nil, err
		}
	}
	if _, err := tx.ExecContext(ctx, "UPDATE projects SET archived_at=? WHERE ident=?", at, strings.ToLower(strings.TrimSpace(ident))); err != nil {
		return nil, err
	}
	p, err := getProject(ctx, tx, ident)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	_ = s.bus.Publish(eventbus.Event{Topic: eventbus.ProjectChanged})
	return p, nil
}
