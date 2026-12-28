package storage

import (
	"context"
	"encoding/json"

	"github.com/nitecon/amux/worker/identity/agent"
)

type ConversationApproval struct {
	Project string            `json:"project"`
	TaskID  string            `json:"task_id,omitempty"`
	Owner   agent.Origin      `json:"owner"`
	Event   ConversationEvent `json:"event"`
}

// ConversationApprovals identifies unresolved permission events owned by the
// current execution. The permission command independently rechecks the fence.
func (s *Store) ConversationApprovals(ctx context.Context, project string) ([]ConversationApproval, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT c.project_ident,COALESCE(c.task_id,''),c.owner_json,e.conversation_id,e.sequence,e.event_id,e.event_json,e.created_at
 FROM amux_threads c JOIN amux_thread_events e ON e.conversation_id=c.id AND e.instance_id=json_extract(c.owner_json,'$.instance_id')
 WHERE c.project_ident=? AND json_extract(e.event_json,'$.kind')='permission'
 AND NOT EXISTS(SELECT 1 FROM thread_revoked r WHERE r.conversation_id=c.id)
 AND NOT EXISTS(SELECT 1 FROM amux_thread_commands d WHERE d.conversation_id=c.id AND d.permission_event_id=e.event_id)
 AND NOT EXISTS(SELECT 1 FROM amux_thread_events next WHERE next.conversation_id=c.id AND next.instance_id=e.instance_id AND next.sequence>e.sequence
  AND (json_extract(next.event_json,'$.kind') IN ('turn_completed','closed','owner_handoff') OR
  (json_extract(next.event_json,'$.kind')='permission_resolved' AND json_extract(next.event_json,'$.request_id')=json_extract(e.event_json,'$.request_id'))))
 ORDER BY e.created_at,e.event_id LIMIT 100`, project)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []ConversationApproval{}
	for rows.Next() {
		var info ConversationApproval
		var raw, owner string
		if err := rows.Scan(&info.Project, &info.TaskID, &owner, &info.Event.ConversationID, &info.Event.Sequence, &info.Event.ID, &raw, &info.Event.CreatedAt); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(owner), &info.Owner); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(raw), &info.Event.Event); err != nil {
			return nil, err
		}
		result = append(result, info)
	}
	return result, rows.Err()
}
