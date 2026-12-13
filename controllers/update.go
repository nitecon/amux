package controllers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/nitecon/amux/fism"
	"github.com/nitecon/amux/update"
	"github.com/rs/zerolog/log"
)

const (
	UpdateReportedID = "update.reported"
	// UpdateStatusPrefix starts the setting that holds each installation's latest report.
	UpdateStatusPrefix = "update.status."
)

// UpdateReportedDefinition declares the auto-update record sent by a server
// or client process.
func UpdateReportedDefinition() fism.EventDefinition {
	return fism.EventDefinition{ID: UpdateReportedID, Version: 1, Validate: ValidateUpdateReport}
}

// ValidateUpdateReport accepts exactly the fields of update.Report.
func ValidateUpdateReport(payload json.RawMessage) error {
	var report update.Report
	decoder := json.NewDecoder(bytes.NewReader(payload))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&report); err != nil {
		return errors.New("payload must be an update report")
	}
	if id, err := uuid.Parse(report.ID); err != nil || id.String() != report.ID {
		return errors.New("id must be a canonical UUID")
	}
	switch report.Role {
	case "server", "client":
	default:
		return errors.New("role must be server or client")
	}
	switch report.Phase {
	case update.PhaseRunning, update.PhaseAttempt, update.PhaseInstalled, update.PhaseFailed, update.PhaseRestarting, update.PhaseRestarted:
	default:
		return errors.New("unknown update phase")
	}
	if report.Hostname == "" || len(report.Hostname) > 255 || report.From == "" || len(report.From) > 64 ||
		len(report.To) > 64 || len(report.Operation) > 64 || len(report.Error) > 2048 {
		return errors.New("update report hostname, versions or error are missing or too long")
	}
	return nil
}

// UpdateStatusStore saves the latest report of each installation.
type UpdateStatusStore interface {
	SetSetting(ctx context.Context, key, value string) error
}

// UpdateStatusController keeps each installation's latest report after the
// event journal has pruned it.
func UpdateStatusController(store UpdateStatusStore) fism.Controller {
	return fism.Controller{
		Definition: fism.ControllerDefinition{
			ID:            "update-status",
			Subscriptions: []fism.Subscription{{Event: UpdateReportedID, MinVersion: 1, MaxVersion: 1}},
		},
		Exec: []fism.Step{func(ctx context.Context, event fism.Event, _ *fism.StepContext) fism.Outcome {
			var status update.Status
			if err := json.Unmarshal(event.Payload, &status.Report); err != nil {
				return fism.Outcome{Kind: fism.Fail, Error: err.Error()}
			}
			status.At = event.EmittedAt
			raw, err := json.Marshal(status)
			if err != nil {
				return fism.Outcome{Kind: fism.Fail, Error: err.Error()}
			}
			if err := store.SetSetting(ctx, UpdateStatusPrefix+status.Role+"."+status.Hostname, string(raw)); err != nil {
				return fism.Outcome{Kind: fism.Fail, Error: err.Error()}
			}
			return fism.Outcome{Kind: fism.Continue}
		}},
	}
}

// ServerUpdate checks the server's own installation.
type ServerUpdate interface {
	Tick(context.Context, time.Time, func() bool) (bool, error)
	Restarting(context.Context) error
}

// UpdateController keeps the server on its installed release. When the
// executable on disk is no longer the one this process started from, it
// commits the restart record and stops the server, which then exits with
// status 0 for its supervisor to start the installed binary.
func UpdateController(auto ServerUpdate, stop func()) fism.Controller {
	var stopped sync.Once
	return fism.Controller{
		Definition: fism.ControllerDefinition{
			ID:            "update",
			Subscriptions: []fism.Subscription{{Event: "clock.tick", MinVersion: 1, MaxVersion: 1}},
		},
		Exec: []fism.Step{func(ctx context.Context, event fism.Event, _ *fism.StepContext) fism.Outcome {
			restart, err := auto.Tick(ctx, time.UnixMilli(event.EmittedAt), nil)
			if err != nil {
				log.Warn().Ctx(ctx).Err(err).Msg("server auto update")
			}
			if !restart {
				return fism.Outcome{Kind: fism.Continue}
			}
			if err := auto.Restarting(ctx); err != nil {
				log.Warn().Ctx(ctx).Err(err).Msg("server auto update restart")
				return fism.Outcome{Kind: fism.Continue}
			}
			stopped.Do(func() {
				log.Info().Ctx(ctx).Msg("server is out of date; stopping so its supervisor starts the installed version")
				stop()
			})
			return fism.Outcome{Kind: fism.Continue}
		}},
	}
}
