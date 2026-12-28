package storage

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nitecon/amux/worker/conversation"
)

func workerPoolFixture(t *testing.T) (*Store, WorkerPool, string) {
	t.Helper()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "worker-pool.db")
	s, err := openTestStore(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err = migrateWorkerPool(ctx, tx); err != nil {
		tx.Rollback()
		t.Fatal(err)
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	pool := WorkerPool{
		ID: uuid.NewString(), Server: "https://gateway.example", Project: "remote/project",
		Directory: t.TempDir(), Provider: "codex", OS: localWorkerOS(),
		Command: []string{"codex", "--full-auto"},
	}
	return s, pool, path
}

func createWorkerPool(t *testing.T, s *Store, pool WorkerPool) *WorkerPool {
	t.Helper()
	created, err := s.CreateWorkerPool(context.Background(), pool)
	if err != nil {
		t.Fatal(err)
	}
	return created
}

func TestWorkerPoolPersistsConfigurationSlotsAndReportsAcrossReopen(t *testing.T) {
	ctx := context.Background()
	s, pool, path := workerPoolFixture(t)
	pool.Project = " Remote/Project "
	created := createWorkerPool(t, s, pool)
	if _, err := s.AddWorkerPoolSlot(ctx, pool.ID); err != nil {
		t.Fatal(err)
	}
	if created.Project != "remote/project" {
		t.Fatalf("project was not normalized: %q", created.Project)
	}
	slots, err := s.WorkerPoolSlots(ctx, pool.ID)
	if err != nil || len(slots) != 2 {
		t.Fatalf("pool slots %+v: %v", slots, err)
	}
	first := slots[0]
	if first.Owner.Provider != pool.Provider || first.Owner.OS != pool.OS || first.Owner.SessionID == "" || first.Owner.InstanceID == "" || first.LastActivityAt == 0 {
		t.Fatalf("invalid initial slot %+v", first)
	}
	if _, err = s.NextWorkerPoolReport(ctx, pool.ID, first.ID); err != nil {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	loaded, err := reopened.WorkerPool(ctx, created.ID)
	if err != nil || loaded.Project != "remote/project" || len(loaded.Command) != len(pool.Command) {
		t.Fatalf("reopened pool %+v: %v", loaded, err)
	}
	next, err := reopened.NextWorkerPoolReport(ctx, pool.ID, first.ID)
	if err != nil || next.ReportSequence != 2 {
		t.Fatalf("reopened report sequence %+v: %v", next, err)
	}
}

func TestWorkerPoolAttachRetryPreservesRunStateAndFinishKeepsReportHistory(t *testing.T) {
	ctx := context.Background()
	s, pool, _ := workerPoolFixture(t)
	createWorkerPool(t, s, pool)
	slot := onlyPoolSlot(t, s, pool.ID)
	run := WorkerRun{
		ID: uuid.NewString(), Server: pool.Server, Project: pool.Project, ConversationID: uuid.NewString(),
		Directory: pool.Directory, Command: append([]string(nil), pool.Command...), Owner: slot.Owner,
	}
	if err := s.AttachWorkerPoolRun(ctx, pool.ID, slot.ID, run); err != nil {
		t.Fatal(err)
	}
	if _, err := s.QueueWorkerEvent(ctx, run.ID, structEventForPoolTest(run.Owner.InstanceID)); err != nil {
		t.Fatal(err)
	}
	queued, err := s.WorkerOutbox(ctx, run.ID, 10)
	if err != nil || len(queued) != 2 {
		t.Fatalf("worker outbox %+v: %v", queued, err)
	}
	for _, entry := range queued {
		if err = s.AckWorkerOutbox(ctx, run.ID, entry.Sequence, 1); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.AttachWorkerPoolRun(ctx, pool.ID, slot.ID, run); err != nil {
		t.Fatalf("lost-ack retry: %v", err)
	}
	saved, err := s.WorkerRun(ctx, run.ID)
	if err != nil || saved.NativeSessionID != run.Owner.InstanceID || saved.OutboxCursor != queued[1].Sequence || saved.EventCursor != 1 {
		t.Fatalf("retry changed saved run %+v: %v", saved, err)
	}
	planned, err := s.PrepareWorkerInstance(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	rotated := planned.PendingInstanceID
	if err = s.ActivateWorkerInstance(ctx, run.ID, rotated); err != nil {
		t.Fatal(err)
	}
	next, err := s.NextWorkerPoolReport(ctx, pool.ID, slot.ID)
	if err != nil || next.Owner.InstanceID != rotated || next.ReportSequence != 1 {
		t.Fatalf("report did not sync rotated owner %+v: %v", next, err)
	}
	finishedAt := time.UnixMilli(1_800_000_000_000)
	if err = s.FinishWorkerPoolRun(ctx, pool.ID, slot.ID, run.ID, finishedAt); err != nil {
		t.Fatal(err)
	}
	finished, err := s.NextWorkerPoolReport(ctx, pool.ID, slot.ID)
	if err != nil || finished.RunID != "" || finished.Owner.InstanceID == rotated ||
		finished.Owner.SessionID == next.Owner.SessionID || finished.ReportSequence != 2 || finished.LastActivityAt != finishedAt.UnixMilli() {
		t.Fatalf("finished slot must offer a new session %+v: %v", finished, err)
	}
	if used, err := s.WorkerSessionUsed(ctx, finished.Owner.SessionID); err != nil || used {
		t.Fatalf("new slot session already has a run: %v, %v", used, err)
	}
	if used, err := s.WorkerSessionUsed(ctx, next.Owner.SessionID); err != nil || !used {
		t.Fatalf("task agent session lost its run: %v, %v", used, err)
	}
	runOwner := next.Owner
	if err := s.AdoptIdleFollowUpOwner(ctx, pool.ID, slot.ID, run.ID, finished.Owner, runOwner); !errors.Is(err, ErrWorkerPoolConflict) {
		t.Fatalf("new session adopted another agent's run: %v", err)
	}
	if err := s.HostParkedWorkerRun(ctx, pool.ID, slot.ID, run.ID, next.Owner, runOwner); !errors.Is(err, ErrWorkerPoolConflict) {
		t.Fatalf("stale expected owner accepted: %v", err)
	}
	unchanged := onlyPoolSlot(t, s, pool.ID)
	if unchanged.Owner != finished.Owner {
		t.Fatalf("stale hosting changed slot owner: %+v", unchanged.Owner)
	}
	if err := s.HostParkedWorkerRun(ctx, pool.ID, slot.ID, run.ID, finished.Owner, runOwner); err != nil {
		t.Fatalf("idle slot could not host the parked task agent: %v", err)
	}
	if err := s.HostParkedWorkerRun(ctx, pool.ID, slot.ID, run.ID, runOwner, runOwner); !errors.Is(err, ErrWorkerPoolConflict) {
		t.Fatalf("task agent hosted twice: %v", err)
	}
	if err := s.AdoptIdleFollowUpOwner(ctx, pool.ID, slot.ID, run.ID, runOwner, runOwner); err != nil {
		t.Fatalf("hosted task agent rejected: %v", err)
	}
	first, err := s.NextWorkerPoolChatReport(ctx, pool.ID, false)
	if err != nil || first.ReportSequence != 1 || first.Owner.Provider != pool.Provider || first.Owner.OS != pool.OS {
		t.Fatalf("first chat report %+v: %v", first, err)
	}
	again, err := s.NextWorkerPoolChatReport(ctx, pool.ID, false)
	if err != nil || again.ReportSequence != 2 || again.Owner != first.Owner {
		t.Fatalf("chat session changed between reports %+v: %v", again, err)
	}
	rotatedChat, err := s.NextWorkerPoolChatReport(ctx, pool.ID, true)
	if err != nil || rotatedChat.ReportSequence != 3 || rotatedChat.Owner.SessionID == first.Owner.SessionID {
		t.Fatalf("chat session did not rotate %+v: %v", rotatedChat, err)
	}
	if saved, err := s.WorkerPoolChat(ctx, pool.ID); err != nil || saved != rotatedChat {
		t.Fatalf("saved chat session %+v: %v", saved, err)
	}
}

func TestWorkerPoolRejectsInvalidAndConflictingAttachments(t *testing.T) {
	ctx := context.Background()
	s, pool, _ := workerPoolFixture(t)
	createWorkerPool(t, s, pool)
	if _, err := s.AddWorkerPoolSlot(ctx, pool.ID); err != nil {
		t.Fatal(err)
	}
	slots, err := s.WorkerPoolSlots(ctx, pool.ID)
	if err != nil {
		t.Fatal(err)
	}
	run := WorkerRun{ID: uuid.NewString(), Server: pool.Server, Project: pool.Project, ConversationID: uuid.NewString(), Directory: pool.Directory, Command: pool.Command, Owner: slots[0].Owner}
	preloaded := run
	preloaded.EventCursor = 1
	if err = s.AttachWorkerPoolRun(ctx, pool.ID, slots[0].ID, preloaded); !errors.Is(err, ErrWorkerPoolInput) {
		t.Fatalf("preloaded progress accepted: %v", err)
	}
	badConfig := run
	badConfig.Directory = t.TempDir()
	if err = s.AttachWorkerPoolRun(ctx, pool.ID, slots[0].ID, badConfig); !errors.Is(err, ErrWorkerPoolConflict) {
		t.Fatalf("invalid config accepted: %v", err)
	}
	badOwner := run
	badOwner.Owner.InstanceID = uuid.NewString()
	if err = s.AttachWorkerPoolRun(ctx, pool.ID, slots[0].ID, badOwner); !errors.Is(err, ErrWorkerPoolConflict) {
		t.Fatalf("wrong owner accepted: %v", err)
	}
	if err = s.AttachWorkerPoolRun(ctx, pool.ID, slots[0].ID, run); err != nil {
		t.Fatal(err)
	}
	changedSession := run
	changedSession.Owner.SessionID = uuid.NewString()
	if err = s.AttachWorkerPoolRun(ctx, pool.ID, slots[0].ID, changedSession); !errors.Is(err, ErrWorkerPoolConflict) {
		t.Fatalf("changed stable session accepted on retry: %v", err)
	}
	if err = s.AttachWorkerPoolRun(ctx, pool.ID, slots[1].ID, run); !errors.Is(err, ErrWorkerPoolConflict) {
		t.Fatalf("run attached to two slots: %v", err)
	}
	other := run
	other.ID = uuid.NewString()
	other.ConversationID = uuid.NewString()
	other.Owner = slots[1].Owner
	if err = s.AttachWorkerPoolRun(ctx, pool.ID, slots[0].ID, other); !errors.Is(err, ErrWorkerPoolConflict) {
		t.Fatalf("active run overwritten: %v", err)
	}
	if err = s.FinishWorkerPoolRun(ctx, pool.ID, slots[0].ID, other.ID, time.Now()); !errors.Is(err, ErrWorkerPoolConflict) {
		t.Fatalf("wrong run finished slot: %v", err)
	}
	invalid := pool
	invalid.ID = "not-a-uuid"
	if _, err = s.CreateWorkerPool(ctx, invalid); !errors.Is(err, ErrWorkerPoolInput) {
		t.Fatalf("invalid pool ID accepted: %v", err)
	}
	invalid = pool
	invalid.Server = "https://user:secret@gateway.example"
	if _, err = s.CreateWorkerPool(ctx, invalid); !errors.Is(err, ErrWorkerPoolInput) {
		t.Fatalf("credential-bearing server accepted: %v", err)
	}
}

func TestClearMissingWorkerPoolRunPreservesHistoryAndActiveRuns(t *testing.T) {
	ctx := context.Background()
	s, pool, _ := workerPoolFixture(t)
	createWorkerPool(t, s, pool)
	if _, err := s.AddWorkerPoolSlot(ctx, pool.ID); err != nil {
		t.Fatal(err)
	}
	slots, err := s.WorkerPoolSlots(ctx, pool.ID)
	if err != nil {
		t.Fatal(err)
	}
	missing := uuid.NewString()
	if _, err := s.db.ExecContext(ctx, `UPDATE amux_worker_pool_slots SET run_id=?,report_sequence=42 WHERE id=?`, missing, slots[0].ID); err != nil {
		t.Fatal(err)
	}
	// Model an upgrade that deliberately keeps the old journal without importing it.
	if _, err := s.db.ExecContext(ctx, `CREATE TABLE amux_worker_runs(id TEXT PRIMARY KEY); INSERT INTO amux_worker_runs(id) VALUES(?)`, missing); err != nil {
		t.Fatal(err)
	}
	run := WorkerRun{ID: uuid.NewString(), Server: pool.Server, Project: pool.Project, ConversationID: uuid.NewString(), Directory: pool.Directory, Command: pool.Command, Owner: slots[1].Owner}
	if err := s.AttachWorkerPoolRun(ctx, pool.ID, slots[1].ID, run); err != nil {
		t.Fatal(err)
	}
	replacement := slots[0].Owner
	replacement.InstanceID = uuid.NewString()
	if err := s.ClearMissingWorkerPoolRun(ctx, pool.ID, slots[0].ID, missing, replacement); err != nil {
		t.Fatal(err)
	}
	if err := s.ClearMissingWorkerPoolRun(ctx, pool.ID, slots[0].ID, missing, replacement); !errors.Is(err, ErrWorkerPoolConflict) {
		t.Fatalf("stale clear was accepted: %v", err)
	}
	if err := s.ClearMissingWorkerPoolRun(ctx, pool.ID, slots[1].ID, run.ID, replacement); !errors.Is(err, ErrWorkerPoolConflict) {
		t.Fatalf("active run was cleared: %v", err)
	}
	recovered, err := s.WorkerPoolSlots(ctx, pool.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, slot := range recovered {
		if slot.ID == slots[0].ID {
			if slot.RunID != "" || slot.Owner.SessionID != slots[0].Owner.SessionID || slot.Owner.InstanceID == slots[0].Owner.InstanceID || slot.ReportSequence != 42 || slot.LastActivityAt != slots[0].LastActivityAt {
				t.Fatalf("recovered slot: %+v", slot)
			}
		} else if slot.RunID != run.ID || slot.Owner != run.Owner {
			t.Fatalf("active slot changed: %+v", slot)
		}
	}
	var retained string
	if err := s.db.QueryRowContext(ctx, `SELECT id FROM amux_worker_runs`).Scan(&retained); err != nil || retained != missing {
		t.Fatalf("historical journal changed: %q, %v", retained, err)
	}
	if _, err := s.NextWorkerPoolReport(ctx, pool.ID, slots[0].ID); err != nil {
		t.Fatalf("recovered slot cannot advertise: %v", err)
	}
}

func TestWorkerPoolReportSequenceIsMonotonicUnderConcurrency(t *testing.T) {
	ctx := context.Background()
	s, pool, _ := workerPoolFixture(t)
	createWorkerPool(t, s, pool)
	slot := onlyPoolSlot(t, s, pool.ID)
	const count = 24
	values := make(chan int64, count)
	var wg sync.WaitGroup
	for range count {
		wg.Add(1)
		go func() {
			defer wg.Done()
			next, err := s.NextWorkerPoolReport(ctx, pool.ID, slot.ID)
			if err != nil {
				t.Errorf("next report: %v", err)
				return
			}
			values <- next.ReportSequence
		}()
	}
	wg.Wait()
	close(values)
	seen := map[int64]bool{}
	for value := range values {
		if seen[value] {
			t.Fatalf("duplicate report sequence %d", value)
		}
		seen[value] = true
	}
	if len(seen) != count || !seen[1] || !seen[count] {
		t.Fatalf("report sequences were not contiguous: %v", seen)
	}
}

func TestWorkerPoolAddsAndRemovesSlots(t *testing.T) {
	ctx := context.Background()
	s, pool, _ := workerPoolFixture(t)
	createWorkerPool(t, s, pool)
	first := onlyPoolSlot(t, s, pool.ID)
	run := WorkerRun{ID: uuid.NewString(), Server: pool.Server, Project: pool.Project, ConversationID: uuid.NewString(), Directory: pool.Directory, Command: pool.Command, Owner: first.Owner}
	if err := s.AttachWorkerPoolRun(ctx, pool.ID, first.ID, run); err != nil {
		t.Fatal(err)
	}
	added, err := s.AddWorkerPoolSlot(ctx, pool.ID)
	if err != nil {
		t.Fatal(err)
	}
	slots, err := s.WorkerPoolSlots(ctx, pool.ID)
	if err != nil {
		t.Fatal(err)
	}
	running, err := s.ActiveWorkerPoolRuns(ctx, pool.Server, "")
	if err != nil {
		t.Fatal(err)
	}
	withoutBusy, err := s.ActiveWorkerPoolRuns(ctx, pool.Server, first.ID)
	if err != nil {
		t.Fatal(err)
	}
	otherGateway, err := s.ActiveWorkerPoolRuns(ctx, "https://other.example", "")
	if err != nil {
		t.Fatal(err)
	}
	_, missingPool := s.AddWorkerPoolSlot(ctx, uuid.NewString())
	busyRemoval := s.RemoveWorkerPoolSlot(ctx, pool.ID, first.ID)
	idleRemoval := s.RemoveWorkerPoolSlot(ctx, pool.ID, added.ID)
	repeatedRemoval := s.RemoveWorkerPoolSlot(ctx, pool.ID, added.ID)
	remaining, err := s.WorkerPoolSlots(ctx, pool.ID)
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name string
		got  any
		want any
	}{
		{name: "added slot is saved", got: len(slots), want: 2},
		{name: "added slot is idle", got: added.RunID, want: ""},
		{name: "added slot offers a new session", got: added.Owner.SessionID != "" && added.Owner.SessionID != first.Owner.SessionID, want: true},
		{name: "added slot uses the pool provider", got: added.Owner.Provider, want: pool.Provider},
		{name: "attached runs are counted", got: running, want: 1},
		{name: "the named slot is left out", got: withoutBusy, want: 0},
		{name: "another gateway's runs are not counted", got: otherGateway, want: 0},
		{name: "unknown pool gets no slot", got: errors.Is(missingPool, ErrWorkerPoolNotFound), want: true},
		{name: "busy slot is kept", got: errors.Is(busyRemoval, ErrWorkerPoolConflict), want: true},
		{name: "idle slot is removed", got: idleRemoval, want: error(nil)},
		{name: "removed slot is gone", got: errors.Is(repeatedRemoval, ErrWorkerPoolConflict), want: true},
		{name: "busy slot remains", got: len(remaining) == 1 && remaining[0].ID == first.ID, want: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.got != tt.want {
				t.Errorf("%s\n Recv: %#v\n Want %#v", tt.name, tt.got, tt.want)
			}
		})
	}
}

func TestValidWorkerPoolServerPreservesStorageOriginRules(t *testing.T) {
	for _, raw := range []string{
		"http://gateway.example",
		"https://gateway.example:8443",
	} {
		if !validWorkerPoolServer(raw) {
			t.Errorf("validWorkerPoolServer(%q) rejected", raw)
		}
	}
	for _, raw := range []string{
		"https://gateway.example/",
		"https://user:secret@gateway.example",
		"https://gateway.example?",
		"https://gateway.example:0",
		"https://gateway.example:65536",
		"https://gateway.example/path",
	} {
		if validWorkerPoolServer(raw) {
			t.Errorf("validWorkerPoolServer(%q) accepted", raw)
		}
	}
}

func onlyPoolSlot(t *testing.T, s *Store, poolID string) WorkerPoolSlot {
	t.Helper()
	slots, err := s.WorkerPoolSlots(context.Background(), poolID)
	if err != nil || len(slots) != 1 {
		t.Fatalf("slots %+v: %v", slots, err)
	}
	return slots[0]
}

func structEventForPoolTest(sessionID string) conversation.Event {
	return conversation.Event{Kind: "session_ready", SessionID: sessionID}
}

func TestDropWorkerPoolSlotDeletesBusySlot(t *testing.T) {
	ctx := context.Background()
	s, pool, _ := workerPoolFixture(t)
	createWorkerPool(t, s, pool)
	slot := onlyPoolSlot(t, s, pool.ID)
	run := WorkerRun{ID: uuid.NewString(), Server: pool.Server, Project: pool.Project, ConversationID: uuid.NewString(), Directory: pool.Directory, Command: pool.Command, Owner: slot.Owner}
	if err := s.AttachWorkerPoolRun(ctx, pool.ID, slot.ID, run); err != nil {
		t.Fatal(err)
	}
	if err := s.DropWorkerPoolSlot(ctx, pool.ID, slot.ID); err != nil {
		t.Fatal(err)
	}
	slots, err := s.WorkerPoolSlots(ctx, pool.ID)
	if err != nil || len(slots) != 0 {
		t.Errorf("slots after drop\n Recv: %#v, %v\n Want none", slots, err)
	}
	if _, err := s.WorkerRun(ctx, run.ID); err != nil {
		t.Errorf("dropped slot's run\n Recv: %v\n Want the run kept in the journal", err)
	}
}

func TestSetInactiveWorkerSlotOwnerReplacesOnlyTheExpectedIdleSession(t *testing.T) {
	tests := []struct {
		name     string
		attached bool
		stale    bool
		wantErr  error
	}{
		{name: "idle slot takes the given session"},
		{name: "slot with another session is left alone", stale: true, wantErr: ErrWorkerPoolConflict},
		{name: "slot with an attached run is left alone", attached: true, wantErr: ErrWorkerPoolConflict},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			s, pool, _ := workerPoolFixture(t)
			createWorkerPool(t, s, pool)
			slot := onlyPoolSlot(t, s, pool.ID)
			previous, next := slot.Owner, slot.Owner
			next.SessionID, next.InstanceID = uuid.NewString(), uuid.NewString()
			if tt.stale {
				previous.SessionID = uuid.NewString()
			}
			if tt.attached {
				run := WorkerRun{ID: uuid.NewString(), Server: pool.Server, Project: pool.Project, ConversationID: uuid.NewString(), Directory: pool.Directory, Command: pool.Command, Owner: slot.Owner}
				if err := s.AttachWorkerPoolRun(ctx, pool.ID, slot.ID, run); err != nil {
					t.Fatal(err)
				}
			}
			err := s.SetInactiveWorkerSlotOwner(ctx, pool.ID, slot.ID, previous, next)
			want := slot.Owner
			if tt.wantErr == nil {
				want = next
			}
			if got := onlyPoolSlot(t, s, pool.ID).Owner; !errors.Is(err, tt.wantErr) || got != want {
				t.Errorf("SetInactiveWorkerSlotOwner()\n Recv: %#v, %v\n Want %#v, %v", got, err, want, tt.wantErr)
			}
		})
	}
}
