package storage

import (
	"context"
	"database/sql"
	"testing"

	"github.com/nitecon/amux/worker/identity/agent"
)

func TestEnqueueTaskReviewsAfterASecondCompletion(t *testing.T) {
	tests := []struct {
		name string
		// closed lists the review stages of the first completion that
		// finished before the source task was completed again.
		closed []string
		// want is the number of review tasks per stage after both completions.
		want map[string]int
	}{
		{name: "closed reviews are queued again", closed: []string{"code", "documentation"}, want: map[string]int{"code": 2, "documentation": 2}},
		{name: "open review of the first completion is not duplicated", closed: []string{"code"}, want: map[string]int{"code": 2, "documentation": 1}},
		{name: "both reviews still open are kept", closed: nil, want: map[string]int{"code": 1, "documentation": 1}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := taskStore(t)
			ctx := context.Background()
			source := makeTask(t, s, nil)
			complete := func(doneAt int64) {
				t.Helper()
				if _, err := s.db.ExecContext(ctx, "UPDATE tasks SET status='done',task_type='software',done_at=? WHERE id=?", doneAt, source.ID); err != nil {
					t.Fatal(err)
				}
				err := s.taskMutation(ctx, nil, func(tx *sql.Tx, _ *agent.Origin) error {
					current, err := readTask(ctx, tx, "tasks", source.ID)
					if err != nil {
						return err
					}
					_, err = enqueueTaskReviews(ctx, tx, current)
					return err
				})
				if err != nil {
					t.Fatal(err)
				}
			}
			complete(100)
			for _, stage := range tt.closed {
				if _, err := s.db.ExecContext(ctx, "UPDATE tasks SET status='done' WHERE id=(SELECT review_task_id FROM task_reviews WHERE source_task_id=? AND stage=?)", source.ID, stage); err != nil {
					t.Fatal(err)
				}
			}
			complete(200)
			got := make(map[string]int)
			rows, err := s.db.QueryContext(ctx, "SELECT stage,COUNT(*) FROM task_reviews WHERE source_task_id=? GROUP BY stage", source.ID)
			if err != nil {
				t.Fatal(err)
			}
			defer rows.Close()
			for rows.Next() {
				var stage string
				var count int
				if err := rows.Scan(&stage, &count); err != nil {
					t.Fatal(err)
				}
				got[stage] = count
			}
			if got["code"] != tt.want["code"] || got["documentation"] != tt.want["documentation"] {
				t.Errorf("review tasks per stage after two completions\n Recv: %#v\n Want %#v", got, tt.want)
			}
		})
	}
}
