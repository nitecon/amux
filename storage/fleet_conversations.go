package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/nitecon/amux/eventbus"
	projectid "github.com/nitecon/amux/identity/project"
	"github.com/nitecon/amux/worker/conversation"
	"github.com/nitecon/amux/worker/identity/agent"
)

var ErrFleetAgentUnavailable = errors.New("agent is unavailable for fleet conversations")

type FleetConversation struct {
	Conversation
	Hostname string `json:"hostname"`
}

type FleetProviderExpectation struct {
	SessionID       string `json:"session_id"`
	InstanceID      string `json:"instance_id"`
	NativeSessionID string `json:"native_session_id"`
}

func migrateFleetConversations(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS amux_fleet_threads(
 conversation_id TEXT PRIMARY KEY REFERENCES amux_threads(id) ON DELETE CASCADE,
 project_ident TEXT NOT NULL REFERENCES projects(ident) ON DELETE CASCADE,
 session_id TEXT NOT NULL, principal TEXT NOT NULL, hostname TEXT NOT NULL);
 CREATE INDEX IF NOT EXISTS amux_fleet_threads_principal ON amux_fleet_threads(principal);`)
	return err
}

// OpenFleetConversation opens a chat agent UUID on its enrolled host. Viewers on
// another machine never replace the registered owner. Task agents have no chat.
func (s *Store) OpenFleetConversation(ctx context.Context, project, id string, now time.Time) (*FleetConversation, error) {
	project = projectid.NormalizeIdent(project)
	if key, err := uuid.Parse(id); err != nil || key == uuid.Nil || key.String() != id {
		return nil, fmt.Errorf("%w: agent ID must be a UUID", ErrConversationInput)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	record, err := getProject(ctx, tx, project)
	if err != nil {
		return nil, err
	}
	if record == nil || record.ArchivedAt != nil {
		return nil, ErrTaskNotFound
	}
	var origin agent.Origin
	var principal, hostname string
	err = tx.QueryRowContext(ctx, `SELECT a.session_id,a.instance_id,a.provider,a.os,s.principal,COALESCE(a.hostname,s.hostname,'')
 FROM amux_agents g JOIN amux_presence_agents a ON a.project_ident=g.project_ident AND a.session_id=g.active_session_id AND a.provider=g.provider
 JOIN amux_presence_sources s ON s.source=a.source AND s.principal=g.machine_id
 WHERE g.project_ident=? AND g.id=? AND g.chat=1 AND a.state!='gone' AND a.seen_at>=?
 AND a.report_kind='native' AND a.sequence=s.sequence AND a.sequence=s.principal_sequence
 ORDER BY a.seen_at DESC,a.instance_id LIMIT 1`, project, id, now.UnixMilli()-presenceGoneAfter).
		Scan(&origin.SessionID, &origin.InstanceID, &origin.Provider, &origin.OS, &principal, &hostname)
	if errors.Is(err, sql.ErrNoRows) {
		current, readErr := readConversation(ctx, tx, project, id)
		if errors.Is(readErr, ErrConversationNotFound) || (readErr == nil && current.TaskID != "") {
			return nil, ErrFleetAgentUnavailable
		}
		if readErr != nil {
			return nil, readErr
		}
		_ = tx.QueryRowContext(ctx, "SELECT hostname FROM amux_fleet_threads WHERE conversation_id=?", id).Scan(&hostname)
		current.FleetHostname = &hostname
		return &FleetConversation{Conversation: *current, Hostname: hostname}, nil
	}
	if err != nil {
		return nil, err
	}
	current, err := readConversation(ctx, tx, project, id)
	if err != nil && !errors.Is(err, ErrConversationNotFound) {
		return nil, err
	}
	if current != nil && current.Owner.SessionID == origin.SessionID {
		origin = current.Owner
	}
	info, err := openOwnedThread(ctx, tx, project, id, "", origin, principal)
	if err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO amux_fleet_threads(conversation_id,project_ident,session_id,principal,hostname)
 VALUES(?,?,?,?,?) ON CONFLICT(conversation_id) DO UPDATE SET session_id=excluded.session_id,principal=excluded.principal,hostname=excluded.hostname`,
		id, project, origin.SessionID, principal, hostname); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM thread_revoked WHERE conversation_id=?", id); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	s.wakeFleetThreads()
	info.FleetHostname = &hostname
	return &FleetConversation{Conversation: *info, Hostname: hostname}, nil
}

func (s *Store) FleetConversations(ctx context.Context, principal string) ([]FleetConversation, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+threadColumns+`,f.hostname
 FROM amux_fleet_threads f JOIN amux_threads c ON c.id=f.conversation_id JOIN projects p ON p.ident=f.project_ident
 WHERE f.principal=? AND p.archived_at IS NULL ORDER BY c.created_at,c.id`, principal)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []FleetConversation{}
	for rows.Next() {
		var hostname string
		info, err := scanConversation(rows, false, &hostname)
		if err != nil {
			return nil, err
		}
		info.FleetHostname = &hostname
		result = append(result, FleetConversation{Conversation: *info, Hostname: hostname})
	}
	return result, rows.Err()
}

func (s *Store) FleetConversationWriteAllowed(ctx context.Context, id, principal string) (bool, error) {
	var owner string
	err := s.db.QueryRowContext(ctx, "SELECT principal FROM amux_fleet_threads WHERE conversation_id=?", id).Scan(&owner)
	if errors.Is(err, sql.ErrNoRows) {
		return true, nil
	}
	return err == nil && principal != "" && owner == principal, err
}

func (s *Store) CloseFleetConversation(ctx context.Context, project, id, principal string, administrator bool) error {
	return s.mutateFleetThread(ctx, project, id, principal, administrator, func(tx *sql.Tx, info *Conversation) error {
		if err := rotateFleetProvider(ctx, tx, info, info.NativeSessionID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO thread_revoked(conversation_id,revoked_at) VALUES(?,?)`, id, time.Now().UnixMilli()); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "DELETE FROM amux_fleet_threads WHERE conversation_id=?", id)
		return err
	})
}

func (s *Store) ResetFleetConversation(ctx context.Context, project, id, principal string, administrator bool, generation int64) error {
	return s.mutateFleetThread(ctx, project, id, principal, administrator, func(tx *sql.Tx, info *Conversation) error {
		return resetStandaloneThreadIn(ctx, tx, info, generation)
	})
}

// RestartFleetProviderThread preserves the transcript when the native provider
// cannot resume it. Execution remains on the enrolled agent.
func (s *Store) RestartFleetProviderThread(ctx context.Context, project, id, principal string, expect FleetProviderExpectation) error {
	return s.mutateFleetThread(ctx, project, id, principal, false, func(tx *sql.Tx, info *Conversation) error {
		if info.Owner.SessionID != expect.SessionID || info.Owner.InstanceID != expect.InstanceID || info.NativeSessionID == "" || info.NativeSessionID != expect.NativeSessionID {
			return ErrConversationConflict
		}
		if err := rotateFleetProvider(ctx, tx, info, ""); err != nil {
			return err
		}
		// Tell the reader once; the new session is restored from this transcript.
		provider := "provider"
		if info.Provider != "" {
			provider = strings.ToUpper(info.Provider[:1]) + info.Provider[1:]
		}
		raw, err := encodeConversationEvent(conversation.Event{Kind: "local_error", SessionID: expect.NativeSessionID, Text: "The previous " + provider + " session could not be resumed, so this chat continues in a new session restored from the saved transcript."})
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO amux_thread_events(conversation_id,sequence,event_id,event_json,created_at,instance_id) VALUES(?,?,?,?,?,?)`, id, info.Watermark+1, uuid.NewString(), string(raw), time.Now().UnixMilli(), info.Owner.InstanceID)
		return err
	})
}

func rotateFleetProvider(ctx context.Context, tx *sql.Tx, info *Conversation, nativeID string) error {
	info.Owner.InstanceID = uuid.NewString()
	encoded, err := json.Marshal(info.Owner)
	if err != nil {
		return err
	}
	if err := handoffConversationCommands(ctx, tx, info.ID, info.Owner.InstanceID, time.Now().UnixMilli()); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "UPDATE amux_threads SET owner_json=?,native_session_id=? WHERE id=?", string(encoded), nativeID, info.ID)
	return err
}

func (s *Store) mutateFleetThread(ctx context.Context, project, id, principal string, administrator bool, change func(*sql.Tx, *Conversation) error) error {
	project = projectid.NormalizeIdent(project)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var owner string
	err = tx.QueryRowContext(ctx, "SELECT principal FROM amux_fleet_threads WHERE project_ident=? AND conversation_id=?", project, id).Scan(&owner)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrConversationNotFound
	}
	if err != nil {
		return err
	}
	if principal == "" || (!administrator && owner != principal) {
		return ErrTaskOwnership
	}
	info, err := readConversation(ctx, tx, project, id)
	if err != nil {
		return err
	}
	if err := change(tx, info); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.wakeFleetThreads()
	return nil
}

func (s *Store) wakeFleetThreads() {
	s.wakeConversations()
	_ = s.bus.Publish(eventbus.Event{Topic: eventbus.FleetConversationChanged})
}
