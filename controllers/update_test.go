package controllers

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/nitecon/amux/fism"
	"github.com/nitecon/amux/update"
)

type serverUpdateFake struct {
	restart       bool
	tickErr       error
	restartingErr error
	committed     int
}

func (f *serverUpdateFake) Tick(context.Context, time.Time, func() bool) (bool, error) {
	return f.restart, f.tickErr
}

func (f *serverUpdateFake) Restarting(context.Context) error {
	if f.restartingErr == nil {
		f.committed++
	}
	return f.restartingErr
}

func TestUpdateControllerStopsTheServerOnceAfterCommittingTheRestart(t *testing.T) {
	auto, stops := &serverUpdateFake{}, 0
	controller := UpdateController(auto, func() { stops++ })
	if _, err := fism.NewRegistry([]fism.EventDefinition{ClockDefinition()}, []fism.ControllerDefinition{controller.Definition}); err != nil {
		t.Fatal(err)
	}
	tick := func() fism.Outcome {
		return controller.Exec[0](context.Background(), fism.Event{ID: "clock.tick", Version: 1, EmittedAt: 1000}, nil)
	}
	// Current, or a failed check: the server keeps running.
	auto.tickErr = errors.New("release lookup failed")
	if outcome := tick(); outcome.Kind != fism.Continue || stops != 0 {
		t.Fatalf("outcome = %+v, stops = %d", outcome, stops)
	}
	// Out of date, but the restart record cannot be committed: do not stop.
	auto.tickErr, auto.restart, auto.restartingErr = nil, true, errors.New("database is locked")
	if outcome := tick(); outcome.Kind != fism.Continue || stops != 0 {
		t.Fatalf("stopped without a committed restart record: %+v, stops = %d", outcome, stops)
	}
	auto.restartingErr = nil
	tick()
	tick()
	if stops != 1 || auto.committed == 0 {
		t.Fatalf("stops = %d, committed = %d", stops, auto.committed)
	}
}

type settingRecorder map[string]string

func (s settingRecorder) SetSetting(_ context.Context, key, value string) error {
	s[key] = value
	return nil
}

func TestUpdateStatusControllerKeepsTheLatestReportPerInstallation(t *testing.T) {
	saved := settingRecorder{}
	controller := UpdateStatusController(saved)
	for at, phase := range []string{update.PhaseAttempt, update.PhaseRestarted} {
		payload, _ := json.Marshal(update.Report{ID: "0193e4a0-0000-7000-8000-000000000001", Role: "client", Hostname: "builder", Phase: phase, From: "v1.0.0", To: "v1.0.1"})
		if err := ValidateUpdateReport(payload); err != nil {
			t.Fatal(err)
		}
		if outcome := controller.Exec[0](context.Background(), fism.Event{ID: UpdateReportedID, Version: 1, Payload: payload, EmittedAt: int64(at + 1)}, nil); outcome.Kind != fism.Continue {
			t.Fatalf("outcome = %+v", outcome)
		}
	}
	var status update.Status
	if err := json.Unmarshal([]byte(saved[UpdateStatusPrefix+"client.builder"]), &status); err != nil || len(saved) != 1 {
		t.Fatalf("saved = %v, err = %v", saved, err)
	}
	if status.Phase != update.PhaseRestarted || status.To != "v1.0.1" || status.At != 2 {
		t.Fatalf("status = %+v", status)
	}
}

func TestValidateUpdateReportRejectsIncompleteOrUnknownReports(t *testing.T) {
	for _, payload := range []string{
		`{"id":"not-a-uuid","role":"client","hostname":"h","phase":"running","from":"v1.0.0"}`,
		`{"id":"0193e4a0-0000-7000-8000-000000000001","role":"desktop","hostname":"h","phase":"running","from":"v1.0.0"}`,
		`{"id":"0193e4a0-0000-7000-8000-000000000001","role":"client","hostname":"h","phase":"paused","from":"v1.0.0"}`,
		`{"id":"0193e4a0-0000-7000-8000-000000000001","role":"client","hostname":"","phase":"running","from":"v1.0.0"}`,
		`{"id":"0193e4a0-0000-7000-8000-000000000001","role":"client","hostname":"h","phase":"running","from":"v1.0.0","extra":true}`,
	} {
		if err := ValidateUpdateReport([]byte(payload)); err == nil {
			t.Fatalf("accepted %s", payload)
		}
	}
}
