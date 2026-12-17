package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nitecon/amux/controllers"
	"github.com/nitecon/amux/fism"
	"github.com/nitecon/amux/worker/conversation"
	"github.com/nitecon/amux/worker/identity/agent"
)

const retentionTestDay int64 = 86_400_000

func retentionEvent(id string, at int64) fism.Event {
	return fism.Event{ID: id, Version: 1, UID: uuid.NewString(), EmittedAt: at}
}

func retentionInsertEvent(t *testing.T, s *Store, seq int64, at int64, state string) string {
	t.Helper()
	uid := uuid.NewString()
	if _, err := s.db.Exec(`INSERT INTO router_events(seq,uid,id,version,payload,source,emitted_at) VALUES(?,?,'fixture.event',1,'{}','test',?)`, seq, uid, at); err != nil {
		t.Fatal(err)
	}
	if state != "" {
		if _, err := s.db.Exec(`INSERT INTO router_deliveries(event_seq,plugin,state,next_attempt_at,updated_at) VALUES(?,'test',?,0,0)`, seq, state); err != nil {
			t.Fatal(err)
		}
	}
	return uid
}

func TestRouterRetentionStartupTickGuardAndOverflow(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	if _, err := s.db.Exec(`INSERT INTO projects(ident,channel_name,room_id,created_at) VALUES('p','test','',0)`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO messages(project_ident,source,content,sent_at,confirmed_at) VALUES('p','user','old',0,1)`); err != nil {
		t.Fatal(err)
	}
	started, count, err := s.ReconcileRouterRetention(ctx, retentionEvent("retention.startup", 10*retentionTestDay), 2, 2)
	if err != nil || !started || count != 1 {
		t.Fatalf("startup ran=%v deleted=%d err=%v", started, count, err)
	}
	for _, tc := range []struct {
		id string
		at int64
	}{
		{"retention.startup", 10 * retentionTestDay},
		{"clock.tick", 10*retentionTestDay + retentionTestDay - 1},
		{"clock.tick", 9 * retentionTestDay},
	} {
		ran, _, err := s.ReconcileRouterRetention(ctx, retentionEvent(tc.id, tc.at), 2, 2)
		if err != nil || ran {
			t.Fatalf("guarded event %s at %d: ran=%v err=%v", tc.id, tc.at, ran, err)
		}
	}
	ran, _, err := s.ReconcileRouterRetention(ctx, retentionEvent("clock.tick", 11*retentionTestDay), 2, 2)
	if err != nil || !ran {
		t.Fatalf("daily tick ran=%v err=%v", ran, err)
	}
	ran, _, err = s.ReconcileRouterRetention(ctx, retentionEvent("retention.startup", 11*retentionTestDay+1), 2, 2)
	if err != nil || !ran {
		t.Fatalf("fresh startup ran=%v err=%v", ran, err)
	}
	if _, _, err := s.ReconcileRouterRetention(ctx, retentionEvent("clock.tick", 12*retentionTestDay), ^uint64(0), ^uint64(0)); err != nil {
		t.Fatal(err)
	}
	if got := retentionCutoff(0, ^uint64(0)); got != -((1 << 63) - 1) {
		t.Fatalf("overflow cutoff=%d want saturated subtraction", got)
	}
}

func TestRouterRetentionUsesDistinctPoliciesAcrossStartupAndDailyTicks(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	now := 10 * retentionTestDay
	if _, err := s.db.Exec(`INSERT INTO projects(ident,channel_name,room_id,created_at) VALUES('p','fixture','',0)`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO messages(project_ident,source,content,sent_at,author_kind) VALUES
		('p','agent','old agent',?,NULL),('p','user','bot noise',?,'bot'),
		('p','agent','recent agent',?,NULL),('p','user','unanswered human',?,NULL)`,
		now-3*retentionTestDay, now-2*retentionTestDay, now-retentionTestDay, now-3*retentionTestDay); err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		id      string
		at      int64
		ran     bool
		deleted int64
	}{
		{"retention.startup", now, true, 2},
		{"retention.startup", now, false, 0},
		{"clock.tick", now + retentionTestDay - 1, false, 0},
		{"clock.tick", now + retentionTestDay, true, 0},
		{"retention.startup", now + retentionTestDay + 1, true, 1},
	} {
		ran, deleted, err := s.ReconcileRouterRetention(ctx, retentionEvent(step.id, step.at), 2, 1)
		if err != nil || ran != step.ran || deleted != step.deleted {
			t.Fatalf("cleanup %s at %d: ran=%v deleted=%d error=%v", step.id, step.at, ran, deleted, err)
		}
	}
	var content string
	if err := s.db.QueryRow(`SELECT content FROM messages`).Scan(&content); err != nil || content != "unanswered human" {
		t.Fatalf("unanswered input after repeated cleanup: %q %v", content, err)
	}
}

func TestRouterRetentionPruneCutoffStatusesAndCursorBoundary(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	now := 20 * retentionTestDay
	cutoff := now - retentionTestDay
	retentionInsertEvent(t, s, 1, cutoff-1, "completed")
	retentionInsertEvent(t, s, 2, cutoff, "stopped")
	retentionInsertEvent(t, s, 3, cutoff-1, "skipped")
	retentionInsertEvent(t, s, 4, cutoff-1, "failed")
	retentionInsertEvent(t, s, 5, cutoff-1, "pending")
	retentionInsertEvent(t, s, 6, cutoff-1, "running")
	retentionInsertEvent(t, s, 7, cutoff-1, "retrying")
	retentionInsertEvent(t, s, 8, cutoff-1, "")
	retentionInsertEvent(t, s, 9, cutoff-1, "")
	retentionInsertEvent(t, s, 10, cutoff-1, "completed")
	if _, err := s.db.Exec(`ALTER TABLE router_deliveries RENAME TO router_deliveries_checked;
		CREATE TABLE router_deliveries(event_seq INTEGER NOT NULL,plugin TEXT NOT NULL,state TEXT NOT NULL,PRIMARY KEY(event_seq,plugin));
		INSERT INTO router_deliveries SELECT event_seq,plugin,state FROM router_deliveries_checked;
		DROP TABLE router_deliveries_checked;
		INSERT INTO router_deliveries(event_seq,plugin,state) VALUES(8,'fixture','future-state');`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO remote_consumers(consumer_id,cursor,last_seen_at) VALUES('cursor',8,?)`, now); err != nil {
		t.Fatal(err)
	}
	started, _, err := s.ReconcileRouterRetention(ctx, retentionEvent("retention.startup", now), 100, 100)
	if err != nil || !started {
		t.Fatalf("reconcile ran=%v err=%v", started, err)
	}
	var remaining int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM router_events`).Scan(&remaining); err != nil {
		t.Fatal(err)
	}
	if remaining != 7 {
		rows, _ := s.db.Query(`SELECT seq FROM router_events ORDER BY seq`)
		var got []int64
		for rows.Next() {
			var seq int64
			_ = rows.Scan(&seq)
			got = append(got, seq)
		}
		_ = rows.Close()
		t.Fatalf("remaining=%d seqs=%v want 7 (inclusive cursor prunes seq<=8; cursor protects seq>8)", remaining, got)
	}
	if _, err := s.db.Exec(`UPDATE remote_consumers SET cursor=10`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE retention_runs SET completed_at=?`, now+1); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.ReconcileRouterRetention(ctx, retentionEvent("retention.startup", now+2), 100, 100); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM router_events WHERE seq=10`).Scan(&remaining); err != nil || remaining != 0 {
		t.Fatalf("cursor boundary sequence remains=%d err=%v", remaining, err)
	}
}

func TestRouterRetentionExpiresLeasesAndProtectsNativeCauses(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	now := 30 * retentionTestDay
	retentionInsertEvent(t, s, 1, now-2*retentionTestDay, "completed")
	presenceUID := retentionInsertEvent(t, s, 2, now-2*retentionTestDay, "completed")
	heartbeatUID := retentionInsertEvent(t, s, 3, now-2*retentionTestDay, "completed")
	retentionInsertEvent(t, s, 4, now-2*retentionTestDay, "completed")
	retentionInsertEvent(t, s, 5, now-2*retentionTestDay, "completed")
	if _, err := s.db.Exec(`INSERT INTO remote_consumers VALUES('orphan','stale-connection',0,?)`, now-retentionTestDay); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO remote_consumers VALUES('recent-offline',NULL,3,?)`, now-1); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO amux_presence_outbox(kind,payload,created_at,correlation) VALUES('cause','{}',?,?)`, now, presenceUID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO amux_heartbeat_outbox(uid,source,payload,created_at) VALUES(?,'test','{}',?)`, heartbeatUID, now); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.ReconcileRouterRetention(ctx, retentionEvent("retention.startup", now), 100, 100); err != nil {
		t.Fatal(err)
	}
	var consumers, found int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM remote_consumers`).Scan(&consumers); err != nil || consumers != 1 {
		t.Fatalf("consumer count=%d err=%v", consumers, err)
	}
	for _, uid := range []string{presenceUID, heartbeatUID} {
		if err := s.db.QueryRow(`SELECT COUNT(*) FROM router_events WHERE uid=?`, uid).Scan(&found); err != nil || found != 1 {
			t.Fatalf("protected event %s count=%d err=%v", uid, found, err)
		}
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM router_events WHERE seq=1`).Scan(&found); err != nil || found != 0 {
		t.Fatalf("expired lease or acknowledged event count=%d err=%v", found, err)
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM router_events WHERE seq IN (4,5)`).Scan(&found); err != nil || found != 2 {
		t.Fatalf("recent offline replay events count=%d err=%v", found, err)
	}
	if _, _, err := s.ReconcileRouterRetention(ctx, retentionEvent("clock.tick", now+retentionTestDay), 100, 100); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM remote_consumers`).Scan(&consumers); err != nil || consumers != 0 {
		t.Fatalf("expired offline consumers=%d err=%v", consumers, err)
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM router_events WHERE seq IN (4,5)`).Scan(&found); err != nil || found != 0 {
		t.Fatalf("expired cursor still blocked settled cleanup: count=%d err=%v", found, err)
	}
}

func TestRouterRetentionRollbackAndRetry(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	now := 40 * retentionTestDay
	retentionInsertEvent(t, s, 1, now-2*retentionTestDay, "completed")
	if _, err := s.db.Exec(`INSERT INTO projects(ident,channel_name,room_id,created_at) VALUES('p','test','',0)`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO messages(project_ident,source,content,sent_at,confirmed_at) VALUES('p','user','purge',0,1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO remote_consumers VALUES('expired',NULL,0,?)`, now-2*retentionTestDay); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`CREATE TRIGGER retention_checkpoint_failure BEFORE INSERT ON retention_runs BEGIN SELECT RAISE(ABORT,'injected'); END`); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.ReconcileRouterRetention(ctx, retentionEvent("retention.startup", now), 1, 1); err == nil {
		t.Fatal("expected checkpoint failure")
	}
	for query, want := range map[string]int{
		`SELECT COUNT(*) FROM router_events`:    1,
		`SELECT COUNT(*) FROM messages`:         1,
		`SELECT COUNT(*) FROM remote_consumers`: 1,
		`SELECT COUNT(*) FROM retention_runs`:   0,
	} {
		var got int
		if err := s.db.QueryRow(query).Scan(&got); err != nil || got != want {
			t.Fatalf("%s = %d, err %v; want %d", query, got, err, want)
		}
	}
	if _, err := s.db.Exec(`DROP TRIGGER retention_checkpoint_failure`); err != nil {
		t.Fatal(err)
	}
	ran, deleted, err := s.ReconcileRouterRetention(ctx, retentionEvent("retention.startup", now), 1, 1)
	if err != nil || !ran || deleted != 1 {
		t.Fatalf("retry ran=%v deleted=%d err=%v", ran, deleted, err)
	}
}

func TestRouterRetentionPrunesBacklogInBoundedBatches(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	for seq := int64(1); seq <= retentionPruneBatch+44; seq++ {
		retentionInsertEvent(t, s, seq, 0, "completed")
	}
	tx := mustBeginTx(t, s)
	deleted, err := pruneRouterRetentionIn(ctx, tx, retentionTestDay, nil, nil)
	if err != nil || deleted != retentionPruneBatch+44 {
		t.Fatalf("deleted=%d err=%v", deleted, err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	var remaining int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM router_events`).Scan(&remaining); err != nil || remaining != 0 {
		t.Fatalf("remaining=%d err=%v", remaining, err)
	}
}

func TestRouterRetentionIgnoredDeleteRollsBackAndCanRetry(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	now := 50 * retentionTestDay
	for seq := int64(1); seq <= retentionPruneBatch; seq++ {
		retentionInsertEvent(t, s, seq, now-2*retentionTestDay, "completed")
	}
	if _, err := s.db.Exec(`INSERT INTO remote_consumers VALUES('expired',NULL,0,?)`, now-2*retentionTestDay); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`CREATE TRIGGER ignore_router_retention_delete BEFORE DELETE ON router_events
		BEGIN SELECT RAISE(IGNORE); END`); err != nil {
		t.Fatal(err)
	}
	event := retentionEvent("retention.startup", now)
	if _, _, err := s.ReconcileRouterRetention(ctx, event, 1, 1); err == nil {
		t.Fatal("expected ignored candidate delete to fail retention")
	}
	for query, want := range map[string]int{
		`SELECT COUNT(*) FROM router_events`:    retentionPruneBatch,
		`SELECT COUNT(*) FROM remote_consumers`: 1,
		`SELECT COUNT(*) FROM retention_runs`:   0,
	} {
		var got int
		if err := s.db.QueryRow(query).Scan(&got); err != nil || got != want {
			t.Fatalf("%s = %d, err %v; want %d", query, got, err, want)
		}
	}
	if _, err := s.db.Exec(`DROP TRIGGER ignore_router_retention_delete`); err != nil {
		t.Fatal(err)
	}
	ran, _, err := s.ReconcileRouterRetention(ctx, event, 1, 1)
	if err != nil || !ran {
		t.Fatalf("retry ran=%v err=%v", ran, err)
	}
	var remaining int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM router_events`).Scan(&remaining); err != nil || remaining != 0 {
		t.Fatalf("retry left %d router events, err=%v", remaining, err)
	}
}

func mustBeginTx(t *testing.T, s *Store) *sql.Tx {
	t.Helper()
	tx, err := s.db.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback() })
	return tx
}

func TestRouterRetentionSchemaPreservesExistingRemoteConsumers(t *testing.T) {
	s := testStore(t)
	if _, err := s.db.Exec(`INSERT INTO remote_consumers VALUES('kept','connection',7,8)`); err != nil {
		t.Fatal(err)
	}
	tx, err := s.db.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := migrateRouterRetention(context.Background(), tx); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	var connection string
	var cursor int64
	if err := s.db.QueryRow(`SELECT connection_id,cursor FROM remote_consumers WHERE consumer_id='kept'`).Scan(&connection, &cursor); err != nil || connection != "connection" || cursor != 7 {
		t.Fatalf("existing consumer (%q,%d), err=%v", connection, cursor, err)
	}
	var index int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND name='idx_remote_consumers_cursor'`).Scan(&index); err != nil || index != 1 {
		t.Fatalf("cursor index count=%d err=%v", index, err)
	}
}

func TestRouterRetentionFencesUnacknowledgedCompletion(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	registry := routerTestRegistry(t, "worker")
	emitted, err := s.EmitRouterEvent(ctx, registry, routerTestRequest(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	oldEnough := emitted.Event.EmittedAt - 2*retentionTestDay
	if _, err := s.db.ExecContext(ctx, `UPDATE router_events SET emitted_at=? WHERE seq=?`, oldEnough, emitted.Event.Seq); err != nil {
		t.Fatal(err)
	}
	now := emitted.Event.EmittedAt
	token, err := s.AcquireRouterRuntime(ctx, registry, now)
	if err != nil {
		t.Fatal(err)
	}
	batch, err := s.ClaimRouterDeliveries(ctx, token, registry, now, 1)
	if err != nil || len(batch.Runs) != 1 {
		t.Fatalf("claim = %+v, %v", batch, err)
	}
	run := batch.Runs[0]
	// Model a commit that reached SQLite but whose successful acknowledgment was lost.
	if _, err := s.db.ExecContext(ctx, `UPDATE router_deliveries SET state='completed' WHERE event_seq=? AND plugin=?`, run.Event.Seq, run.Plugin); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.ReconcileRouterRetention(ctx, retentionEvent("retention.startup", now+1), 1, 1); err != nil {
		t.Fatal(err)
	}
	assertRetentionFenceCount(t, s, `SELECT COUNT(*) FROM router_events WHERE seq=?`, 1, run.Event.Seq)

	if err := s.FinishRouterDelivery(ctx, token, registry, run, fism.Outcome{Kind: fism.Continue}, now+2); err != nil {
		t.Fatalf("idempotent finish acknowledgment: %v", err)
	}
	if err := s.ReleaseRouterRuntime(ctx, token); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AcquireRouterRuntime(ctx, registry, now+3); err != nil {
		t.Fatalf("fresh runtime startup: %v", err)
	}
	if _, _, err := s.ReconcileRouterRetention(ctx, retentionEvent("retention.startup", now+3), 1, 1); err != nil {
		t.Fatal(err)
	}
	assertRetentionFenceCount(t, s, `SELECT COUNT(*) FROM router_events WHERE seq=?`, 0, run.Event.Seq)
}

func TestRouterRetentionFenceTracksPluginAndAttempt(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	registry := routerTestRegistry(t, "a", "b")
	emitted, err := s.EmitRouterEvent(ctx, registry, routerTestRequest(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	now := emitted.Event.EmittedAt
	if _, err := s.db.ExecContext(ctx, `UPDATE router_events SET emitted_at=? WHERE seq=?`, now-2*retentionTestDay, emitted.Event.Seq); err != nil {
		t.Fatal(err)
	}
	token, err := s.AcquireRouterRuntime(ctx, registry, now)
	if err != nil {
		t.Fatal(err)
	}
	first, err := s.ClaimRouterDeliveries(ctx, token, registry, now, 2)
	if err != nil || len(first.Runs) != 2 {
		t.Fatalf("first claim = %+v, %v", first, err)
	}
	for _, run := range first.Runs {
		if err := s.FinishRouterDelivery(ctx, token, registry, run, fism.Outcome{Kind: fism.Fail, Error: "retry"}, now); err != nil {
			t.Fatalf("first attempt failure: %v", err)
		}
	}
	second, err := s.ClaimRouterDeliveries(ctx, token, registry, now+1000, 2)
	if err != nil || len(second.Runs) != 2 {
		t.Fatalf("second claim = %+v, %v", second, err)
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE router_deliveries SET state='completed' WHERE event_seq=?`, emitted.Event.Seq); err != nil {
		t.Fatal(err)
	}
	for _, run := range first.Runs {
		if err := s.FinishRouterDelivery(ctx, token, registry, run, fism.Outcome{Kind: fism.Fail, Error: "stale"}, now+1001); err != nil {
			t.Fatalf("stale finish should be idempotent: %v", err)
		}
	}
	lease := s.routerLease()
	lease.mu.Lock()
	if len(lease.activeClaims) != 2 {
		lease.mu.Unlock()
		t.Fatalf("active claims after stale finish = %d, want 2", len(lease.activeClaims))
	}
	lease.mu.Unlock()
	if _, _, err := s.ReconcileRouterRetention(ctx, retentionEvent("retention.startup", now+1001), 1, 1); err != nil {
		t.Fatal(err)
	}
	assertRetentionFenceCount(t, s, `SELECT COUNT(*) FROM router_events WHERE seq=?`, 1, emitted.Event.Seq)
	for _, run := range second.Runs {
		if err := s.FinishRouterDelivery(ctx, token, registry, run, fism.Outcome{Kind: fism.Continue}, now+1002); err != nil {
			t.Fatal(err)
		}
	}
	lease.mu.Lock()
	remaining := len(lease.activeClaims)
	lease.mu.Unlock()
	if remaining != 0 {
		t.Fatalf("active claims after matching finishes = %d, want 0", remaining)
	}
	if _, _, err := s.ReconcileRouterRetention(ctx, retentionEvent("retention.startup", now+1002), 1, 1); err != nil {
		t.Fatal(err)
	}
	assertRetentionFenceCount(t, s, `SELECT COUNT(*) FROM router_events WHERE seq=?`, 0, emitted.Event.Seq)
}

func TestRouterRetentionReleaseFailureClearsFenceAndRunningStateProtects(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	registry := routerTestRegistry(t, "worker")
	emitted, err := s.EmitRouterEvent(ctx, registry, routerTestRequest(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	now := emitted.Event.EmittedAt
	token, err := s.AcquireRouterRuntime(ctx, registry, now)
	if err != nil {
		t.Fatal(err)
	}
	batch, err := s.ClaimRouterDeliveries(ctx, token, registry, now, 1)
	if err != nil || len(batch.Runs) != 1 {
		t.Fatalf("claim = %+v, %v", batch, err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if err := s.ReleaseRouterRuntime(canceled, token); !errors.Is(err, context.Canceled) {
		t.Fatalf("failed release error = %v", err)
	}
	lease := s.routerLease()
	lease.mu.Lock()
	active, claims := lease.active, len(lease.activeClaims)
	lease.mu.Unlock()
	if active || claims != 0 {
		t.Fatalf("lease active=%v claims=%d after failed release", active, claims)
	}
	if _, _, err := s.ReconcileRouterRetention(ctx, retentionEvent("retention.startup", now+1), 1, 1); err != nil {
		t.Fatal(err)
	}
	assertRetentionFenceCount(t, s, `SELECT COUNT(*) FROM router_events WHERE seq=?`, 1, emitted.Event.Seq)
	assertRetentionFenceCount(t, s, `SELECT COUNT(*) FROM router_deliveries WHERE event_seq=? AND state='running'`, 1, emitted.Event.Seq)
}

func assertRetentionFenceCount(t *testing.T, s *Store, query string, want int64, args ...any) {
	t.Helper()
	var got int64
	if err := s.db.QueryRow(query, args...).Scan(&got); err != nil || got != want {
		t.Fatalf("%s = %d, err=%v; want %d", query, got, err, want)
	}
}

func TestRouterRetentionAndClaimLeaseLockOrderDoesNotHang(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	registry := routerTestRegistry(t, "worker")
	emitted, err := s.EmitRouterEvent(ctx, registry, routerTestRequest(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	token, err := s.AcquireRouterRuntime(ctx, registry, emitted.Event.EmittedAt)
	if err != nil {
		t.Fatal(err)
	}
	lease := s.routerLease()
	lease.mu.Lock()
	started := make(chan struct{})
	retentionDone := make(chan error, 1)
	claimDone := make(chan error, 1)
	go func() {
		close(started)
		_, _, err := s.ReconcileRouterRetention(ctx, retentionEvent("retention.startup", emitted.Event.EmittedAt+1), 1, 1)
		retentionDone <- err
	}()
	<-started
	go func() {
		_, err := s.ClaimRouterDeliveries(ctx, token, registry, emitted.Event.EmittedAt+2, 1)
		claimDone <- err
	}()
	lease.mu.Unlock()
	for name, done := range map[string]<-chan error{"retention": retentionDone, "claim": claimDone} {
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("%s hung while sharing runtime lease lock", name)
		}
	}
}

func TestRetentionOnFullRustProfilePreservesUnansweredInputAndDelegationHistory(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "rust-retention.db")
	schema, err := os.ReadFile("testdata/task_status_legacy.sql")
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.ExecContext(ctx, "PRAGMA foreign_keys=ON"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, string(schema)); err != nil {
		t.Fatal(err)
	}
	seedRustTaskProfile(t, ctx, db)
	original := snapshotRustSchema(t, db)
	if _, err := db.ExecContext(ctx, `INSERT INTO messages(id,project_ident,source,content,sent_at,author_kind) VALUES
		(1,'rust-project','user','Unanswered human input',1,'human'),
		(2,'rust-project','user','Acknowledged input',1,'human'),
		(3,'rust-project','agent','Delegation complete',1,'agent');
		INSERT INTO agent_confirmations(agent_id,project_ident,message_id,confirmed_at) VALUES('fixture','rust-project',2,2);
		INSERT INTO task_delegations(id,source_project_ident,source_task_id,target_project_ident,target_task_id,created_at,completed_at,completion_message_id)
		VALUES('retained-delegation','rust-project','rust-source','rust-project','rust-review',1,2,3)`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	assertRustSchemaPreserved(t, s.db, original)
	event := fism.Event{UID: uuid.NewString(), ID: controllers.RetentionStartupID, Version: 1, EmittedAt: time.Now().UnixMilli()}
	ran, deleted, err := s.ReconcileRouterRetention(ctx, event, 1, 1)
	if err != nil || !ran || deleted != 2 {
		t.Fatalf("retained profile cleanup: ran=%v deleted=%d error=%v", ran, deleted, err)
	}
	assertEqual(t, s.db, "SELECT COUNT(*) FROM messages WHERE id=1 AND content='Unanswered human input'", int64(1))
	assertEqual(t, s.db, "SELECT COUNT(*) FROM agent_confirmations", int64(0))
	assertEqual(t, s.db, "SELECT completed_at FROM task_delegations WHERE id='retained-delegation'", int64(2))
	assertEqual(t, s.db, "SELECT COUNT(*) FROM task_delegations WHERE completion_message_id IS NULL", int64(1))
	assertEqual(t, s.db, "SELECT COUNT(*) FROM task_reviews WHERE source_task_id='rust-source'", int64(1))
	assertEqual(t, s.db, "SELECT COUNT(*) FROM task_event_deliveries", int64(1))
	assertEqual(t, s.db, "SELECT COUNT(*) FROM execution_runs WHERE id='rust-run'", int64(1))
	var violations int
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM pragma_foreign_key_check").Scan(&violations); err != nil || violations != 0 {
		t.Fatalf("retained profile foreign keys: %d %v", violations, err)
	}
}

func TestRetentionRuntimeKeepsOfflineNativeObligationsAndActiveDelivery(t *testing.T) {
	s, convo, owner := commandConversation(t)
	ctx := context.Background()
	if _, err := s.TransitionTask(ctx, "tasks", convo.TaskID, "in_progress", owner); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AppendConversationEvent(ctx, "tasks", convo.ID, uuid.NewString(), conversation.Event{Kind: "session_ready", SessionID: "native"}, owner); err != nil {
		t.Fatal(err)
	}
	command, err := s.EnqueueConversationCommand(ctx, "tasks", convo.ID, uuid.NewString(), conversation.Command{Kind: "prompt", Text: "Continue offline work"})
	if err != nil {
		t.Fatal(err)
	}
	run := WorkerRun{ID: uuid.NewString(), Server: "http://127.0.0.1:7913", Project: "tasks", ConversationID: convo.ID, Directory: t.TempDir(), Owner: *owner}
	if err := s.SaveWorkerRun(ctx, run); err != nil {
		t.Fatal(err)
	}
	if _, err := s.QueueWorkerEvent(ctx, run.ID, conversation.Event{Kind: "session_ready", SessionID: "native"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.QueueWorkerEvent(ctx, run.ID, conversation.Event{Kind: "text_delta", SessionID: "native", Text: "Unsent offline result"}); err != nil {
		t.Fatal(err)
	}
	changes, err := s.ConversationCommandChanges(ctx, "tasks", convo.ID, 0, 10)
	if err != nil || len(changes) != 1 || changes[0].ID != command.ID {
		t.Fatalf("command change feed: %+v %v", changes, err)
	}
	if err := s.ObserveWorkerCommand(ctx, run.ID, changes[0]); err != nil {
		t.Fatal(err)
	}
	zero := int64(0)
	if _, err := s.SubscribeTaskEvents(ctx, "native-connection", "native-consumer", &zero); err != nil {
		t.Fatal(err)
	}
	if _, err := s.OfferTaskEvent(ctx, "native-connection", "native-consumer", zero); err != nil {
		t.Fatal(err)
	}
	reviewSource := makeTask(t, s, owner)
	if _, err := s.db.ExecContext(ctx, `CREATE TRIGGER hold_retention_review BEFORE INSERT ON tasks WHEN NEW.reporter='amux-autoreview' BEGIN SELECT RAISE(ABORT,'offline review obligation'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpdateTaskWorkflow(ctx, "tasks", reviewSource.ID, TaskWorkflowUpdate{Status: "done", Changeset: json.RawMessage(`["main.go"]`)}, owner); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, "DROP TRIGGER hold_retention_review"); err != nil {
		t.Fatal(err)
	}
	entered := make(chan struct{})
	blocked := fism.Controller{
		Definition: fism.ControllerDefinition{ID: "blocked", Subscriptions: []fism.Subscription{{Event: "fixture.work", MinVersion: 1, MaxVersion: 1}}},
		Exec: []fism.Step{func(ctx context.Context, _ fism.Event, _ *fism.StepContext) fism.Outcome {
			close(entered)
			<-ctx.Done()
			return fism.Outcome{Kind: fism.Continue}
		}},
	}
	definitions := append(RouterPresenceEventDefinitions(), controllers.ClockDefinition(), controllers.RetentionStartupDefinition(), fism.EventDefinition{ID: "fixture.work", Version: 1, Validate: fism.Object})
	runtime, err := fism.NewRuntime(s, s.EventBus(), definitions, []fism.Controller{controllers.RetentionController(s, 1, 1), blocked}, fism.RunConfig{})
	if err != nil {
		t.Fatal(err)
	}
	old := time.Now().UTC().Add(-3 * 24 * time.Hour)
	seed := func(id string, completed bool) fism.Event {
		t.Helper()
		emitted, err := s.EmitRouterEvent(ctx, runtime.Registry(), fism.EmitRequest{ID: id, Version: 1, Source: "fixture", Payload: []byte(`{}`)})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.db.ExecContext(ctx, "UPDATE router_events SET emitted_at=? WHERE seq=?", old.UnixMilli(), emitted.Event.Seq); err != nil {
			t.Fatal(err)
		}
		if completed {
			if _, err := s.db.ExecContext(ctx, "UPDATE router_deliveries SET state='completed' WHERE event_seq=?", emitted.Event.Seq); err != nil {
				t.Fatal(err)
			}
		}
		emitted.Event.EmittedAt = old.UnixMilli()
		return emitted.Event
	}
	active, settled := seed("fixture.work", false), seed("fixture.work", true)
	cause, unread := seed("clock.tick", true), seed("fixture.work", true)
	// Materialize a causal batch whose accepted snapshots still await
	// controller settlement. Cleanup must retain their cause.
	at := old.Add(-31 * time.Second)
	agents := make([]PresenceAgent, 201)
	activity := at.UnixMilli()
	for i := range agents {
		agents[i] = PresenceAgent{ProjectIdent: "tasks", Origin: agent.Origin{SessionID: uuid.NewString(), InstanceID: uuid.NewString(), Provider: "codex", OS: "linux"}, LastActivityAt: &activity}
	}
	if ok, err := s.ReportPresence(ctx, PresenceReport{Source: "native-retention", Sequence: 1, Agents: agents}, at); err != nil || !ok {
		t.Fatalf("native presence backlog: %v %v", ok, err)
	}
	if err := s.ReconcileRouterPresence(ctx, runtime.Registry(), cause); err != nil {
		t.Fatal(err)
	}
	assertEqual(t, s.db, "SELECT COUNT(*) FROM amux_presence_outbox WHERE correlation='"+cause.UID+"'", int64(len(agents)))
	if _, err := s.db.ExecContext(ctx, "INSERT INTO remote_consumers(consumer_id,connection_id,cursor,last_seen_at) VALUES('offline',NULL,?,?)", cause.Seq, time.Now().UnixMilli()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, "INSERT INTO messages(project_ident,source,content,sent_at) VALUES('tasks','agent','old status',?),('tasks','user','unanswered question',?)", old.UnixMilli(), old.UnixMilli()); err != nil {
		t.Fatal(err)
	}
	protected := map[string]int64{}
	for _, table := range []string{"amux_thread_worker_runs", "amux_thread_worker_commands", "amux_thread_worker_outbox", "amux_threads", "amux_thread_events", "amux_thread_commands", "amux_thread_command_changes", "task_events", "task_stream_consumers", "task_event_deliveries", "task_review_outbox", "router_task_outbox", "amux_presence_outbox", "amux_heartbeat_outbox"} {
		var count int64
		if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+table).Scan(&count); err != nil || count == 0 {
			t.Fatalf("missing native fixture %s count=%d: %v", table, count, err)
		}
		protected[table] = count
	}
	stop := runRouterFixture(t, runtime)
	awaitRouterSignal(t, entered)
	startup, err := s.EmitRouterEvent(ctx, runtime.Registry(), fism.EmitRequest{ID: controllers.RetentionStartupID, Version: 1, Source: "runtime", Payload: []byte(`{}`)})
	if err != nil {
		t.Fatal(err)
	}
	waitRouterDeliveryState(t, s, startup.Event.Seq, "retention", "completed")
	for _, event := range []fism.Event{active, cause, unread} {
		var count int
		if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM router_events WHERE seq=?", event.Seq).Scan(&count); err != nil || count != 1 {
			t.Fatalf("deleted outstanding cause/replay/work seq=%d: %d %v", event.Seq, count, err)
		}
	}
	var count int
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM router_events WHERE seq=?", settled.Seq).Scan(&count); err != nil || count != 0 {
		t.Fatalf("settled acknowledged history survived cleanup: %d %v", count, err)
	}
	assertEqual(t, s.db, "SELECT COUNT(*) FROM messages", int64(1))
	var remaining string
	if err := s.db.QueryRowContext(ctx, "SELECT content FROM messages").Scan(&remaining); err != nil || remaining != "unanswered question" {
		t.Fatalf("lost unacknowledged human input: %q %v", remaining, err)
	}
	for table, before := range protected {
		assertEqual(t, s.db, "SELECT COUNT(*) FROM "+table, before)
	}
	current, err := s.Task(ctx, "tasks", convo.TaskID)
	if err != nil || current.Task.OwnerOrigin == nil || *current.Task.OwnerOrigin != *owner {
		t.Fatalf("retention changed offline ownership: %+v %v", current, err)
	}
	stop()
}
