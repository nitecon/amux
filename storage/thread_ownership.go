package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/nitecon/amux/identity/agent"
)

// openOwnedThread opens a canonical thread in the transaction that established
// the task claim or authenticated the registered agent execution.
func openOwnedThread(ctx context.Context, tx *sql.Tx, project, id, taskID string, actor agent.Origin, principal string) (*Conversation, error) {
	current, err := readConversation(ctx, tx, project, id)
	if err != nil && !errors.Is(err, ErrConversationNotFound) {
		return nil, err
	}
	encoded, err := json.Marshal(actor)
	if err != nil {
		return nil, err
	}
	now := time.Now().UnixMilli()
	if current == nil {
		var task any
		if taskID != "" {
			task = taskID
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO amux_threads(id,project_ident,task_id,provider,owner_json,created_at,principal)
 VALUES(?,?,?,?,?,?,?)`, id, project, task, actor.Provider, string(encoded), now, principal); err != nil {
			return nil, err
		}
		return readConversation(ctx, tx, project, id)
	}
	if current.TaskID != taskID {
		return nil, ErrConversationConflict
	}
	var currentPrincipal string
	if err := tx.QueryRowContext(ctx, "SELECT principal FROM amux_threads WHERE id=?", id).Scan(&currentPrincipal); err != nil {
		return nil, err
	}
	if current.Owner == actor {
		if currentPrincipal != principal {
			return nil, ErrTaskOwnership
		}
		return current, nil
	}
	if taskID == "" && currentPrincipal != principal {
		return nil, ErrTaskOwnership
	}
	if err := handoffConversationCommands(ctx, tx, id, actor.InstanceID, now); err != nil {
		return nil, err
	}
	native := current.NativeSessionID
	if actor.SessionID != current.Owner.SessionID || actor.Provider != current.Provider || currentPrincipal != principal {
		native = ""
	}
	if _, err := tx.ExecContext(ctx, "UPDATE amux_threads SET owner_json=?,principal=?,provider=?,native_session_id=? WHERE id=?",
		string(encoded), principal, actor.Provider, native, id); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM thread_revoked WHERE conversation_id=?", id); err != nil {
		return nil, err
	}
	if err := appendOwnerHandoff(ctx, tx, id, current.NativeSessionID, current.Owner, actor, "owner_changed", "", now); err != nil {
		return nil, err
	}
	return readConversation(ctx, tx, project, id)
}

// ResetStandaloneThread starts a fresh server transcript for one agent. A
// reconnect never calls this, and all old append generations become invalid.
func (s *Store) ResetStandaloneThread(ctx context.Context, project, id string, generation int64, actor *agent.Origin) (*Conversation, error) {
	return s.mutateConversation(ctx, project, id, actor, func(tx *sql.Tx, c *Conversation, actor agent.Origin) error {
		if c.Owner != actor {
			return ErrTaskOwnership
		}
		return resetStandaloneThreadIn(ctx, tx, c, generation)
	})
}

func resetStandaloneThreadIn(ctx context.Context, tx *sql.Tx, c *Conversation, generation int64) error {
	if c.TaskID != "" || generation != c.Generation {
		return ErrConversationConflict
	}
	for _, statement := range []string{
		"DELETE FROM amux_thread_events WHERE conversation_id=?",
		"DELETE FROM amux_thread_command_changes WHERE conversation_id=?",
		"DELETE FROM amux_thread_commands WHERE conversation_id=?",
		"UPDATE amux_threads SET generation=generation+1,native_session_id='' WHERE id=?",
	} {
		if _, err := tx.ExecContext(ctx, statement, c.ID); err != nil {
			return err
		}
	}
	c.Generation++
	c.Watermark, c.NativeSessionID = 0, ""
	return nil
}
