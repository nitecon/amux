package storage

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/nitecon/amux/worker/identity/agent"
)

const allowReviewFallback = true

type reviewPreference struct {
	ProviderMismatch bool
	Contributor      bool
}

func reviewRank(ctx context.Context, q queryer, task *Task, origin agent.Origin) (reviewPreference, error) {
	var preference reviewPreference
	if !hasLabel(task.Labels, "task-review") {
		return preference, nil
	}

	preferred := ""
	providerLabelFound := false
	for _, label := range task.Labels {
		if len(label) >= len("review-provider:") && label[:len("review-provider:")] == "review-provider:" {
			preferred = label[len("review-provider:"):]
			providerLabelFound = true
			break
		}
	}
	if !providerLabelFound {
		for _, label := range task.Labels {
			if len(label) <= len("review-of:") || label[:len("review-of:")] != "review-of:" {
				continue
			}
			sourceID := label[len("review-of:"):]
			var provider sql.NullString
			err := q.QueryRowContext(ctx, `SELECT COALESCE(json_extract(owner_origin_json,'$.provider'),
				(SELECT json_extract(origin_json,'$.provider') FROM task_comments
				 WHERE task_id=tasks.id AND author_type='agent'
				 AND json_extract(origin_json,'$.provider') IS NOT NULL
				 ORDER BY created_at DESC,id DESC LIMIT 1)) FROM tasks WHERE id=?`, sourceID).Scan(&provider)
			if err != nil && err != sql.ErrNoRows {
				return preference, err
			}
			if provider.Valid {
				if opposite := oppositeReviewProvider(provider.String); opposite != nil {
					preferred = *opposite
				}
			}
			break
		}
	}
	preference.ProviderMismatch = preferred != "" && origin.Provider != preferred
	for _, label := range task.Labels {
		if len(label) <= len("review-exclude:") || label[:len("review-exclude:")] != "review-exclude:" {
			continue
		}
		excluded := label[len("review-exclude:"):]
		if origin.SessionID == excluded {
			preference.Contributor = true
			break
		}
	}
	return preference, nil
}

func ensureReviewer(ctx context.Context, q queryer, task *Task, origin *agent.Origin) error {
	if task == nil || origin == nil || !hasLabel(task.Labels, "task-review") {
		return nil
	}
	if hasLabel(task.Labels, "review-declined:"+origin.SessionID) {
		return fmt.Errorf("%w: this session declined the review", ErrTaskConflict)
	}
	// Admission has already succeeded for this exact owner. ResumeThread
	// verifies the successor belongs to the same session before recovery.
	if IsActiveTaskStatus(task.Status) && task.OwnerOrigin != nil && *task.OwnerOrigin == *origin {
		return nil
	}
	selected, err := reviewRank(ctx, q, task, *origin)
	if err != nil {
		return err
	}
	if selected == (reviewPreference{}) {
		return nil
	}
	if !allowReviewFallback {
		return fmt.Errorf("%w: review requires an independent reviewer of the preferred provider", ErrTaskConflict)
	}
	// Fallback requires a live execution that can start a fresh context.
	// A contributor can review only as the sole project session.
	live, _, err := livePresenceSnapshot(ctx, q, time.Now().UnixMilli())
	if err != nil {
		return err
	}
	clear := false
	for _, peer := range live {
		if peer.ProjectIdent != task.ProjectIdent {
			continue
		}
		if peer.Origin.SessionID == origin.SessionID {
			if peer.Origin == *origin {
				clear = peer.ReviewContextClear
			}
			continue
		}
		// A chat agent never reviews, so it is not an alternative reviewer.
		if chat, err := chatAgentSession(ctx, q, peer.Origin.SessionID); err != nil {
			return err
		} else if chat {
			continue
		}
		if selected.Contributor {
			return fmt.Errorf("%w: another project session is online", ErrTaskConflict)
		}
		rank, err := reviewRank(ctx, q, task, peer.Origin)
		if err != nil {
			return err
		}
		if rank == (reviewPreference{}) {
			return fmt.Errorf("%w: an independent preferred reviewer is online", ErrTaskConflict)
		}
	}
	if !clear {
		return fmt.Errorf("%w: fallback review requires a fresh context", ErrTaskConflict)
	}
	return nil
}
