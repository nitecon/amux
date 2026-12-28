package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/nitecon/amux/auth"
	"github.com/nitecon/amux/eventbus"
	"github.com/nitecon/amux/worker/conversation"
	"github.com/nitecon/amux/worker/identity/agent"
)

var (
	ErrConversationNotFound = errors.New("conversation not found")
	ErrConversationConflict = errors.New("conversation state conflict")
	ErrConversationInput    = errors.New("invalid conversation input")
)

// Conversation binds one task to one provider session. An instance change fences
// the previous worker's writes without changing the native session or transcript.
type Conversation struct {
	// WorkingDirectory is supplied by a local conversation owner, when known.
	WorkingDirectory string  `json:"working_directory,omitempty"`
	FleetHostname    *string `json:"fleet_hostname,omitempty"`
	// OwnerHostname is the owner session's last reported machine, when known.
	OwnerHostname    *string            `json:"owner_hostname,omitempty"`
	ID               string             `json:"id"`
	ProjectIdent     string             `json:"project_ident"`
	TaskID           string             `json:"task_id"`
	UpdatedAt        int64              `json:"updated_at,omitempty"`
	TaskTitle        string             `json:"task_title,omitempty"`
	Provider         string             `json:"provider"`
	NativeSessionID  string             `json:"native_session_id"`
	Owner            agent.Origin       `json:"owner"`
	OwnerAttribution *agent.Attribution `json:"owner_attribution,omitempty"`
	CreatedAt        int64              `json:"created_at"`
	Generation       int64              `json:"generation"`
	Watermark        int64              `json:"watermark"`
	Revoked          bool               `json:"revoked,omitempty"`
}
type ConversationEvent struct {
	ID             string             `json:"id"`
	ConversationID string             `json:"conversation_id"`
	Sequence       int64              `json:"sequence"`
	Event          conversation.Event `json:"event"`
	CreatedAt      int64              `json:"created_at"`
	Author         *agent.Attribution `json:"author,omitempty"`
}

func migrateConversations(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS amux_threads(
 id TEXT PRIMARY KEY, project_ident TEXT NOT NULL REFERENCES projects(ident),
 task_id TEXT UNIQUE REFERENCES tasks(id), provider TEXT NOT NULL,
 native_session_id TEXT NOT NULL DEFAULT '', owner_json TEXT NOT NULL,
 created_at INTEGER NOT NULL, principal TEXT NOT NULL DEFAULT '',
 generation INTEGER NOT NULL DEFAULT 1 CHECK(generation>0),
 CHECK(task_id IS NULL OR task_id=id));
 CREATE INDEX IF NOT EXISTS amux_threads_task ON amux_threads(project_ident,task_id,created_at,id);
 CREATE TABLE IF NOT EXISTS amux_thread_events(
 conversation_id TEXT NOT NULL REFERENCES amux_threads(id),
 sequence INTEGER NOT NULL, event_id TEXT NOT NULL,event_json TEXT NOT NULL,
 created_at INTEGER NOT NULL,instance_id TEXT NOT NULL DEFAULT '',author_json TEXT,PRIMARY KEY(conversation_id,sequence),
 UNIQUE(conversation_id,event_id));
 INSERT OR IGNORE INTO amux_go_migrations(version) VALUES(5);`)
	return err
}

const threadColumns = `c.id,c.project_ident,c.task_id,c.provider,c.native_session_id,c.owner_json,c.created_at,c.generation,
 COALESCE((SELECT MAX(e.sequence) FROM amux_thread_events e WHERE e.conversation_id=c.id),0),
 (SELECT json_object('agent_id',a.id,'display_name',a.display_name,'origin',json(c.owner_json))
 FROM amux_agent_sessions s JOIN amux_agents a ON a.id=s.agent_id
 WHERE s.project_ident=c.project_ident AND s.session_id=json_extract(c.owner_json,'$.session_id') AND a.provider=c.provider),
 EXISTS(SELECT 1 FROM thread_revoked r WHERE r.conversation_id=c.id)`

func readConversation(ctx context.Context, q queryer, project, id string) (*Conversation, error) {
	return scanConversation(q.QueryRowContext(ctx, "SELECT "+threadColumns+" FROM amux_threads c WHERE c.project_ident=? AND c.id=?", project, id), false)
}
func scanConversation(row interface{ Scan(...any) error }, withTitle bool, extra ...any) (*Conversation, error) {
	var c Conversation
	var owner string
	var taskID sql.NullString
	var ownerAttribution *string
	fields := []any{&c.ID, &c.ProjectIdent, &taskID, &c.Provider, &c.NativeSessionID, &owner, &c.CreatedAt, &c.Generation, &c.Watermark, &ownerAttribution, &c.Revoked}
	if withTitle {
		fields = append(fields, &c.TaskTitle, &c.UpdatedAt)
	}
	err := row.Scan(append(fields, extra...)...)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrConversationNotFound
	}
	if err != nil {
		return nil, err
	}
	if taskID.Valid {
		c.TaskID = taskID.String
	}
	if err = json.Unmarshal([]byte(owner), &c.Owner); err != nil {
		return nil, fmt.Errorf("invalid stored conversation owner: %w", err)
	}
	if ownerAttribution != nil {
		if err := json.Unmarshal([]byte(*ownerAttribution), &c.OwnerAttribution); err != nil {
			return nil, err
		}
	}
	return &c, nil
}
func (s *Store) Conversation(ctx context.Context, project, id string) (*Conversation, error) {
	info, err := readConversation(ctx, s.db, project, id)
	if err != nil {
		return nil, err
	}
	var hostname string
	err = s.db.QueryRowContext(ctx, "SELECT hostname FROM amux_fleet_threads WHERE conversation_id=?", id).Scan(&hostname)
	if err == nil {
		info.FleetHostname = &hostname
	} else if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	return info, nil
}

// TaskConversations pages in stable ID order. Use the last returned ID as afterID.
func (s *Store) TaskConversations(ctx context.Context, project, taskID, afterID string, limit int) ([]Conversation, error) {
	return s.listConversations(ctx, project, &taskID, afterID, limit)
}

// ProjectConversations includes every conversation in the selected project.
func (s *Store) ProjectConversations(ctx context.Context, project, afterID string, limit int) ([]Conversation, error) {
	return s.listConversations(ctx, project, nil, afterID, limit)
}

func (s *Store) listConversations(ctx context.Context, project string, taskID *string, afterID string, limit int) ([]Conversation, error) {
	if limit < 1 || limit > 1000 {
		return nil, fmt.Errorf("%w: invalid conversation list limit", ErrConversationInput)
	}
	if taskID != nil {
		var found bool
		if err := s.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM tasks WHERE project_ident=? AND id=?)", project, *taskID).Scan(&found); err != nil {
			return nil, err
		}
		if !found {
			return nil, ErrTaskNotFound
		}
	}
	rows, err := s.db.QueryContext(ctx, "SELECT "+threadColumns+`,
 COALESCE((SELECT title FROM tasks t WHERE t.id=c.task_id AND t.project_ident=c.project_ident), ''),
 COALESCE((SELECT created_at FROM amux_thread_events e WHERE e.conversation_id=c.id ORDER BY sequence DESC LIMIT 1), c.created_at),
 COALESCE((SELECT COALESCE(NULLIF(a.hostname,''),NULLIF(s.hostname,'')) FROM amux_presence_agents a LEFT JOIN amux_presence_sources s ON s.source=a.source
   WHERE a.project_ident=c.project_ident AND a.session_id=json_extract(c.owner_json,'$.session_id') ORDER BY a.seen_at DESC LIMIT 1), '') FROM amux_threads c WHERE project_ident=? AND id>? AND (? IS NULL OR task_id=?) ORDER BY id LIMIT ?`, project, afterID, taskID, taskID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []Conversation{}
	for rows.Next() {
		var hostname string
		c, err := scanConversation(rows, true, &hostname)
		if err != nil {
			return nil, err
		}
		if hostname != "" {
			c.OwnerHostname = &hostname
		}
		result = append(result, *c)
	}
	return result, rows.Err()
}
func (s *Store) CreateConversation(ctx context.Context, project, taskID string, origin *agent.Origin) (*Conversation, error) {
	return s.CreateConversationWithGoal(ctx, project, taskID, origin, nil)
}

// CreateConversationWithGoal atomically claims queued work and creates its
// conversation. Tagged tasks require the caller to select their exact goal.
func (s *Store) CreateConversationWithGoal(ctx context.Context, project, taskID string, origin *agent.Origin, goal *string) (*Conversation, error) {
	return s.CreateConversationWithPrincipal(ctx, project, taskID, origin, goal, "")
}

// CreateConversationWithPrincipal also records the server-authenticated
// enrolled client that created the conversation. Only that principal may bind
// its session or discover its pending follow-ups.
func (s *Store) CreateConversationWithPrincipal(ctx context.Context, project, taskID string, origin *agent.Origin, goal *string, principal string) (*Conversation, error) {
	selectedGoal, err := NormalizeTaskGoal(goal)
	if err != nil {
		return nil, fmt.Errorf("%w: invalid selected goal", ErrTaskConflict)
	}
	actor, err := agent.NormalizeOrigin(origin)
	if err != nil {
		return nil, err
	}
	if actor == nil {
		return nil, ErrTaskOwnership
	}
	var c *Conversation
	err = s.taskMutation(ctx, actor, func(tx *sql.Tx, actor *agent.Origin) error {
		if _, err := readAgentAttribution(ctx, tx, project, *actor); err != nil {
			return err
		}
		if taskID != "" {
			task, err := readTask(ctx, tx, project, taskID)
			if err != nil {
				return err
			}
			if task == nil {
				return ErrTaskNotFound
			}
			if task.Goal != nil && !sameOptionalString(task.Goal, selectedGoal) {
				return fmt.Errorf("%w: select the task's goal before creating its conversation", ErrTaskConflict)
			}
			if task.Status == "todo" && isReviewAssignment(*task) {
				// Opening the canonical review thread does not replace the
				// reviewed task's explicit peer-selection claim.
				if _, err := tx.ExecContext(ctx, `INSERT INTO amux_threads(id,project_ident,task_id,provider,owner_json,created_at)
 VALUES(?,?,?,'','{}',?) ON CONFLICT(id) DO NOTHING`, task.ID, task.ProjectIdent, task.ID, time.Now().UnixMilli()); err != nil {
					return err
				}
				c, err = readConversation(ctx, tx, task.ProjectIdent, task.ID)
				return err
			}
			if task.Status == "todo" {
				selected := ""
				if selectedGoal != nil {
					selected = *selectedGoal
				}
				task, err = transitionActiveTask(ctx, tx, project, taskID, "in_progress", actor, TaskTransitionPolicy{CheckGoal: true, SelectedGoal: selected})
				if err != nil {
					return err
				}
			}
			if !IsActiveTaskStatus(task.Status) || task.OwnerOrigin == nil || *task.OwnerOrigin != *actor {
				return ErrTaskOwnership
			}
			c, err = openOwnedThread(ctx, tx, task.ProjectIdent, task.ID, task.ID, *actor, principal)
			return err
		}
		identity, err := readRegisteredAgentForSession(ctx, tx, project, *actor)
		if err != nil {
			return err
		}
		if identity == nil {
			return fmt.Errorf("%w: standalone conversations require a registered agent", ErrTaskOwnership)
		}
		c, err = openOwnedThread(ctx, tx, identity.Project, identity.ID, "", *actor, principal)
		return err
	})
	if err != nil {
		return nil, err
	}
	s.wakeConversations()
	return c, nil
}

// mutateConversation serializes ownership checks and mutations in the same
// SQLite write transaction, including across separate server connections.
func (s *Store) mutateConversation(ctx context.Context, project, id string, origin *agent.Origin, change func(*sql.Tx, *Conversation, agent.Origin) error) (*Conversation, error) {
	actor, err := agent.NormalizeOrigin(origin)
	if err != nil {
		return nil, err
	}
	if actor == nil {
		return nil, ErrTaskOwnership
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	c, err := readConversation(ctx, tx, project, id)
	if err != nil {
		return nil, err
	}
	if _, err := readAgentAttribution(ctx, tx, project, *actor); err != nil {
		return nil, err
	}
	var principal string
	if err := tx.QueryRowContext(ctx, "SELECT principal FROM amux_threads WHERE id=?", id).Scan(&principal); err != nil {
		return nil, err
	}
	if principal != "" && principal != auth.PrincipalID(ctx) {
		return nil, ErrTaskOwnership
	}
	if c.Revoked {
		return nil, ErrTaskOwnership
	}
	if err = change(tx, c, *actor); err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	s.wakeConversations()
	return c, nil
}
func (s *Store) BindConversationSession(ctx context.Context, project, id, nativeID string, origin *agent.Origin) (*Conversation, error) {
	return s.BindConversationSessionWithPrincipal(ctx, project, id, nativeID, origin, auth.PrincipalID(ctx))
}

// BindConversationSessionWithPrincipal rejects a principal other than the one
// recorded at creation. Binding never records a principal, so a conversation
// without one (legacy rows) stays withheld from pending discovery.
func (s *Store) BindConversationSessionWithPrincipal(ctx context.Context, project, id, nativeID string, origin *agent.Origin, principal string) (*Conversation, error) {
	if principal != "" {
		ctx = auth.WithPrincipal(ctx, principal)
	}
	return s.BindThreadSession(ctx, project, id, nativeID, 1, origin, principal)
}

func (s *Store) BindThreadSession(ctx context.Context, project, id, nativeID string, generation int64, origin *agent.Origin, principal string) (*Conversation, error) {
	if nativeID == "" || len(nativeID) > 4096 || !utf8.ValidString(nativeID) || strings.ContainsRune(nativeID, 0) {
		return nil, fmt.Errorf("%w: native session ID must be a nonempty bounded string", ErrConversationInput)
	}
	return s.mutateConversation(ctx, project, id, origin, func(tx *sql.Tx, c *Conversation, actor agent.Origin) error {
		if c.Owner != actor {
			return ErrTaskOwnership
		}
		if c.Generation != generation || (c.NativeSessionID != "" && c.NativeSessionID != nativeID) {
			return ErrConversationConflict
		}
		var bound string
		if err := tx.QueryRowContext(ctx, "SELECT principal FROM amux_threads WHERE id=?", id).Scan(&bound); err != nil {
			return err
		}
		if bound != "" && bound != principal {
			return ErrTaskOwnership
		}
		_, err := tx.ExecContext(ctx, "UPDATE amux_threads SET native_session_id=? WHERE id=?", nativeID, id)
		if err == nil {
			c.NativeSessionID = nativeID
		}
		return err
	})
}

// RestartMissingTaskThread clears only the expected missing provider binding.
// An empty binding is an idempotent replay of the same operation.
func (s *Store) RestartMissingTaskThread(ctx context.Context, project, id, nativeID string, generation int64, origin *agent.Origin, event conversation.Event) (*Conversation, error) {
	if nativeID == "" || generation < 1 || event.SessionID != nativeID {
		return nil, ErrConversationInput
	}
	return s.mutateConversation(ctx, project, id, origin, func(tx *sql.Tx, c *Conversation, actor agent.Origin) error {
		if c.Owner != actor {
			return ErrTaskOwnership
		}
		if c.TaskID == "" || c.Generation != generation || (c.NativeSessionID != "" && c.NativeSessionID != nativeID) {
			return ErrConversationConflict
		}
		if c.NativeSessionID == "" {
			var prior bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM amux_thread_events WHERE conversation_id=? AND instance_id=? AND json_extract(event_json,'$.kind')=? AND json_extract(event_json,'$.status')=? AND json_extract(event_json,'$.data.missing_native')=1 AND json_extract(event_json,'$.data.owner_session')=? AND json_extract(event_json,'$.data.generation')=? AND json_extract(event_json,'$.session_id')=?)`, id, actor.InstanceID, event.Kind, event.Status, actor.SessionID, generation, nativeID).Scan(&prior); err != nil {
				return err
			}
			if !prior {
				return ErrConversationConflict
			}
			return nil
		}
		marker, err := encodeConversationEvent(event)
		if err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO amux_thread_events(conversation_id,sequence,event_id,event_json,created_at,instance_id) VALUES(?,?,?,?,?,?)`, id, c.Watermark+1, uuid.NewString(), string(marker), time.Now().UnixMilli(), actor.InstanceID); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, "UPDATE amux_threads SET native_session_id='' WHERE id=?", id); err != nil {
			return err
		}
		c.NativeSessionID = ""
		c.Watermark++
		return nil
	})
}

// handoffConversationCommands settles queued work when a conversation moves to
// a new owner instance. Unclaimed prompts retain durable user intent and follow
// the conversation. Claimed work has an uncertain execution boundary; never
// repeat it on the new instance.
func handoffConversationCommands(ctx context.Context, tx *sql.Tx, id, instance string, now int64) error {
	if _, err := tx.ExecContext(ctx, `UPDATE amux_thread_commands SET state='interrupted',updated_at=? WHERE conversation_id=? AND (state='claimed' OR (state='queued' AND kind!='prompt'))`, now, id); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `UPDATE amux_thread_commands SET target_instance_id=?,updated_at=? WHERE conversation_id=? AND state='queued' AND kind='prompt'`, instance, now, id)
	return err
}

// appendOwnerHandoff records an owner change in the transcript of a
// conversation that already has a provider thread.
func appendOwnerHandoff(ctx context.Context, tx *sql.Tx, id, nativeSessionID string, previous, current agent.Origin, status, text string, now int64) error {
	if nativeSessionID == "" || previous == current {
		return nil
	}
	data, err := json.Marshal(struct {
		NativeSessionID string       `json:"native_session_id"`
		InstanceID      string       `json:"instance_id"`
		PreviousOrigin  agent.Origin `json:"previous_origin"`
		CurrentOrigin   agent.Origin `json:"current_origin"`
	}{nativeSessionID, current.InstanceID, previous, current})
	if err != nil {
		return err
	}
	raw, err := encodeConversationEvent(conversation.Event{Kind: "owner_handoff", SessionID: nativeSessionID, Status: status, Text: text, Data: data})
	if err != nil {
		return err
	}
	var sequence int64
	if err = tx.QueryRowContext(ctx, "SELECT COALESCE(MAX(sequence),0)+1 FROM amux_thread_events WHERE conversation_id=?", id).Scan(&sequence); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO amux_thread_events(conversation_id,sequence,event_id,event_json,created_at,instance_id) VALUES(?,?,?,?,?,?)`, id, sequence, uuid.NewString(), string(raw), now, current.InstanceID)
	return err
}

// ResumeConversation is an explicit compare-and-swap transfer to a new process
// instance of the same stable agent. A retry by the winning instance is harmless.
func (s *Store) ResumeConversation(ctx context.Context, project, id, previousInstance string, origin *agent.Origin) (*Conversation, error) {
	return s.ResumeThread(ctx, project, id, previousInstance, 1, origin)
}

func (s *Store) ResumeThread(ctx context.Context, project, id, previousInstance string, generation int64, origin *agent.Origin) (*Conversation, error) {
	taskOwnerChanged := false
	c, err := s.mutateConversation(ctx, project, id, origin, func(tx *sql.Tx, c *Conversation, actor agent.Origin) error {
		if c.Generation != generation {
			return ErrConversationConflict
		}
		if c.Owner.SessionID != actor.SessionID || c.Owner.Provider != actor.Provider || c.Owner.OS != actor.OS {
			return ErrTaskOwnership
		}
		if c.Owner == actor {
			return nil
		}
		if c.Owner.InstanceID != previousInstance {
			return ErrConversationConflict
		}
		// Recover the task claim only when it still belongs to this exact prior
		// conversation owner. Done, cancelled, unclaimed and foreign work stay put.
		var task *Task
		if c.TaskID != "" {
			var err error
			task, err = readTask(ctx, tx, c.ProjectIdent, c.TaskID)
			if err != nil {
				return err
			}
		}
		if task != nil && IsActiveTaskStatus(task.Status) && task.OwnerOrigin != nil && *task.OwnerOrigin == c.Owner {
			if err := ensureReviewer(ctx, tx, task, &c.Owner); err != nil {
				return err
			}
			ownerJSON, err := json.Marshal(actor)
			if err != nil {
				return err
			}
			if _, err = tx.ExecContext(ctx, "UPDATE task_mutation_context SET origin_json=? WHERE id=1", string(ownerJSON)); err != nil {
				return err
			}
			routing := task.Routing
			var route sessionTaskRouting
			if err := json.Unmarshal(routing, &route); err == nil && route.Mode == "session" && route.Target != nil && route.Target.Origin == c.Owner {
				route.Target = &RegisteredTargetIdentity{Origin: actor, Generation: actor.InstanceID}
				routing, err = json.Marshal(route)
				if err != nil {
					return err
				}
			}
			if _, err = tx.ExecContext(ctx, `UPDATE tasks SET owner_origin_json=?,routing_json=?,updated_at=? WHERE id=? AND project_ident=? AND status IN ('in_progress','stalled')`, string(ownerJSON), string(routing), time.Now().UnixMilli(), c.TaskID, c.ProjectIdent); err != nil {
				return err
			}
			if err = transferTargetRegistration(ctx, tx, c.ProjectIdent, c.Owner, actor, string(ownerJSON)); err != nil {
				return err
			}
			if _, err = tx.ExecContext(ctx, "UPDATE task_mutation_context SET origin_json=NULL WHERE id=1"); err != nil {
				return err
			}
			taskOwnerChanged = true
		}
		now := time.Now().UnixMilli()
		if err := handoffConversationCommands(ctx, tx, id, actor.InstanceID, now); err != nil {
			return err
		}
		previous := c.Owner
		owner, _ := json.Marshal(actor)
		if _, err := tx.ExecContext(ctx, "UPDATE amux_threads SET owner_json=? WHERE id=?", string(owner), id); err != nil {
			return err
		}
		if err := appendOwnerHandoff(ctx, tx, id, c.NativeSessionID, previous, actor, "owner_changed", "", now); err != nil {
			return err
		}
		c.Owner = actor
		return nil
	})
	if err == nil && taskOwnerChanged {
		s.wakeTaskEvents()
	}
	return c, err
}

func (s *Store) AppendConversationEvent(ctx context.Context, project, id, eventID string, event conversation.Event, origin *agent.Origin) (*ConversationEvent, error) {
	return s.AppendThreadEvent(ctx, project, id, 1, eventID, event, origin)
}

func (s *Store) AppendThreadEvent(ctx context.Context, project, id string, generation int64, eventID string, event conversation.Event, origin *agent.Origin) (*ConversationEvent, error) {
	parsed, err := uuid.Parse(eventID)
	if err != nil || parsed == uuid.Nil || generation < 1 {
		return nil, fmt.Errorf("%w: append requires a nonzero event UUID and generation", ErrConversationInput)
	}
	eventID = parsed.String()
	raw, err := encodeConversationEvent(event)
	if err != nil {
		return nil, err
	}
	var result *ConversationEvent
	resumed := false
	_, err = s.mutateConversation(ctx, project, id, origin, func(tx *sql.Tx, c *Conversation, actor agent.Origin) error {
		if c.Owner != actor {
			return ErrTaskOwnership
		}
		if c.Generation != generation {
			return ErrConversationConflict
		}
		var stored string
		var priorAuthor *string
		e := ConversationEvent{ID: eventID, ConversationID: id, Event: event}
		err := tx.QueryRowContext(ctx, "SELECT sequence,event_json,created_at,author_json FROM amux_thread_events WHERE conversation_id=? AND event_id=?", id, eventID).Scan(&e.Sequence, &stored, &e.CreatedAt, &priorAuthor)
		if err == nil {
			if stored != string(raw) {
				return ErrConversationConflict
			}
			if priorAuthor != nil {
				if err := json.Unmarshal([]byte(*priorAuthor), &e.Author); err != nil {
					return err
				}
				if e.Author != nil && e.Author.Origin.SessionID != actor.SessionID {
					return ErrConversationConflict
				}
			}
			result = &e
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if c.NativeSessionID != event.SessionID || (c.NativeSessionID == "" && !conversation.IsWorkerLifecycle(event)) {
			return ErrConversationConflict
		}
		e.Author, err = readAgentAttribution(ctx, tx, project, actor)
		if err != nil {
			return err
		}
		if e.Author == nil {
			e.Author = &agent.Attribution{Origin: actor}
		}
		author, err := json.Marshal(e.Author)
		if err != nil {
			return err
		}
		e.Sequence = c.Watermark + 1
		e.CreatedAt = time.Now().UnixMilli()
		_, err = tx.ExecContext(ctx, "INSERT INTO amux_thread_events(conversation_id,sequence,event_id,event_json,created_at,instance_id,author_json) VALUES(?,?,?,?,?,?,?)", id, e.Sequence, eventID, string(raw), e.CreatedAt, actor.InstanceID, string(author))
		if err == nil && !conversation.IsWorkerLifecycle(event) && event.Kind != "user_message" && event.Kind != "session_ready" && event.Kind != "closed" {
			resumed, err = resumeStalledTask(ctx, tx, c.TaskID, &actor)
		}
		result = &e
		return err
	})
	if err == nil && resumed {
		s.wakeTaskEvents()
	}
	return result, err
}
func (s *Store) ConversationEvents(ctx context.Context, project, id string, after int64, limit int) ([]ConversationEvent, error) {
	return s.ConversationEventsAt(ctx, project, id, 0, after, limit)
}

// ConversationEventsAt rejects pages from a superseded standalone generation.
func (s *Store) ConversationEventsAt(ctx context.Context, project, id string, generation, after int64, limit int) ([]ConversationEvent, error) {
	return s.conversationEventPage(ctx, project, id, generation, after, limit, false)
}

// ConversationEventsBefore returns the events immediately before a sequence in
// ascending order, so a reader can open a transcript at its tail and page back.
func (s *Store) ConversationEventsBefore(ctx context.Context, project, id string, generation, before int64, limit int) ([]ConversationEvent, error) {
	if before < 1 {
		return nil, fmt.Errorf("%w: invalid conversation replay range", ErrConversationInput)
	}
	return s.conversationEventPage(ctx, project, id, generation, before, limit, true)
}

func (s *Store) conversationEventPage(ctx context.Context, project, id string, generation, cursor int64, limit int, backward bool) ([]ConversationEvent, error) {
	if cursor < 0 || limit < 1 || limit > 1000 {
		return nil, fmt.Errorf("%w: invalid conversation replay range", ErrConversationInput)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	c, err := readConversation(ctx, tx, project, id)
	if err != nil {
		return nil, err
	}
	query, last := "sequence>? ORDER BY sequence", c.Watermark
	if backward {
		query, last = "sequence<? ORDER BY sequence DESC", c.Watermark+1
	}
	if (generation != 0 && generation != c.Generation) || cursor > last {
		return nil, ErrConversationConflict
	}
	rows, err := tx.QueryContext(ctx, "SELECT sequence,event_id,event_json,created_at,author_json FROM amux_thread_events WHERE conversation_id=? AND "+query+" LIMIT ?", id, cursor, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []ConversationEvent{}
	bytes := 0
	for rows.Next() {
		e := ConversationEvent{ConversationID: id}
		var raw string
		var author *string
		if err = rows.Scan(&e.Sequence, &e.ID, &raw, &e.CreatedAt, &author); err != nil {
			return nil, err
		}
		// Bound a replay page by bytes as well as count. Resume from the last
		// returned sequence (the first when paging back); an event is never
		// split across pages.
		if bytes+len(raw) > 4<<20 && len(result) > 0 {
			break
		}
		bytes += len(raw)
		if err = json.Unmarshal([]byte(raw), &e.Event); err != nil {
			return nil, err
		}
		if author != nil {
			if err := json.Unmarshal([]byte(*author), &e.Author); err != nil {
				return nil, err
			}
		}
		result = append(result, e)
	}
	if backward {
		slices.Reverse(result)
	}
	return result, rows.Err()
}

// ConversationChanges is a wake-up hint. Acquire it before replaying committed
// sequences; a slow reader always catches up from SQLite rather than a queue.
func (s *Store) ConversationChanges() <-chan struct{} {
	s.eventMu.Lock()
	defer s.eventMu.Unlock()
	return s.conversationChanges
}
func (s *Store) wakeConversations() {
	s.eventMu.Lock()
	close(s.conversationChanges)
	s.conversationChanges = make(chan struct{})
	s.eventMu.Unlock()
	_ = s.bus.Publish(eventbus.Event{Topic: eventbus.ConversationChanged})
}

func encodeConversationEvent(event conversation.Event) ([]byte, error) {
	if event.Kind == "" || len(event.Kind) > 64 {
		return nil, fmt.Errorf("%w: event kind must be a nonempty bounded string", ErrConversationInput)
	}
	for _, value := range []string{event.Kind, event.SessionID, event.MessageID, event.ToolCallID, event.RequestID, event.Text, event.Title, event.Status} {
		if !utf8.ValidString(value) {
			return nil, fmt.Errorf("%w: conversation event must contain valid UTF-8", ErrConversationInput)
		}
	}
	if !utf8.Valid(event.Data) {
		return nil, fmt.Errorf("%w: event data must contain valid UTF-8", ErrConversationInput)
	}
	if event.Kind == "permission" {
		if event.RequestID == "" || len(event.RequestID) > 4096 || len(event.Options) == 0 || len(event.Options) > 128 {
			return nil, fmt.Errorf("%w: invalid permission request", ErrConversationInput)
		}
		seen := map[string]bool{}
		for _, option := range event.Options {
			if option.ID == "" || strings.ContainsRune(option.ID, 0) || seen[option.ID] || len(option.ID) > 4096 || len(option.Name) > 4096 || len(option.Kind) > 64 || !utf8.ValidString(option.ID+option.Name+option.Kind) {
				return nil, fmt.Errorf("%w: invalid permission options", ErrConversationInput)
			}
			seen[option.ID] = true
		}
	}
	raw, err := json.Marshal(event)
	if err != nil || len(raw) > 4<<20 {
		return nil, fmt.Errorf("%w: conversation event must be valid JSON within 4 MiB", ErrConversationInput)
	}
	return raw, nil
}
