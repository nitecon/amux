package worker

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/nitecon/amux/conversation"
	gatewayclient "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/identity/agent"
	"github.com/nitecon/amux/storage"
	"github.com/rs/zerolog/log"
)

// PoolConfig connects a saved native worker pool to its gateway and local
// provider runtime. The caller holds the host profile lock for RunPool's life.
type PoolConfig struct {
	Observe           EventObserver
	Maintenance       Maintenance
	Drain             <-chan struct{}
	StreamAssignments bool
	Store             *storage.Store
	Client            *gatewayclient.Client
	PoolID            string
	Open              Open
	PollInterval      time.Duration
	HeartbeatInterval time.Duration
	// PresenceChanged wakes local fleet chat allocation after a slot report is accepted.
	PresenceChanged func()
	// ClientRun identifies this worker engine lifetime across transport retries.
	ClientRun      string
	startupBlocked bool
}

var poolGuards sync.Map

// RunPool drives every saved slot using the same durable worker engine as
// Run. Slot state is the recovery record: active runs resume in place, while
// idle slots may adopt one server assignment at a time.
func RunPool(parent context.Context, config PoolConfig) error {
	return runPool(parent, config, time.Now)
}

func runPool(parent context.Context, config PoolConfig, retryNow func() time.Time) error {
	if config.Store == nil || config.Client == nil || config.PoolID == "" {
		return fmt.Errorf("worker pool requires local journal, gateway and pool ID")
	}
	if _, loaded := poolGuards.LoadOrStore(config.PoolID, struct{}{}); loaded {
		return fmt.Errorf("worker pool %q is already running in this process", config.PoolID)
	}
	defer poolGuards.Delete(config.PoolID)
	if config.ClientRun == "" {
		config.ClientRun = uuid.NewString()
	} else if parsed, err := uuid.Parse(config.ClientRun); err != nil || parsed.String() != config.ClientRun {
		return fmt.Errorf("worker client run must be a canonical UUID")
	}
	if config.Open == nil {
		config.Open = OpenNative
	}
	if config.PollInterval <= 0 {
		config.PollInterval = 2 * time.Second
	}
	if config.HeartbeatInterval <= 0 {
		config.HeartbeatInterval = 15 * time.Second
	}
	pool, err := config.Store.WorkerPool(parent, config.PoolID)
	if err != nil {
		return err
	}
	if pool.Server != config.Client.Endpoint() {
		return fmt.Errorf("worker pool belongs to another gateway")
	}
	slots, err := config.Store.WorkerPoolSlots(parent, config.PoolID)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	var group sync.WaitGroup
	poolDone := make(chan struct{})
	results := make(chan error, len(slots))
	for _, slot := range slots {
		slot := slot
		group.Add(1)
		go func() {
			defer group.Done()
			if err := runPoolSlot(ctx, config, *pool, slot, retryNow); err != nil && (ctx.Err() == nil || !errors.Is(err, ctx.Err())) {
				result := fmt.Errorf("worker pool slot %s: %w", slot.ID, err)
				log.Error().Err(result).Msg("worker pool slot stopped")
				results <- result
			}
		}()
	}
	go func() { group.Wait(); close(poolDone) }()
	select {
	case <-parent.Done():
	case <-poolDone:
	}
	cancel()
	group.Wait()
	close(results)
	var result error
	for err := range results {
		result = errors.Join(result, err)
	}
	return result
}

func poolPresence(ctx context.Context, config PoolConfig, pool storage.WorkerPool, slot storage.WorkerPoolSlot, busy bool) error {
	current, err := config.Store.NextWorkerPoolReport(ctx, pool.ID, slot.ID)
	if err != nil {
		return err
	}
	activity := current.LastActivityAt
	var last *int64
	if activity != 0 {
		last = &activity
	}
	// Every adopted task has a new conversation/run and starts a fresh native
	// session, including fallback reviews by a prior contributor/provider.
	machineOS, hostname := poolMachineMetadata()
	entry := storage.PresenceAgent{ProjectIdent: pool.Project, Origin: current.Owner, Generation: &current.Owner.InstanceID, Hostname: hostname, Goal: pool.Goal, Busy: busy, AutoAssign: !busy && !config.startupBlocked, ExecutionIdle: !busy, LastActivityAt: last, ReviewContextClear: true}
	report := storage.PresenceReport{Source: pool.ID + "/" + slot.ID, Sequence: current.ReportSequence, OS: machineOS, Hostname: hostname, Agents: []storage.PresenceAgent{entry}}
	if config.ClientRun != "" {
		report.ClientRun = &config.ClientRun
	}
	err = retry(ctx, func() error {
		return registerAndReportPresence(ctx, config.Client, pool.Project, pool.Directory, current.Owner, hostname, current.Ordinal, report)
	})
	if err == nil && config.PresenceChanged != nil {
		config.PresenceChanged()
	}
	return err
}

func poolMachineMetadata() (string, *string) {
	return agent.MachineMetadata()
}

func runPoolSlot(ctx context.Context, config PoolConfig, pool storage.WorkerPool, initial storage.WorkerPoolSlot, retryNow func() time.Time) error {
	var presenceMu sync.Mutex
	report := func(ctx context.Context, slot storage.WorkerPoolSlot, busy bool) error {
		presenceMu.Lock()
		defer presenceMu.Unlock()
		return poolPresence(ctx, config, pool, slot, busy)
	}
	takeover := func(followUp bool) func(context.Context, *storage.WorkerRun, agent.Origin) (*storage.WorkerRun, error) {
		return func(ctx context.Context, planned *storage.WorkerRun, owner agent.Origin) (*storage.WorkerRun, error) {
			presenceMu.Lock()
			defer presenceMu.Unlock()
			current, err := poolSlot(ctx, config.Store, pool.ID, initial.ID)
			if err != nil {
				return nil, err
			}
			run, err := resumeWorker(ctx, Config{Store: config.Store, Client: config.Client}, planned, owner)
			if err != nil {
				return nil, err
			}
			if followUp {
				if err := config.Store.AdoptIdleFollowUpOwner(ctx, pool.ID, initial.ID, run.ID, current.Owner, owner); err != nil {
					return nil, err
				}
			} else {
				current, err := poolSlot(ctx, config.Store, pool.ID, initial.ID)
				if err != nil {
					return nil, err
				}
				if current.RunID != run.ID {
					return nil, storage.ErrWorkerPoolConflict
				}
			}
			if err := poolPresence(ctx, config, pool, initial, true); err != nil {
				return nil, err
			}
			return run, nil
		}
	}
	slot, err := poolSlot(ctx, config.Store, pool.ID, initial.ID)
	if err != nil {
		return err
	}
	if slot.RunID != "" {
		if _, err := config.Store.WorkerRun(ctx, slot.RunID); errors.Is(err, storage.ErrConversationNotFound) {
			replacement := slot.Owner
			replacement.InstanceID = uuid.NewString()
			if err := config.Store.ClearMissingWorkerPoolRun(ctx, pool.ID, slot.ID, slot.RunID, replacement); err != nil {
				return err
			}
			log.Warn().Str("project", pool.Project).Str("slot", slot.ID).Str("run", slot.RunID).Msg("released worker slot with missing recovery run")
			slot.RunID, slot.Owner = "", replacement
		} else if err != nil {
			return err
		}
	}
	var activeCancel context.CancelFunc
	var activeDone chan error
	activeTask := ""
	var followUpDone chan error
	var followUpCancel context.CancelFunc
	var followUpRetryAt time.Time
	var followUpDelay time.Duration
	var nextProbe time.Time
	var followUpRun string
	var followUpFailure *providerStartFailure
	failedFollowUps := map[string]bool{}
	startupFailure, err := config.Store.WorkerSlotStartFailure(ctx, slot.ID)
	if err != nil {
		return err
	}
	config.startupBlocked = startupFailure != ""
	blockStartup := func(failure *providerStartFailure) error {
		presenceMu.Lock()
		defer presenceMu.Unlock()
		reason := fmt.Sprintf("%d attempts. Last error: %.900s", failure.attempts, failure.Error())
		if err := config.Store.SetWorkerSlotStartFailure(ctx, slot.ID, reason); err != nil {
			return err
		}
		startupFailure = reason
		config.startupBlocked = true
		nextProbe = retryNow().Add(time.Minute)
		return poolPresence(ctx, config, pool, slot, false)
	}
	defer func() {
		if activeCancel != nil {
			activeCancel()
			<-activeDone
		}
		if followUpDone != nil {
			followUpCancel()
			<-followUpDone
		}
		omitPoolSlot(config, pool, slot)
	}()
	if err := report(ctx, slot, slot.RunID != "" && !config.startupBlocked); err != nil && ctx.Err() == nil {
		if slot.RunID != "" && gatewayErrorCode(err, "agent_instance_retired") {
			// Resume the prepared instance before refreshing its presence.
		} else if slot.RunID != "" || !gatewayErrorCode(err, "agent_session_retired") {
			return err
		} else {
			if err := config.Store.RotateInactiveWorkerSlot(ctx, pool.ID, slot.ID, slot.Owner); err != nil {
				return err
			}
			var readErr error
			slot, readErr = poolSlot(ctx, config.Store, pool.ID, slot.ID)
			if readErr != nil {
				return readErr
			}
			if err := report(ctx, slot, false); err != nil {
				return err
			}
		}
	}
	if config.startupBlocked && slot.RunID != "" {
		if err := failPoolTaskStart(ctx, config, slot.RunID, "", startupFailure); err != nil {
			return err
		}
	}
	poll := time.NewTicker(config.PollInterval)
	defer poll.Stop()
	heartbeat := time.NewTicker(config.HeartbeatInterval)
	defer heartbeat.Stop()
	ready := make(chan struct{})
	close(ready)
	var scan, changes <-chan struct{}
	if config.StreamAssignments {
		scan = ready
		changes = config.Store.WorkerTaskChanges()
	}
	startFollowUp := func(polled bool) error {
		if !polled || retryNow().Before(followUpRetryAt) {
			return nil
		}
		id, err := pendingPoolFollowUp(ctx, config, pool, slot, failedFollowUps)
		if err != nil {
			log.Warn().Str("project", pool.Project).Err(err).Msg("could not check task conversation follow-ups")
			return nil
		}
		if id == "" {
			return nil
		}
		if err := report(ctx, slot, true); err != nil {
			return err
		}
		runCtx, stop := context.WithCancel(ctx)
		followUpCancel = stop
		followUpDone = make(chan error, 1)
		done := followUpDone
		previousFailure := followUpFailure
		if followUpRun != id {
			previousFailure = nil
		}
		followUpRun = id
		go func() {
			done <- Run(runCtx, Config{Store: config.Store, Client: config.Client, RunID: id, Open: config.Open, Observe: config.Observe, Maintenance: config.Maintenance, followUp: true, poolStartup: true, previousStartFailure: previousFailure, takeover: takeover(true)})
		}()
		return nil
	}
	drain := config.Drain
	for {
		polled := false
		select {
		case <-ctx.Done():
			return nil
		case <-scan:
			scan = nil
		case <-drain:
			drain = nil
		case <-changes:
			changes = config.Store.WorkerTaskChanges()
			if activeCancel != nil {
				continue
			}
		case err := <-activeDone:
			activeDone = nil
			activeCancel = nil
			if ctx.Err() != nil {
				return nil
			}
			var startup *providerStartFailure
			if errors.As(err, &startup) {
				if err := blockStartup(startup); err != nil {
					return err
				}
				if err := failPoolTaskStart(ctx, config, slot.RunID, activeTask, startupFailure); err != nil {
					return err
				}
				scan = ready
				continue
			}
			if taskErr := checkPoolTask(ctx, config, &slot, activeTask); !errors.Is(taskErr, errPoolTaskFinished) {
				if err != nil || taskErr != nil {
					return errors.Join(err, taskErr)
				}
				return fmt.Errorf("saved worker run ended unexpectedly")
			}
		case err := <-followUpDone:
			followUpCancel()
			followUpDone = nil
			if ctx.Err() != nil {
				return nil
			}
			followUpFailure = nil
			if errors.As(err, &followUpFailure) && followUpFailure.exhausted() {
				failedFollowUps[followUpRun] = true
				if err := blockStartup(followUpFailure); err != nil {
					return err
				}
				if err := failPoolTaskStart(ctx, config, followUpRun, "", startupFailure); err != nil {
					return err
				}
			}
			if err != nil {
				log.Warn().Str("project", pool.Project).Str("session", slot.Owner.SessionID).Err(err).Msg("task conversation follow-up stopped")
				if followUpDelay == 0 {
					followUpDelay = time.Second
				} else {
					followUpDelay = min(2*followUpDelay, 30*time.Second)
				}
				followUpRetryAt = retryNow().Add(followUpDelay)
			} else {
				followUpDelay = 0
				followUpRetryAt = time.Time{}
			}
			select {
			case <-config.Drain:
				return nil
			default:
			}
			if err := report(ctx, slot, false); err != nil {
				return err
			}
			scan = ready
			continue
		case <-heartbeat.C:
			fresh, err := poolSlot(ctx, config.Store, pool.ID, slot.ID)
			if err != nil {
				return err
			}
			slot = fresh
			if config.startupBlocked && !retryNow().Before(nextProbe) {
				nextProbe = retryNow().Add(time.Minute)
				probeCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
				probe, err := config.Open(probeCtx, storage.WorkerRun{Directory: pool.Directory, Owner: slot.Owner, Command: pool.Command}, func(context.Context, conversation.Event) error { return nil })
				cancel()
				if err == nil {
					_ = probe.Close()
					if err := config.Store.SetWorkerSlotStartFailure(ctx, slot.ID, ""); err != nil {
						return err
					}
					config.startupBlocked = false
				}
			}
			if err = report(ctx, slot, !config.startupBlocked && (slot.RunID != "" || followUpDone != nil)); err != nil {
				if ctx.Err() != nil {
					return nil
				}
				if slot.RunID != "" && gatewayErrorCode(err, "agent_instance_retired") {
					continue
				}
				return err
			}
			continue
		case <-poll.C:
			polled = true
		}
		if followUpDone != nil {
			continue
		}
		{
			fresh, err := poolSlot(ctx, config.Store, pool.ID, slot.ID)
			if err != nil {
				return err
			}
			slot = fresh
			if activeCancel != nil {
				if err := checkPoolTask(ctx, config, &slot, activeTask); err != nil {
					if errors.Is(err, errPoolTaskFinished) {
						activeCancel()
						<-activeDone
						activeCancel, activeDone = nil, nil
						if err = settleFinishedPoolRun(ctx, config, slot.RunID, activeTask); err != nil {
							return err
						}
						if err = config.Store.FinishWorkerPoolRun(ctx, pool.ID, slot.ID, slot.RunID, time.Now().UTC()); err != nil {
							return err
						}
						slot.RunID = ""
						if config.StreamAssignments {
							scan = ready
						}
						activeTask = ""
						select {
						case <-config.Drain:
							return nil
						default:
						}
						if err = report(ctx, slot, false); err != nil {
							return err
						}
						continue
					}
					return err
				}
				continue
			}
			if slot.RunID != "" {
				run, err := config.Store.WorkerRun(ctx, slot.RunID)
				if err != nil {
					return err
				}
				conv, err := retryValue(ctx, func() (*storage.Conversation, error) {
					return config.Client.Conversation(ctx, run.Project, run.ConversationID)
				})
				if err != nil {
					return err
				}
				activeTask = conv.TaskID
				if err = checkPoolTask(ctx, config, &slot, activeTask); err != nil {
					if errors.Is(err, errPoolTaskFinished) {
						if err = settleFinishedPoolRun(ctx, config, run.ID, activeTask); err != nil {
							return err
						}
						if err = config.Store.FinishWorkerPoolRun(ctx, pool.ID, slot.ID, run.ID, time.Now().UTC()); err != nil {
							return err
						}
						slot.RunID, activeTask = "", ""
						if config.StreamAssignments {
							scan = ready
						}
						select {
						case <-config.Drain:
							return nil
						default:
						}
						if err = report(ctx, slot, false); err != nil {
							return err
						}
						continue
					}
					return err
				}
				if config.startupBlocked {
					continue
				}
				activeCtx, stop := context.WithCancel(ctx)
				activeCancel = stop
				activeDone = make(chan error, 1)
				done := activeDone
				go func() {
					done <- Run(activeCtx, Config{Store: config.Store, Client: config.Client, RunID: run.ID, Open: config.Open, Observe: config.Observe, Maintenance: config.Maintenance, poolStartup: true, takeover: takeover(false)})
				}()
				continue
			}
			select {
			case <-config.Drain:
				return nil
			default:
			}
			if config.startupBlocked {
				continue
			}
			var pending storage.PendingWorkerTask
			if config.StreamAssignments {
				pending, err = config.Store.PendingWorkerTask(ctx, pool.Server, pool.Project, slot.Owner)
				if err != nil {
					return err
				}
				if pending.TaskID == "" {
					if err := startFollowUp(polled); err != nil {
						return err
					}
					continue
				}
			}
			reserved, err := reserveLargeCheckout(ctx, config.Client, pool.Project, pool.Directory, pending.TaskID, slot.Owner)
			if err != nil {
				log.Debug().Str("project", pool.Project).Err(err).Msg("worker assignment is waiting for an available checkout")
				continue
			}
			adopt := func() (*storage.WorkerAssignment, error) {
				return config.Client.AdoptWorkerTask(ctx, pool.Project, pending.TaskID, slot.Owner, pool.Goal)
			}
			var assignment *storage.WorkerAssignment
			if config.StreamAssignments {
				assignment, err = retryValue(ctx, adopt)
			} else {
				assignment, err = adopt()
			}
			if err != nil {
				if reserved != nil {
					_ = reserved.Close()
				}
				if gatewayclient.Retryable(err) {
					continue
				}
				return err
			}
			if assignment == nil {
				if reserved != nil {
					_ = reserved.Close()
				}
				if pending.TaskID != "" {
					if err := config.Store.ForgetWorkerTask(ctx, pool.Server, pool.Project, pending); err != nil {
						return err
					}
					scan = ready
					continue
				}
				if err := startFollowUp(polled); err != nil {
					return err
				}
				continue
			}
			run := storage.WorkerRun{ID: assignment.RunID, Server: config.Client.Endpoint(), Project: pool.Project, ConversationID: assignment.Conversation.ID, Directory: pool.Directory, Command: append([]string(nil), pool.Command...), Owner: assignment.Conversation.Owner, Goal: pool.Goal, ThreadGeneration: assignment.Conversation.Generation, NativeSessionID: assignment.Conversation.NativeSessionID}
			if err = config.Store.AttachWorkerPoolRun(ctx, pool.ID, slot.ID, run); err != nil {
				if reserved != nil {
					_ = reserved.Close()
				}
				return err
			}
			if pending.TaskID != "" {
				if err := config.Store.ForgetWorkerTask(ctx, pool.Server, pool.Project, pending); err != nil {
					if reserved != nil {
						_ = reserved.Close()
					}
					return err
				}
			}
			slot.RunID = run.ID
			if err = report(ctx, slot, true); err != nil {
				if reserved != nil {
					_ = reserved.Close()
				}
				return err
			}
			activeTask = assignment.Task.ID
			activeCtx, stop := context.WithCancel(ctx)
			activeCancel = stop
			activeDone = make(chan error, 1)
			done := activeDone
			go func() {
				done <- Run(activeCtx, Config{Store: config.Store, Client: config.Client, RunID: run.ID, Open: config.Open, Observe: config.Observe, Maintenance: config.Maintenance, poolStartup: true, checkoutReserved: reserved, takeover: takeover(false)})
			}()
		}
	}
}

// Only resume conversations with a recovery journal on this host. A slot may
// have processed other tasks since this run, so its current instance is only
// used for discovery. Run takes over from the saved conversation instance.
func pendingPoolFollowUp(ctx context.Context, config PoolConfig, pool storage.WorkerPool, slot storage.WorkerPoolSlot, failed map[string]bool) (string, error) {
	ids, err := config.Client.PendingTaskConversations(ctx, pool.Project, slot.Owner)
	var response *gatewayclient.HTTPError
	if errors.As(err, &response) && response.Status == 404 {
		return "", nil // Gateway predates task conversation follow-ups.
	}
	if err != nil {
		return "", err
	}
	for _, conversationID := range ids {
		id, err := config.Store.ConversationWorkerRunID(ctx, pool.Server, pool.Project, conversationID)
		if err != nil {
			return "", err
		}
		if id == "" || failed[id] {
			continue
		}
		run, err := config.Store.WorkerRun(ctx, id)
		if err != nil {
			return "", err
		}
		if run.Owner.SessionID != slot.Owner.SessionID || run.Directory != pool.Directory || run.Owner.Provider != pool.Provider || run.Owner.OS != pool.OS {
			continue
		}
		if run.NativeSessionID == "" {
			recovered, err := missingThreadRestarted(ctx, config.Client, run)
			if err != nil {
				return "", err
			}
			if !recovered {
				continue
			}
		}
		return id, nil
	}
	return "", nil
}

func failPoolTaskStart(ctx context.Context, config PoolConfig, runID, taskID, reason string) error {
	run, err := config.Store.WorkerRun(ctx, runID)
	if err != nil {
		return err
	}
	if taskID == "" {
		conv, err := retryValue(ctx, func() (*storage.Conversation, error) {
			return config.Client.Conversation(ctx, run.Project, run.ConversationID)
		})
		if err != nil {
			return err
		}
		taskID = conv.TaskID
	}
	task, err := retryValue(ctx, func() (*storage.Task, error) { return config.Client.Task(ctx, run.Project, taskID) })
	if err != nil || !storage.IsActiveTaskStatus(task.Status) || task.OwnerOrigin == nil || *task.OwnerOrigin != run.Owner {
		return err
	}
	return retry(ctx, func() error {
		return config.Client.FailTaskProviderStart(ctx, run.Project, taskID, run.Owner, reason)
	})
}

var errPoolTaskFinished = errors.New("worker pool task is no longer owned and active")

func gatewayErrorCode(err error, code string) bool {
	var response *gatewayclient.HTTPError
	return errors.As(err, &response) && response.Code == code
}

func settleFinishedPoolRun(ctx context.Context, config PoolConfig, runID, taskID string) error {
	run, err := config.Store.WorkerRun(ctx, runID)
	if err != nil {
		return err
	}
	task, err := retryValue(ctx, func() (*storage.Task, error) {
		return config.Client.Task(ctx, run.Project, taskID)
	})
	if err != nil {
		return err
	}
	conv, err := retryValue(ctx, func() (*storage.Conversation, error) {
		return config.Client.Conversation(ctx, run.Project, run.ConversationID)
	})
	if err != nil {
		return err
	}
	if conv.Owner != run.Owner || (task.OwnerOrigin == nil && task.Handoff != nil && task.Handoff.Previous == run.Owner) {
		return config.Store.DiscardFencedWorkerOutbox(ctx, runID, run.Owner)
	}
	return retry(ctx, func() error { return Flush(ctx, config.Store, config.Client, runID) })
}

func checkPoolTask(ctx context.Context, config PoolConfig, slot *storage.WorkerPoolSlot, taskID string) error {
	return checkRunTask(ctx, config.Store, config.Client, slot.RunID, taskID)
}

func checkRunTask(ctx context.Context, store *storage.Store, client *gatewayclient.Client, runID, taskID string) error {
	if taskID == "" {
		return fmt.Errorf("saved worker conversation has no task ID")
	}
	before, err := store.WorkerRun(ctx, runID)
	if err != nil {
		return err
	}
	task, err := retryValue(ctx, func() (*storage.Task, error) { return client.Task(ctx, before.Project, taskID) })
	if err != nil {
		return err
	}
	// Reload after the remote read. Run may have rotated the conversation owner
	// while Task was in flight, so compare against the latest durable instance.
	run, err := store.WorkerRun(ctx, runID)
	if err != nil {
		return err
	}
	if before.Owner != run.Owner {
		return nil
	}
	owned := func(owner *agent.Origin, expected agent.Origin) bool {
		return owner != nil && *owner == expected
	}
	pendingOwner := run.Owner
	if run.PendingInstanceID != "" {
		pendingOwner.InstanceID = run.PendingInstanceID
	}
	if !storage.IsActiveTaskStatus(task.Status) || !owned(task.OwnerOrigin, run.Owner) && !(run.PendingInstanceID != "" && owned(task.OwnerOrigin, pendingOwner)) {
		return errPoolTaskFinished
	}
	return nil
}

func retryValue[T any](ctx context.Context, operation func() (T, error)) (T, error) {
	var value T
	err := retry(ctx, func() error {
		var err error
		value, err = operation()
		return err
	})
	return value, err
}

func poolSlot(ctx context.Context, store *storage.Store, poolID, slotID string) (storage.WorkerPoolSlot, error) {
	slots, err := store.WorkerPoolSlots(ctx, poolID)
	if err != nil {
		return storage.WorkerPoolSlot{}, err
	}
	for _, slot := range slots {
		if slot.ID == slotID {
			return slot, nil
		}
	}
	return storage.WorkerPoolSlot{}, fmt.Errorf("worker pool slot %q disappeared", slotID)
}

func omitPoolSlot(config PoolConfig, pool storage.WorkerPool, slot storage.WorkerPoolSlot) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	reportSlot, err := config.Store.NextWorkerPoolReport(ctx, pool.ID, slot.ID)
	if err != nil {
		return
	}
	machineOS, hostname := poolMachineMetadata()
	report := storage.PresenceReport{Source: pool.ID + "/" + slot.ID, Sequence: reportSlot.ReportSequence, OS: machineOS, Hostname: hostname}
	if config.ClientRun != "" {
		report.ClientRun = &config.ClientRun
	}
	for ctx.Err() == nil {
		_, err = config.Client.ReportPresence(ctx, report)
		if err == nil || !gatewayclient.Retryable(err) {
			return
		}
		if pause(ctx, 100*time.Millisecond) != nil {
			return
		}
	}
}
