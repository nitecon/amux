package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/nitecon/amux/auth"
	"github.com/nitecon/amux/identity/agent"
	projectid "github.com/nitecon/amux/identity/project"
)

func migrateAgentIdentity(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS amux_agents (
 id TEXT PRIMARY KEY, display_name TEXT NOT NULL,
 machine_id TEXT NOT NULL, project_ident TEXT NOT NULL REFERENCES projects(ident) ON DELETE CASCADE,
 provider TEXT NOT NULL, slot INTEGER NOT NULL CHECK(slot BETWEEN 0 AND 32), active_session_id TEXT,
 UNIQUE(machine_id,project_ident,provider,slot));
 CREATE TABLE IF NOT EXISTS amux_agent_sessions (
 project_ident TEXT NOT NULL REFERENCES projects(ident) ON DELETE CASCADE,
 session_id TEXT NOT NULL, agent_id TEXT NOT NULL REFERENCES amux_agents(id) ON DELETE CASCADE,
 PRIMARY KEY(project_ident,session_id), UNIQUE(session_id));
 CREATE INDEX IF NOT EXISTS amux_agent_sessions_agent ON amux_agent_sessions(agent_id);
 CREATE TABLE IF NOT EXISTS amux_task_event_authors (
 event_id INTEGER PRIMARY KEY REFERENCES task_events(id) ON DELETE CASCADE, attribution_json TEXT NOT NULL);
 CREATE TABLE IF NOT EXISTS amux_task_comment_authors (
 comment_id TEXT PRIMARY KEY REFERENCES task_comments(id) ON DELETE CASCADE, attribution_json TEXT NOT NULL);
 CREATE TRIGGER IF NOT EXISTS amux_task_event_attribution AFTER INSERT ON task_events
 WHEN NEW.origin_json IS NOT NULL AND json_valid(NEW.origin_json)
 BEGIN
 INSERT INTO amux_task_event_authors(event_id,attribution_json) `+actionAttributionSQL+`;
 END;
 CREATE TRIGGER IF NOT EXISTS amux_task_comment_attribution AFTER INSERT ON task_comments
 WHEN NEW.author_type='agent' AND NEW.origin_json IS NOT NULL AND json_valid(NEW.origin_json)
 BEGIN
 INSERT INTO amux_task_comment_authors(comment_id,attribution_json) `+actionAttributionSQL+`;
 END;`)
	return err
}

const actionAttributionSQL = `SELECT NEW.id, json_object('agent_id',a.id,'display_name',a.display_name,'origin',json(NEW.origin_json))
 FROM amux_agent_sessions s JOIN amux_agents a ON a.id=s.agent_id
 WHERE s.session_id=json_extract(NEW.origin_json,'$.session_id')
 AND a.provider=json_extract(NEW.origin_json,'$.provider')`

const agentIdentityColumns = "a.id,a.display_name,a.machine_id,a.project_ident,a.provider,a.slot"

var (
	ErrAgentSessionRetired  = errors.New("agent session has been superseded")
	ErrAgentInstanceRetired = errors.New("agent execution instance has been superseded")
)

func scanRegisteredAgent(row scanner) (*agent.Registered, error) {
	var identity agent.Registered
	err := row.Scan(&identity.ID, &identity.DisplayName, &identity.MachineID, &identity.Project, &identity.Provider, &identity.Slot)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &identity, nil
}

func (s *Store) AgentByID(ctx context.Context, project, id string) (*agent.Registered, error) {
	return scanRegisteredAgent(s.db.QueryRowContext(ctx, "SELECT "+agentIdentityColumns+" FROM amux_agents a WHERE a.project_ident=? AND a.id=?", projectid.NormalizeIdent(project), id))
}

func readRegisteredAgentForSession(ctx context.Context, q queryer, project string, origin agent.Origin) (*agent.Registered, error) {
	return scanRegisteredAgent(q.QueryRowContext(ctx, `SELECT `+agentIdentityColumns+` FROM amux_agents a
 JOIN amux_agent_sessions s ON s.agent_id=a.id WHERE s.project_ident=? AND s.session_id=? AND a.provider=?`,
		project, origin.SessionID, origin.Provider))
}

// AgentForExecution resolves the durable identity in the supplied project while
// preserving the origin as the execution fence. Enrolled requests must belong
// to the machine which registered that session.
func (s *Store) AgentForExecution(ctx context.Context, project string, origin agent.Origin) (*agent.Attribution, error) {
	return readAgentAttribution(ctx, s.db, projectid.NormalizeIdent(project), origin)
}

func readAgentAttribution(ctx context.Context, q queryer, project string, origin agent.Origin) (*agent.Attribution, error) {
	machine := auth.EnrolledMachineID(ctx)
	identity, err := scanRegisteredAgent(q.QueryRowContext(ctx, `SELECT `+agentIdentityColumns+` FROM amux_agents a
 JOIN amux_agent_sessions s ON s.agent_id=a.id WHERE s.project_ident=? AND s.session_id=? AND a.provider=?
 AND (?='' OR a.active_session_id=s.session_id)`, project, origin.SessionID, origin.Provider, machine))
	return checkedAttribution(ctx, identity, origin, err)
}

// AgentForAction validates a mutation by a native execution outside the task
// routes with the check task mutations use, in the project which registered
// the session. A conversation, when the execution names one, fences the check
// to that conversation's current owner as task tools do. It returns nil for an
// unregistered session on an unenrolled connection.
func (s *Store) AgentForAction(ctx context.Context, origin agent.Origin, conversation string) (*agent.Attribution, error) {
	if conversation != "" {
		identity, err := readSessionAgent(ctx, s.db, origin)
		if err != nil {
			return nil, err
		}
		if identity != nil {
			ctx = WithConversationFence(ctx, identity.Project, conversation)
		}
	}
	return readActionAttribution(ctx, s.db, origin)
}

func readSessionAgent(ctx context.Context, q queryer, origin agent.Origin) (*agent.Registered, error) {
	return scanRegisteredAgent(q.QueryRowContext(ctx, `SELECT `+agentIdentityColumns+` FROM amux_agents a
 JOIN amux_agent_sessions s ON s.agent_id=a.id WHERE s.session_id=? AND a.provider=?
 AND (?='' OR a.active_session_id=s.session_id)`, origin.SessionID, origin.Provider, auth.EnrolledMachineID(ctx)))
}

func readActionAttribution(ctx context.Context, q queryer, origin agent.Origin) (*agent.Attribution, error) {
	machine := auth.EnrolledMachineID(ctx)
	identity, err := readSessionAgent(ctx, q, origin)
	attribution, err := checkedAttribution(ctx, identity, origin, err)
	if err != nil || machine == "" {
		return attribution, err
	}
	if err := validateActionExecution(ctx, q, identity.Project, origin); err != nil {
		return nil, err
	}
	return attribution, nil
}

func requireEnrolledTaskExecution(ctx context.Context, q queryer, project string, actor *agent.Origin) error {
	if actor == nil || auth.EnrolledMachineID(ctx) == "" {
		return nil
	}
	if _, err := readAgentAttribution(ctx, q, project, *actor); err != nil {
		return err
	}
	return validateActionExecution(ctx, q, project, *actor)
}

func validateActionExecution(ctx context.Context, q queryer, project string, origin agent.Origin) error {
	err := validateRegisteredExecution(ctx, q, project, origin)
	fence, fenced := ctx.Value(conversationFenceKey{}).(conversationFence)
	if !errors.Is(err, ErrTaskOwnership) || !fenced || fence.project != project {
		return err
	}
	// A fleet chat's provider can rotate independently of the enrolled slot
	// that advertises assignment presence. Only the exact owner of this fenced
	// chat can act through it; the provider instance is not an assignment target.
	var owned bool
	if err := q.QueryRowContext(ctx, `SELECT EXISTS(
 SELECT 1 FROM amux_fleet_threads f
 JOIN amux_threads t ON t.id=f.conversation_id
 JOIN task_target_presence p ON p.project_ident=f.project_ident AND p.session_id=f.session_id AND p.advertised=1
 WHERE f.project_ident=? AND f.conversation_id=? AND f.principal=? AND f.session_id=?
 AND json_extract(t.owner_json,'$.session_id')=f.session_id
 AND json_extract(t.owner_json,'$.instance_id')=?
 AND json_extract(t.owner_json,'$.provider')=? AND json_extract(t.owner_json,'$.os')=?
 AND NOT EXISTS(SELECT 1 FROM thread_revoked r WHERE r.conversation_id=t.id))`,
		project, fence.conversation, auth.EnrolledMachineID(ctx), origin.SessionID,
		origin.InstanceID, origin.Provider, origin.OS).Scan(&owned); err != nil {
		return err
	}
	if !owned {
		return ErrTaskOwnership
	}
	return nil
}

func validateRegisteredExecution(ctx context.Context, q queryer, project string, origin agent.Origin) error {
	var registered bool
	if err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM task_target_presence
 WHERE project_ident=? AND session_id=? AND instance_id=? AND advertised=1
 AND json_extract(origin_json,'$.provider')=? AND json_extract(origin_json,'$.os')=?)`,
		project, origin.SessionID, origin.InstanceID, origin.Provider, origin.OS).Scan(&registered); err != nil {
		return err
	}
	if !registered {
		return ErrTaskOwnership
	}
	return nil
}

func checkedAttribution(ctx context.Context, identity *agent.Registered, origin agent.Origin, err error) (*agent.Attribution, error) {
	if err != nil {
		return nil, err
	}
	if machine := auth.EnrolledMachineID(ctx); machine != "" && (identity == nil || identity.MachineID != machine) {
		return nil, ErrTaskOwnership
	}
	if identity == nil {
		return nil, nil
	}
	return &agent.Attribution{AgentID: identity.ID, DisplayName: identity.DisplayName, Origin: origin}, nil
}

func resolveAgentSlot(ctx context.Context, tx *sql.Tx, project, machine string, origin agent.Origin, slot int) (*agent.Registered, error) {
	id := uuid.NewString()
	name := fmt.Sprintf("%s (%d)", agent.DisplayName(agent.Origin{SessionID: id, Provider: origin.Provider}), slot)
	if _, err := tx.ExecContext(ctx, `INSERT INTO amux_agents(id,display_name,machine_id,project_ident,provider,slot)
 VALUES(?,?,?,?,?,?) ON CONFLICT(machine_id,project_ident,provider,slot) DO NOTHING`, id, name, machine, project, origin.Provider, slot); err != nil {
		return nil, err
	}
	identity, err := scanRegisteredAgent(tx.QueryRowContext(ctx, "SELECT "+agentIdentityColumns+" FROM amux_agents a WHERE a.machine_id=? AND a.project_ident=? AND a.provider=? AND a.slot=?",
		machine, project, origin.Provider, slot))
	if err != nil {
		return nil, err
	}
	result, err := tx.ExecContext(ctx, `INSERT INTO amux_agent_sessions(project_ident,session_id,agent_id)
 VALUES(?,?,?) ON CONFLICT(session_id) DO NOTHING`, project, origin.SessionID, identity.ID)
	if err != nil {
		return nil, err
	}
	created, err := result.RowsAffected()
	if err != nil {
		return nil, err
	}
	if created == 1 {
		if _, err := tx.ExecContext(ctx, "UPDATE amux_agents SET active_session_id=? WHERE id=?", origin.SessionID, identity.ID); err != nil {
			return nil, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE task_target_presence SET advertised=0
 WHERE project_ident=? AND session_id IN(
  SELECT session_id FROM amux_agent_sessions WHERE agent_id=? AND session_id<>?)`, project, identity.ID, origin.SessionID); err != nil {
			return nil, err
		}
		return identity, nil
	}
	session, err := readAgentAttribution(ctx, tx, project, origin)
	if errors.Is(err, ErrTaskOwnership) {
		previous, readErr := readRegisteredAgentForSession(ctx, tx, project, origin)
		if readErr != nil {
			return nil, readErr
		}
		if previous != nil && previous.ID == identity.ID {
			return nil, ErrAgentSessionRetired
		}
		return nil, ErrTargetBinding
	}
	if err == nil && (session == nil || session.AgentID != identity.ID) {
		return nil, ErrTargetBinding
	}
	if err != nil {
		return nil, err
	}
	return identity, nil
}

// ActiveAgentExecution resolves the current advertised target for a durable
// agent. The returned origin is a routing snapshot, not ownership authority.
func (s *Store) ActiveAgentExecution(ctx context.Context, project, id string, now time.Time) (*RegisteredTargetIdentity, error) {
	var raw string
	var result RegisteredTargetIdentity
	err := s.db.QueryRowContext(ctx, `SELECT t.origin_json,t.generation FROM task_target_presence t
 JOIN amux_agents a ON a.project_ident=t.project_ident AND a.active_session_id=t.session_id
 WHERE t.project_ident=? AND a.id=? AND t.advertised=1 AND t.seen_at>=?
 ORDER BY t.seen_at DESC,t.instance_id DESC LIMIT 1`, projectid.NormalizeIdent(project), id, now.UnixMilli()-targetRegistrationLease).Scan(&raw, &result.Generation)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(raw), &result.Origin); err != nil {
		return nil, err
	}
	return &result, nil
}
