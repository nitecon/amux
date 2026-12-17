package controllers

import (
	"context"
	"testing"

	"github.com/nitecon/amux/fism"
	"github.com/nitecon/amux/worker/identity/agent"
)

type nativeDeliveryFake struct{ pending bool }

func (f *nativeDeliveryFake) ReconcileNativeDelivery(context.Context, *fism.Registry, fism.Event) (bool, error) {
	return f.pending, nil
}

func TestStartupReminderCurrentAllowsSameSessionRestartOnly(t *testing.T) {
	before := &agent.Origin{SessionID: "session", InstanceID: "old", Provider: "codex", OS: "linux"}
	after := *before
	after.InstanceID = "new"
	if !StartupReminderCurrent("in_progress", before, &after) {
		t.Fatal("same-session restart rejected")
	}
	after.SessionID = "foreign"
	if StartupReminderCurrent("in_progress", before, &after) || StartupReminderCurrent("user_review", before, before) || StartupReminderCurrent("in_progress", before, nil) {
		t.Fatal("stale or missing owner accepted")
	}
}

func TestNativeDeliveryPluginSubscribesWithoutFIFOOrSwitchSetting(t *testing.T) {
	plugin := NativeDeliveryController(&nativeDeliveryFake{})
	if plugin.Definition.ID != "native-delivery" || plugin.Definition.FIFO {
		t.Fatalf("unexpected native delivery scheduling policy: %+v", plugin.Definition)
	}
	if len(plugin.PreExec) != 0 || len(plugin.Definition.Subscriptions) != 1 || plugin.Definition.Subscriptions[0].Event != NotifyEventID || plugin.Definition.Subscriptions[0].MinVersion != 1 || plugin.Definition.Subscriptions[0].MaxVersion != 1 || len(plugin.Definition.Subscriptions[0].DependsOn) != 0 {
		t.Fatalf("native delivery should subscribe directly to agent.notify without a new feature toggle: %+v", plugin)
	}
}
