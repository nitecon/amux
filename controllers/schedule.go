package controllers

import (
	"context"

	"github.com/nitecon/amux/fism"
)

const schedulePluginID = "schedule"

// ScheduleController settles due task schedules on clock ticks. The tasks it
// starts are unowned, so the assignment controller routes them like any queued
// work. A failed pass is retried by the next tick.
func ScheduleController(reconcile func(ctx context.Context, nowMS int64) error) fism.Controller {
	return fism.Controller{
		Definition: fism.ControllerDefinition{
			ID:            schedulePluginID,
			Subscriptions: []fism.Subscription{{Event: "clock.tick", MinVersion: 1, MaxVersion: 1}},
		},
		Exec: []fism.Step{func(ctx context.Context, event fism.Event, _ *fism.StepContext) fism.Outcome {
			if reconcile == nil {
				return fism.Outcome{Kind: fism.Fail, Error: "schedule plugin reconciler is nil"}
			}
			if err := reconcile(ctx, event.EmittedAt); err != nil {
				return fism.Outcome{Kind: fism.Fail, Error: err.Error()}
			}
			return fism.Outcome{Kind: fism.Continue}
		}},
	}
}
