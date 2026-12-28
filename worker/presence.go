package worker

import (
	"context"
	"time"

	gatewayclient "github.com/nitecon/amux/gateway/client"
	projectid "github.com/nitecon/amux/identity/project"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/worker/identity/agent"
)

type presenceCheckoutResolver func(context.Context, string) (projectid.Identity, error)

func registerAndReportPresence(ctx context.Context, client *gatewayclient.Client, project, directory string, origin agent.Origin, hostname *string, slot int, chat bool, report storage.PresenceReport, resolve presenceCheckoutResolver) error {
	registered, err := registerTaskTargetWithResolver(ctx, client, project, directory, origin, hostname, slot, chat, resolve)
	if err != nil {
		return err
	}
	if registered.Agent != nil {
		for i := range report.Agents {
			report.Agents[i].AgentID = &registered.Agent.ID
		}
	}
	_, err = client.ReportPresence(ctx, report)
	return err
}

// RegisterTaskTarget refreshes the target directory supported by both gateways.
func RegisterTaskTarget(ctx context.Context, client *gatewayclient.Client, project, directory string, origin agent.Origin, hostname *string) error {
	_, err := registerTaskTarget(ctx, client, project, directory, origin, hostname, 0)
	return err
}

func registerTaskTarget(ctx context.Context, client *gatewayclient.Client, project, directory string, origin agent.Origin, hostname *string, ordinal int) (storage.RegisteredTarget, error) {
	return registerTaskTargetWithResolver(ctx, client, project, directory, origin, hostname, ordinal, false, nil)
}

func registerTaskTargetWithResolver(ctx context.Context, client *gatewayclient.Client, project, directory string, origin agent.Origin, hostname *string, ordinal int, chat bool, resolve presenceCheckoutResolver) (storage.RegisteredTarget, error) {
	if resolve == nil {
		resolve = projectid.Resolve
	}
	identity, err := resolve(ctx, directory)
	if err != nil {
		return storage.RegisteredTarget{}, err
	}
	request := storage.TargetRegistration{
		Origin: origin, Generation: origin.InstanceID,
		CanonicalRemote: optionalNonEmpty(identity.Upstream), Hostname: hostname,
	}
	if client.UsesEnrollment() {
		request.Slot, request.Chat = &ordinal, chat
	} else {
		name := agent.DisplayName(origin)
		request.DisplayName = &name
	}
	return client.RegisterTarget(ctx, project, request)
}

func optionalNonEmpty(value string) *string {
	if value == "" {
		return nil
	}
	return &value
}

func nextRunPresence(ctx context.Context, store *storage.Store, runID, clientRun string, empty bool) (storage.WorkerRun, storage.PresenceReport, *string, error) {
	current, err := store.NextWorkerRunReport(ctx, runID)
	if err != nil {
		return storage.WorkerRun{}, storage.PresenceReport{}, nil, err
	}
	machineOS, hostname := agent.MachineMetadata()
	report := storage.PresenceReport{
		Source: "worker:" + current.ID, Sequence: current.PresenceSequence,
		OS: machineOS, Hostname: hostname, ClientRun: &clientRun,
	}
	if !empty {
		generation := current.Owner.InstanceID
		report.Agents = []storage.PresenceAgent{{
			ProjectIdent: current.Project, Origin: current.Owner, Generation: &generation,
			Hostname: hostname, Goal: current.Goal, Busy: true, AutoAssign: false,
			ReviewContextClear: false,
		}}
	}
	return *current, report, hostname, nil
}

func sendRunPresence(ctx context.Context, client *gatewayclient.Client, run storage.WorkerRun, report storage.PresenceReport, hostname *string, resolve presenceCheckoutResolver) error {
	return registerAndReportPresence(ctx, client, run.Project, run.Directory, run.Owner, hostname, 0, false, report, resolve)
}

func omitRunPresence(client *gatewayclient.Client, store *storage.Store, runID, clientRun string) {
	cleanupCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, report, _, err := nextRunPresence(cleanupCtx, store, runID, clientRun, true)
	if err != nil {
		return
	}
	for cleanupCtx.Err() == nil {
		_, err = client.ReportPresence(cleanupCtx, report)
		if err == nil || !gatewayclient.Retryable(err) {
			return
		}
		if pause(cleanupCtx, 100*time.Millisecond) != nil {
			return
		}
	}
}
