package storage

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"

	"github.com/google/uuid"
	"github.com/nitecon/amux/worker/conversation"
)

func TestWorkerHandoffAdmissionAndDrain(t *testing.T) {
	ctx := t.Context()
	s, run := workerRunFixture(t)
	current := queueHandoffTestCommand(t, s, run, 1)
	later := queueHandoffTestCommand(t, s, run, 2)
	control := ConversationCommand{
		ID: uuid.NewString(), ConversationID: run.ConversationID, Revision: 3, Sequence: 3, State: "queued",
		TargetInstanceID: run.Owner.InstanceID, Command: conversation.Command{Kind: "cancel", PromptCommandID: current},
	}
	if err := s.ObserveWorkerCommand(ctx, run.ID, control); err != nil {
		t.Fatal(err)
	}
	if err := s.StartWorkerCommand(ctx, run.ID, current); err != nil {
		t.Fatal(err)
	}
	if _, err := s.QueueWorkerEvent(ctx, run.ID, conversation.Event{Kind: "session_ready", SessionID: "native"}); err != nil {
		t.Fatal(err)
	}
	owner, operation := run.Owner, uuid.NewString()
	directory := t.TempDir()
	staleOwner := owner
	staleOwner.InstanceID = uuid.NewString()
	if err := s.StageWorkerHandoff(ctx, run.ID, staleOwner, 1, operation, run.Directory, []byte(`{"target":"peer"}`)); !errors.Is(err, ErrConversationConflict) {
		t.Fatalf("stale owner staged: %v", err)
	}
	if err := s.StageWorkerHandoff(ctx, run.ID, owner, 2, operation, run.Directory, []byte(`{"target":"peer"}`)); !errors.Is(err, ErrConversationConflict) {
		t.Fatalf("stale generation staged: %v", err)
	}
	for _, request := range []string{`{"target":"peer"}`, `{ "target": "peer" }`} {
		if err := s.StageWorkerHandoff(ctx, run.ID, owner, 1, operation, directory, []byte(request)); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.StageWorkerHandoff(ctx, run.ID, owner, 1, operation, directory, []byte(`{"target":"other"}`)); !errors.Is(err, ErrConversationConflict) {
		t.Fatalf("accepted changed intent: %v", err)
	}
	if err := s.StageWorkerHandoff(ctx, run.ID, owner, 1, operation, run.Directory, []byte(`{"target":"peer"}`)); !errors.Is(err, ErrConversationConflict) {
		t.Fatalf("accepted same operation for a different checkout: %v", err)
	}
	if err := s.StageWorkerHandoff(ctx, run.ID, owner, 1, uuid.NewString(), run.Directory, []byte(`{"target":"peer"}`)); !errors.Is(err, ErrConversationConflict) {
		t.Fatalf("staged two operations on the same execution: %v", err)
	}
	if _, err := s.PrepareWorkerInstance(ctx, run.ID); !errors.Is(err, ErrWorkerHandoffFrozen) {
		t.Fatalf("takeover crossed stage fence: %v", err)
	}
	if commands, err := s.WorkerCommands(ctx, run.ID); err != nil || len(commands) != 1 || commands[0].Record.ID != control.ID {
		t.Fatalf("staged handoff did not expose only the running turn's control: %+v, %v", commands, err)
	}
	if err := s.StartWorkerCommand(ctx, run.ID, later); !errors.Is(err, ErrWorkerHandoffFrozen) {
		t.Fatalf("started a command listed before the fence: %v", err)
	}
	if _, err := s.BeginWorkerHandoffDrain(ctx, run.ID, owner, 1, operation); !errors.Is(err, ErrConversationConflict) {
		t.Fatalf("froze the active turn before settlement: %v", err)
	}
	if err := s.StartWorkerCommand(ctx, run.ID, control.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.CompleteWorkerCommand(ctx, run.ID, control.ID, "done"); err != nil {
		t.Fatal(err)
	}
	event, err := s.QueueWorkerEvent(ctx, run.ID, conversation.Event{Kind: "text_delta", SessionID: "native", Text: "handoff response"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.CompleteWorkerCommand(ctx, run.ID, current, "done"); err != nil {
		t.Fatal(err)
	}
	frozen, err := s.BeginWorkerHandoffDrain(ctx, run.ID, owner, 1, operation)
	if err != nil || frozen == nil || frozen.State != WorkerHandoffFrozen || frozen.Directory != directory {
		t.Fatalf("drain %+v, %v", frozen, err)
	}
	if _, err := s.QueueWorkerEvent(ctx, run.ID, conversation.Event{Kind: "text_delta", SessionID: "native", Text: "late output"}); !errors.Is(err, ErrWorkerHandoffFrozen) {
		t.Fatalf("wrote after drain: %v", err)
	}
	control.ID, control.Revision, control.Sequence = uuid.NewString(), 4, 4
	if err := s.ObserveWorkerCommand(ctx, run.ID, control); err != nil {
		t.Fatal(err)
	}
	if err := s.StartWorkerCommand(ctx, run.ID, control.ID); !errors.Is(err, ErrWorkerHandoffFrozen) {
		t.Fatalf("started control after freezing: %v", err)
	}
	if err := s.FinishWorkerHandoff(ctx, run.ID, owner, 1, operation); !errors.Is(err, ErrConversationConflict) {
		t.Fatalf("completed with pending output: %v", err)
	}
	outbox, err := s.WorkerOutbox(ctx, run.ID, 100)
	if err != nil || len(outbox) != 5 || outbox[3].ID != event || outbox[4].Kind != "result" || outbox[4].ID != current {
		t.Fatalf("outbox %+v, %v", outbox, err)
	}
	for _, row := range outbox {
		if err := s.AckWorkerOutbox(ctx, run.ID, row.Sequence, 0); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		if err := s.FinishWorkerHandoff(ctx, run.ID, owner, 1, operation); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.CancelWorkerHandoff(ctx, run.ID, owner, 1, operation); !errors.Is(err, ErrConversationConflict) {
		t.Fatalf("cancelled completed handoff: %v", err)
	}
	handoff, err := s.WorkerHandoff(ctx, run.ID)
	if err != nil || handoff == nil || handoff.State != WorkerHandoffCompleted || handoff.OperationID != operation || handoff.Directory != directory {
		t.Fatalf("completed handoff %+v, %v", handoff, err)
	}
}

func TestWorkerHandoffRecoveryAndCancellation(t *testing.T) {
	ctx := t.Context()
	s, run := workerRunFixture(t)
	command := queueHandoffTestCommand(t, s, run, 1)
	next := queueHandoffTestCommand(t, s, run, 2)
	if err := s.StartWorkerCommand(ctx, run.ID, command); err != nil {
		t.Fatal(err)
	}
	operation := uuid.NewString()
	request := []byte(`{"target":"peer"}`)
	if err := s.StageWorkerHandoff(ctx, run.ID, run.Owner, 1, operation, run.Directory, request); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		recovered, err := s.RecoverWorkerHandoff(ctx, run.ID, run.Owner, 1, operation)
		if err != nil || recovered == nil || recovered.State != WorkerHandoffFrozen {
			t.Fatalf("recovered handoff %+v, %v", recovered, err)
		}
	}
	outbox, err := s.WorkerOutbox(ctx, run.ID, 100)
	if err != nil || len(outbox) != 1 || outbox[0].Kind != "result" || outbox[0].ID != command ||
		string(outbox[0].Payload) != `{"command_id":"`+command+`","state":"interrupted"}` {
		t.Fatalf("recovered result %+v, %v", outbox, err)
	}
	for range 2 {
		if err := s.CancelWorkerHandoff(ctx, run.ID, run.Owner, 1, operation); err != nil {
			t.Fatal(err)
		}
	}
	if state, err := s.WorkerHandoff(ctx, run.ID); err != nil || state != nil {
		t.Fatalf("cancelled handoff is active: %+v, %v", state, err)
	}
	if err := s.StageWorkerHandoff(ctx, run.ID, run.Owner, 1, operation, run.Directory, request); !errors.Is(err, ErrConversationConflict) {
		t.Fatalf("cancelled intent replayed: %v", err)
	}
	if err := s.StartWorkerCommand(ctx, run.ID, next); err != nil {
		t.Fatal(err)
	}
	if err := s.StageWorkerHandoff(ctx, run.ID, run.Owner, 1, uuid.NewString(), run.Directory, request); err != nil {
		t.Fatal(err)
	}
}

func TestWorkerHandoffAndPromptAdmissionAreMutuallyExclusive(t *testing.T) {
	ctx := t.Context()
	s, run := workerRunFixture(t)
	command := queueHandoffTestCommand(t, s, run, 1)
	operation := uuid.NewString()
	request := json.RawMessage(`{"target":"peer"}`)
	if err := s.ReserveWorkerPromptClaim(ctx, run.ID, command); err != nil {
		t.Fatal(err)
	}
	if err := s.StageWorkerHandoff(ctx, run.ID, run.Owner, 1, operation, run.Directory, request); !errors.Is(err, ErrWorkerPromptClaimPending) {
		t.Fatalf("handoff overtook reserved claim: %v", err)
	}
	if err := s.ReleaseWorkerPromptClaim(ctx, run.ID, command); err != nil {
		t.Fatal(err)
	}
	if err := s.StageWorkerHandoff(ctx, run.ID, run.Owner, 1, operation, run.Directory, request); err != nil {
		t.Fatal(err)
	}
	if err := s.ReserveWorkerPromptClaim(ctx, run.ID, command); !errors.Is(err, ErrWorkerHandoffFrozen) {
		t.Fatalf("stale list reserved a prompt after staging: %v", err)
	}
	if err := s.CancelWorkerHandoff(ctx, run.ID, run.Owner, 1, operation); err != nil {
		t.Fatal(err)
	}
	if err := s.ReserveWorkerPromptClaim(ctx, run.ID, command); err != nil {
		t.Fatal(err)
	}
	// A crashed worker does not know whether its reservation reached the
	// gateway. On takeover, let the gateway's revised state decide.
	prepared, err := s.PrepareWorkerInstance(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.ActivateWorkerInstance(ctx, run.ID, prepared.PendingInstanceID); err != nil {
		t.Fatal(err)
	}
	retargeted := ConversationCommand{
		ID: command, ConversationID: run.ConversationID, Revision: 2, Sequence: 1, State: "queued",
		TargetInstanceID: prepared.PendingInstanceID, Command: conversation.Command{Kind: "prompt", Text: "work"},
	}
	if err := s.ObserveWorkerCommand(ctx, run.ID, retargeted); err != nil {
		t.Fatal(err)
	}
	if err := s.ReserveWorkerPromptClaim(ctx, run.ID, command); err != nil {
		t.Fatalf("retargeted prompt stayed reserved by a crashed execution: %v", err)
	}
}

func TestWorkerHandoffDrainSerializesAcrossStoreConnections(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "journal.sqlite")
	worker, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer worker.Close()
	stager, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	run := WorkerRun{ID: uuid.NewString(), Server: "https://gateway.test", Project: "tasks",
		ConversationID: uuid.NewString(), Directory: t.TempDir(), Owner: *taskActor(), ThreadGeneration: 1}
	if err := worker.SaveWorkerRun(ctx, run); err != nil {
		t.Fatal(err)
	}
	operation := uuid.NewString()
	if err := stager.StageWorkerHandoff(ctx, run.ID, run.Owner, run.ThreadGeneration, operation, run.Directory, []byte(`{"target":"peer"}`)); err != nil {
		t.Fatal(err)
	}
	if err := stager.Close(); err != nil {
		t.Fatal(err)
	}
	if h, err := worker.WorkerHandoff(ctx, run.ID); err != nil || h == nil || h.OperationID != operation || h.State != WorkerHandoffStaged || h.Directory != run.Directory {
		t.Fatalf("separate writer's stage was not visible: %+v, %v", h, err)
	}
	if _, err := worker.QueueWorkerEvent(ctx, run.ID, conversation.Event{Kind: "session_ready", SessionID: "native"}); err != nil {
		t.Fatal(err)
	}
	type appendResult struct {
		id  string
		err error
	}
	const count = 12
	begin := make(chan struct{})
	results := make(chan appendResult, count)
	for range count {
		go func() {
			<-begin
			id, err := worker.QueueWorkerEvent(ctx, run.ID, conversation.Event{Kind: "text_delta", SessionID: "native"})
			results <- appendResult{id, err}
		}()
	}
	barrier, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer barrier.Close()
	close(begin)
	if _, err := barrier.BeginWorkerHandoffDrain(ctx, run.ID, run.Owner, run.ThreadGeneration, operation); err != nil {
		t.Fatal(err)
	}
	accepted := map[string]bool{}
	for range count {
		result := <-results
		if result.err == nil {
			accepted[result.id] = true
		} else if !errors.Is(result.err, ErrWorkerHandoffFrozen) {
			t.Fatal(result.err)
		}
	}
	outbox, err := worker.WorkerOutbox(ctx, run.ID, 100)
	if err != nil || len(outbox) != 2+len(accepted) {
		t.Fatalf("outbox %+v, %v, accepted %+v", outbox, err, accepted)
	}
	for _, entry := range outbox[2:] {
		if !accepted[entry.ID] {
			t.Fatalf("unexpected event after drain: %+v", entry)
		}
	}
	if _, err := worker.QueueWorkerEvent(ctx, run.ID, conversation.Event{Kind: "text_delta", SessionID: "native"}); !errors.Is(err, ErrWorkerHandoffFrozen) {
		t.Fatalf("event committed after durable barrier: %v", err)
	}
}

func queueHandoffTestCommand(t *testing.T, s *Store, run *WorkerRun, sequence int64) string {
	t.Helper()
	id := uuid.NewString()
	command := ConversationCommand{
		ID: id, ConversationID: run.ConversationID, Revision: sequence, Sequence: sequence, State: "queued",
		TargetInstanceID: run.Owner.InstanceID, Command: conversation.Command{Kind: "prompt", Text: "work"},
	}
	if err := s.ObserveWorkerCommand(t.Context(), run.ID, command); err != nil {
		t.Fatal(err)
	}
	return id
}
