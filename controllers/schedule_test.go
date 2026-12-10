package controllers

import (
	"context"
	"errors"
	"testing"

	"github.com/nitecon/amux/fism"
)

func TestScheduleControllerReconcilesAtTheClockTickTime(t *testing.T) {
	var seen int64
	plugin := ScheduleController(func(_ context.Context, nowMS int64) error { seen = nowMS; return nil })
	if _, err := fism.NewRegistry([]fism.EventDefinition{ClockDefinition()}, []fism.ControllerDefinition{plugin.Definition}); err != nil {
		t.Fatal(err)
	}
	event := fism.Event{ID: "clock.tick", Version: 1, EmittedAt: 1234}
	if got := plugin.Exec[0](context.Background(), event, nil); got.Kind != fism.Continue || seen != 1234 {
		t.Fatalf("outcome=%+v seen=%d", got, seen)
	}
	failed := ScheduleController(func(context.Context, int64) error { return errors.New("database is locked") })
	if got := failed.Exec[0](context.Background(), event, nil); got.Kind != fism.Fail || got.Error != "database is locked" {
		t.Fatalf("failed reconcile outcome=%+v", got)
	}
	if got := ScheduleController(nil).Exec[0](context.Background(), event, nil); got.Kind != fism.Fail {
		t.Fatalf("nil reconciler outcome=%+v", got)
	}
}
