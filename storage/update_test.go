package storage

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/nitecon/amux/conversation"
)

func TestHoldWorkerTurnsWaitsForARunningPromptAndHoldsNewOnes(t *testing.T) {
	ctx := context.Background()
	s, run := workerRunFixture(t)
	release, err := s.AcquireWorkerRun(run.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	prompt := func(sequence int64) ConversationCommand {
		c := ConversationCommand{ID: uuid.NewString(), ConversationID: run.ConversationID, Revision: 10 + sequence, Sequence: sequence,
			Command: conversation.Command{Kind: "prompt", Text: "Work"}, TargetInstanceID: run.Owner.InstanceID, State: "queued"}
		if err := s.ObserveWorkerCommand(ctx, run.ID, c); err != nil {
			t.Fatal(err)
		}
		return c
	}
	running := prompt(1)
	if err := s.ReserveWorkerPromptClaim(ctx, run.ID, running.ID); err != nil {
		t.Fatal(err)
	}
	if held, err := s.HoldWorkerTurns(ctx); err != nil || held {
		t.Fatalf("held = %t while a prompt is being claimed, err = %v", held, err)
	}
	if err := s.StartWorkerCommand(ctx, run.ID, running.ID); err != nil {
		t.Fatal(err)
	}
	if held, err := s.HoldWorkerTurns(ctx); err != nil || held {
		t.Fatalf("held = %t while a turn is running, err = %v", held, err)
	}
	if err := s.CompleteWorkerCommand(ctx, run.ID, running.ID, "done"); err != nil {
		t.Fatal(err)
	}
	if held, err := s.HoldWorkerTurns(ctx); err != nil || !held {
		t.Fatalf("held = %t between turns, err = %v", held, err)
	}

	// A prompt that arrives during the hold stays queued for the next process.
	next := prompt(2)
	if err := s.ReserveWorkerPromptClaim(ctx, run.ID, next.ID); !errors.Is(err, ErrWorkerHandoffFrozen) {
		t.Fatalf("prompt admitted during the hold: %v", err)
	}
	if err := s.StartWorkerCommand(ctx, run.ID, next.ID); !errors.Is(err, ErrWorkerHandoffFrozen) {
		t.Fatalf("prompt started during the hold: %v", err)
	}
	pending, err := s.WorkerCommands(ctx, run.ID)
	if err != nil || len(pending) != 1 || pending[0].Record.ID != next.ID || pending[0].State != "new" {
		t.Fatalf("held prompt is not queued: %+v, %v", pending, err)
	}
	s.ReleaseWorkerTurns()
	if err := s.ReserveWorkerPromptClaim(ctx, run.ID, next.ID); err != nil {
		t.Fatalf("prompt refused after the hold was released: %v", err)
	}
}

func TestSettingsRoundTripAndPrefixRead(t *testing.T) {
	ctx := context.Background()
	s := testStore(t)
	if value, err := s.Setting(ctx, "update.server.restart"); err != nil || value != "" {
		t.Fatalf("unset setting = %q, %v", value, err)
	}
	for key, value := range map[string]string{"update.status.client.b": "2", "update.status.client.a": "1", "update.server.restart": "x", "update.statusless": "y"} {
		if err := s.SetSetting(ctx, key, value); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.SetSetting(ctx, "update.server.restart", ""); err != nil {
		t.Fatal(err)
	}
	if value, err := s.Setting(ctx, "update.server.restart"); err != nil || value != "" {
		t.Fatalf("cleared setting = %q, %v", value, err)
	}
	values, err := s.SettingsWithPrefix(ctx, "update.status.")
	if err != nil || len(values) != 2 || values[0] != "1" || values[1] != "2" {
		t.Fatalf("prefix read = %v, %v", values, err)
	}
}
