package client

import (
	"context"
	"errors"
	"time"

	"github.com/nitecon/amux/config"
	gatewayclient "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/tasks/submission"
	"github.com/nitecon/amux/worker"
	"github.com/nitecon/amux/worktrees"
	"github.com/rs/zerolog/log"
)

// worktreeMaintenance reconciles all configured worktree roots on this host.
func worktreeMaintenance(store *storage.Store, client *gatewayclient.Client) worker.Maintenance {
	return func(ctx context.Context, run storage.WorkerRun) error {
		return reconcileWorktrees(ctx, store, client, run)
	}
}

// reconcileWorktrees is shared by worker hooks and the configured-client timer.
func reconcileWorktrees(ctx context.Context, store *storage.Store, client *gatewayclient.Client, run storage.WorkerRun) error {
	pools, err := store.WorkerPools(ctx, client.Endpoint())
	if err != nil {
		return err
	}
	var failures []error
	if run.ID == "" {
		settings := config.Get()
		for project, directory := range settings.Projects {
			if !settings.ExcludedProjects[project] {
				if err := submission.ReconcileExternalIntegrations(ctx, client, project, directory); err != nil {
					failures = append(failures, err)
				}
			}
		}
	}
	return errors.Join(append(failures, worktrees.CleanupHost(ctx, client, pools, run))...)
}

func startWorktreeReconciliation(ctx context.Context, store *storage.Store, client *gatewayclient.Client) func() {
	return watchWorktreeReconciliation(ctx, client, time.Second, func(ctx context.Context) error {
		return reconcileWorktrees(ctx, store, client, storage.WorkerRun{})
	})
}

func watchWorktreeReconciliation(parent context.Context, client *gatewayclient.Client, reconnectDelay time.Duration, reconcile func(context.Context) error) func() {
	ctx, cancel := context.WithCancel(parent)
	wake := make(chan struct{}, 1)
	watchDone := make(chan struct{})
	go func() {
		defer close(watchDone)
		for ctx.Err() == nil {
			// Ready also invalidates, covering changes made while this host was offline.
			_ = client.WatchNavigation(ctx, func() error {
				select {
				case wake <- struct{}{}:
				default:
				}
				return nil
			})
			select {
			case <-ctx.Done():
				return
			case <-time.After(reconnectDelay):
			}
		}
	}()
	done := make(chan struct{})
	go func() {
		defer close(done)
		run := func() {
			workCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
			if err := reconcile(workCtx); err != nil && ctx.Err() == nil {
				log.Warn().Err(err).Msg("reconcile managed worktrees")
			}
			cancel()
		}
		run()
		ticker := time.NewTicker(5 * time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-wake:
				run()
			case <-ticker.C:
				run()
			}
		}
	}()
	return func() { cancel(); <-watchDone; <-done }
}
