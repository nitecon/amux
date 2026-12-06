package storage

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nitecon/amux/controllers"
	"github.com/nitecon/amux/conversation"
	"github.com/nitecon/amux/fism"
	"github.com/nitecon/amux/identity/agent"
)

func TestTimedHandoffSettlesTheFourthQuietInterval(t *testing.T) {
	for _, hasTarget := range []bool{false, true} {
		name := "waits for an eligible worker"
		if hasTarget {
			name = "transfers to an eligible worker"
		}
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			db := filepath.Join(t.TempDir(), "server.db")
			s, err := Open(ctx, db)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = s.Close() }()
			if err := s.InsertProject(ctx, Project{Ident: "demo", ChannelName: "internal", Kind: "adhoc"}); err != nil {
				t.Fatal(err)
			}
			origin := agent.Origin{SessionID: uuid.NewString(), InstanceID: uuid.NewString(), Provider: "codex", OS: "linux"}
			recipient := agent.Origin{SessionID: uuid.NewString(), InstanceID: uuid.NewString(), Provider: "claude", OS: "windows"}
			task, err := s.InsertTask(ctx, TaskInsert{Project: "demo", Title: "Resume this work", Reporter: "test"}, nil)
			if err != nil {
				t.Fatal(err)
			}
			task, err = s.TransitionTask(ctx, "demo", task.ID, "in_progress", &origin)
			if err != nil {
				t.Fatal(err)
			}
			thread, err := s.CreateConversation(ctx, "demo", task.ID, &origin)
			if err != nil {
				t.Fatal(err)
			}
			claimed, err := s.EnqueueConversationCommand(ctx, "demo", thread.ID, uuid.NewString(), conversation.Command{Kind: "prompt", Text: "Claimed"})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.ClaimConversationCommand(ctx, "demo", thread.ID, claimed.ID, &origin); err != nil {
				t.Fatal(err)
			}
			queued, err := s.EnqueueConversationCommand(ctx, "demo", thread.ID, uuid.NewString(), conversation.Command{Kind: "prompt", Text: "Queued"})
			if err != nil {
				t.Fatal(err)
			}
			baseline := time.UnixMilli(task.UpdatedAt)
			registry := handoffTestRegistry(t)
			tick := func(at time.Time) {
				t.Helper()
				event := fism.Event{UID: uuid.NewString(), ID: "clock.tick", Version: 1, EmittedAt: at.UnixMilli(), Payload: json.RawMessage(`{}`)}
				for range 2 {
					if err := s.ReconcileRouterProgress(ctx, registry, event); err != nil {
						t.Fatal(err)
					}
				}
			}
			tick(baseline.Add(5 * time.Minute))
			tick(baseline.Add(10 * time.Minute))
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			s, err = Open(ctx, db)
			if err != nil {
				t.Fatal(err)
			}
			tick(baseline.Add(15 * time.Minute))
			tick(baseline.Add(20*time.Minute - time.Millisecond))
			var nudges int
			if err := s.db.QueryRow("SELECT COUNT(*) FROM router_events WHERE id='agent.notify'").Scan(&nudges); err != nil || nudges != 3 {
				t.Fatalf("expected three durable nudges: %d %v", nudges, err)
			}
			detail, err := s.Task(ctx, "demo", task.ID)
			if err != nil || detail.Task.Handoff != nil || detail.Task.OwnerOrigin == nil || *detail.Task.OwnerOrigin != origin {
				t.Fatalf("ownership moved before 20 minutes: %+v %v", detail, err)
			}
			if err := s.SetTaskCheckoutBlock(ctx, "demo", task.ID, origin, "published branch unavailable"); err != nil {
				t.Fatal(err)
			}
			tick(baseline.Add(20*time.Minute - time.Millisecond))
			tick(baseline.Add(time.Hour))
			detail, err = s.Task(ctx, "demo", task.ID)
			if err != nil || detail.Task.Handoff != nil || detail.Task.OwnerOrigin == nil || *detail.Task.OwnerOrigin != origin {
				t.Fatalf("checkout block did not pause failover: %+v %v", detail, err)
			}
			if err := s.SetTaskCheckoutBlock(ctx, "demo", task.ID, origin, ""); err != nil {
				t.Fatal(err)
			}
			tick(baseline.Add(time.Hour))
			final := baseline.Add(time.Hour + time.Millisecond)
			if hasTarget {
				if _, err := s.RegisterTarget(ctx, "demo", TargetRegistration{Origin: recipient, Generation: recipient.InstanceID}, final); err != nil {
					t.Fatal(err)
				}
				if _, err := s.ReportPresence(ctx, PresenceReport{Source: "healthy", Sequence: 1, Agents: []PresenceAgent{
					{ProjectIdent: "demo", Origin: recipient, AutoAssign: true, ExecutionIdle: true, Generation: &recipient.InstanceID},
				}}, final); err != nil {
					t.Fatal(err)
				}
			}
			tick(final)
			detail, err = s.Task(ctx, "demo", task.ID)
			if err != nil || detail.Task.Status != "todo" || detail.Task.Handoff == nil || !detail.Task.Handoff.Forced || detail.Task.Handoff.PublishedCommit != "" {
				t.Fatalf("inactivity did not settle ownership: %+v %v", detail, err)
			}
			if hasTarget && (detail.Task.OwnerOrigin == nil || *detail.Task.OwnerOrigin != recipient) || !hasTarget && detail.Task.OwnerOrigin != nil {
				t.Fatalf("incorrect recovery recipient: %+v", detail.Task.OwnerOrigin)
			}
			commands, err := s.ConversationCommands(ctx, "demo", thread.ID, 0, 10)
			if err != nil || len(commands) != 2 || commands[0].State != "interrupted" || commands[1].ID != queued.ID || commands[1].State != "queued" {
				t.Fatalf("claimed and queued work were not reconciled: %+v %v", commands, err)
			}
			if _, err := s.FinishConversationCommand(ctx, "demo", thread.ID, claimed.ID, "done", &origin); !(errors.Is(err, ErrTaskOwnership) || errors.Is(err, ErrConversationConflict)) {
				t.Fatalf("stale owner was able to complete a command: %v", err)
			}
		})
	}
}

func handoffTestRegistry(t *testing.T) *fism.Registry {
	t.Helper()
	definitions := append(RouterPresenceEventDefinitions(), controllers.ClockDefinition(), controllers.ClientHeartbeatDefinition())
	definitions = append(definitions, controllers.NotificationEventDefinitions()...)
	registry, err := fism.NewRegistry(definitions, []fism.ControllerDefinition{{ID: "handoff-test-observer", Subscriptions: []fism.Subscription{
		{Event: controllers.NotifyEventID, MinVersion: 1, MaxVersion: 1},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	return registry
}
