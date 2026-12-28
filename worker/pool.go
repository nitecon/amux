package worker

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/google/uuid"
	gatewayclient "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/worker/identity/agent"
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
	// PresenceChanged wakes local fleet chat allocation after the chat agent's report is accepted.
	PresenceChanged func()
	// ClientRun identifies this worker engine lifetime across transport retries.
	ClientRun               string
	resolvePresenceCheckout presenceCheckoutResolver
	taskCheckouts           taskCheckoutOps
	followUpDeadline        <-chan time.Time
}

var poolGuards sync.Map

// RunPool drives every saved slot using the same durable worker engine as
// Run. A slot is a unit of capacity: it runs one task agent at a time and
// starts a new session after every run, so no session serves two tasks. Slot
// state is the recovery record: active runs resume in place, while idle slots
// may adopt one server assignment at a time. The pool also advertises its
// persistent chat agent, which never takes a task.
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
	// The chat agent stays up while any slot runs and never keeps the pool alive.
	chatDone := make(chan struct{})
	go func() {
		defer close(chatDone)
		runPoolChat(ctx, config, *pool)
	}()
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
	<-chatDone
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
	entry := storage.PresenceAgent{ProjectIdent: pool.Project, Origin: current.Owner, Generation: &current.Owner.InstanceID, Hostname: hostname, Goal: pool.Goal, Busy: busy, AutoAssign: !busy, ExecutionIdle: !busy, LastActivityAt: last, ReviewContextClear: true}
	report := storage.PresenceReport{Source: pool.ID + "/" + slot.ID, Sequence: current.ReportSequence, OS: machineOS, Hostname: hostname, Agents: []storage.PresenceAgent{entry}}
	if config.ClientRun != "" {
		report.ClientRun = &config.ClientRun
	}
	return retry(ctx, func() error {
		return registerAndReportPresence(ctx, config.Client, pool.Project, pool.Directory, current.Owner, hostname, current.Ordinal, false, report, config.resolvePresenceCheckout)
	})
}

// runPoolChat keeps the pool's chat agent registered and present. The session
// is saved with the pool, so the same agent answers across restarts. A failed
// report is retried on the next heartbeat and never stops task work.
func runPoolChat(ctx context.Context, config PoolConfig, pool storage.WorkerPool) {
	machineOS, hostname := poolMachineMetadata()
	source := pool.ID + "/chat"
	send := func(rotate bool) error {
		chat, err := config.Store.NextWorkerPoolChatReport(ctx, pool.ID, rotate)
		if err != nil {
			return err
		}
		entry := storage.PresenceAgent{ProjectIdent: pool.Project, Origin: chat.Owner, Generation: &chat.Owner.InstanceID, Hostname: hostname, Goal: pool.Goal}
		report := storage.PresenceReport{Source: source, Sequence: chat.ReportSequence, OS: machineOS, Hostname: hostname, Agents: []storage.PresenceAgent{entry}}
		if config.ClientRun != "" {
			report.ClientRun = &config.ClientRun
		}
		return retry(ctx, func() error {
			return registerAndReportPresence(ctx, config.Client, pool.Project, pool.Directory, chat.Owner, hostname, 0, true, report, config.resolvePresenceCheckout)
		})
	}
	heartbeat := time.NewTicker(config.HeartbeatInterval)
	defer heartbeat.Stop()
	for {
		err := send(false)
		if gatewayErrorCode(err, "agent_session_retired") || gatewayErrorCode(err, "agent_instance_retired") {
			err = send(true)
		}
		if err != nil && ctx.Err() == nil {
			log.Warn().Str("project", pool.Project).Err(err).Msg("could not report the chat agent")
		} else if err == nil && config.PresenceChanged != nil {
			config.PresenceChanged()
		}
		select {
		case <-ctx.Done():
			omitCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			if chat, err := config.Store.NextWorkerPoolChatReport(omitCtx, pool.ID, false); err == nil {
				omitPoolSource(omitCtx, config, storage.PresenceReport{Source: source, Sequence: chat.ReportSequence, OS: machineOS, Hostname: hostname})
			}
			return
		case <-heartbeat.C:
		}
	}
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
			replacement.SessionID, replacement.InstanceID = uuid.NewString(), uuid.NewString()
			if err := config.Store.ClearMissingWorkerPoolRun(ctx, pool.ID, slot.ID, slot.RunID, replacement); err != nil {
				return err
			}
			log.Warn().Str("project", pool.Project).Str("slot", slot.ID).Str("run", slot.RunID).Msg("released worker slot with missing recovery run")
			slot.RunID, slot.Owner = "", replacement
		} else if err != nil {
			return err
		}
	}
	// An idle slot offers a session no task has used. One that already has a
	// saved run is left over from a resume that did not start, or from an
	// earlier version, and is replaced.
	offerNewSession := func() error {
		var err error
		if slot, err = poolSlot(ctx, config.Store, pool.ID, slot.ID); err != nil {
			return err
		}
		used, err := config.Store.WorkerSessionUsed(ctx, slot.Owner.SessionID)
		if err != nil || !used {
			return err
		}
		if err := config.Store.RotateInactiveWorkerSlot(ctx, pool.ID, slot.ID, slot.Owner); err != nil {
			return err
		}
		if slot, err = poolSlot(ctx, config.Store, pool.ID, slot.ID); err != nil {
			return err
		}
		return report(ctx, slot, false)
	}
	// adoptTask names the queued task an idle slot waits for as the parked
	// task agent it has taken over.
	adoptTask := ""
	var activeCancel context.CancelFunc
	var activeDone chan error
	activeTask := ""
	var followUpDone chan error
	var followUpCancel context.CancelFunc
	var followUpRetryAt time.Time
	var followUpDelay time.Duration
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
	if err := report(ctx, slot, slot.RunID != ""); err != nil && ctx.Err() == nil {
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
	startFollowUp := func(polled, answeredOnly bool) error {
		if !polled || retryNow().Before(followUpRetryAt) {
			return nil
		}
		id, err := pendingPoolFollowUp(ctx, config, pool, slot, answeredOnly)
		if err != nil {
			log.Warn().Str("project", pool.Project).Err(err).Msg("could not check task conversation follow-ups")
			return nil
		}
		if id == "" {
			return nil
		}
		saved, err := config.Store.WorkerRun(ctx, id)
		if err != nil {
			return err
		}
		task, err := config.Client.Task(ctx, pool.Project, saved.ConversationID)
		if err != nil {
			return err
		}
		// The run continues as the task agent that started it, so the slot takes
		// over that agent's session. Another slot may already have done so.
		host := func(owner agent.Origin) (bool, error) {
			err := config.Store.HostParkedWorkerRun(ctx, pool.ID, slot.ID, id, slot.Owner, owner)
			if errors.Is(err, storage.ErrWorkerPoolConflict) {
				return false, nil
			}
			if err != nil {
				return false, err
			}
			slot.Owner = owner
			return true, nil
		}
		if task.OwnerOrigin != nil && *task.OwnerOrigin == saved.Owner && storage.IsActiveTaskStatus(task.Status) {
			if task.WaitingOnUser {
				return nil
			}
			if hosted, err := host(saved.Owner); err != nil || !hosted {
				return err
			}
			if saved.NativeSessionID == "" {
				// Empty-thread recovery follows the normal adoption path, now
				// that the slot runs as the task's agent.
				adoptTask = task.ID
				scan = ready
				return nil
			}
			if err := config.Store.ResumeWaitingPoolRun(ctx, pool.ID, slot.ID, id, slot.Owner, saved.Owner); err != nil {
				return err
			}
			slot.RunID = id
			scan = ready
			return nil
		}
		if answeredOnly {
			return nil
		}
		if task.Status == "todo" && task.OwnerOrigin != nil && task.OwnerOrigin.SessionID == saved.Owner.SessionID {
			// The task was queued again for the agent that ran it, for example
			// after user review. Adopt it as that agent on the next pass.
			if hosted, err := host(*task.OwnerOrigin); err != nil || !hosted {
				return err
			}
			adoptTask = task.ID
			return report(ctx, slot, false)
		}
		if hosted, err := host(saved.Owner); err != nil || !hosted {
			return err
		}
		if err := report(ctx, slot, true); err != nil {
			return err
		}
		runCtx, stop := context.WithCancel(ctx)
		followUpCancel = stop
		followUpDone = make(chan error, 1)
		done := followUpDone
		go func() {
			done <- Run(runCtx, Config{Store: config.Store, Client: config.Client, RunID: id, Open: config.Open, Observe: config.Observe, Maintenance: config.Maintenance, followUp: true, followUpDeadline: config.followUpDeadline, takeover: takeover(true), taskCheckouts: config.taskCheckouts})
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
			if errors.Is(err, errPoolWaiting) {
				if err := config.Store.FinishWorkerPoolRun(ctx, pool.ID, slot.ID, slot.RunID, time.Now()); err != nil {
					return err
				}
				slot.RunID, activeTask = "", ""
				if err := report(ctx, slot, false); err != nil {
					return err
				}
				scan = ready
				continue
			}
			if taskErr := checkPoolTask(ctx, config, &slot, activeTask); !errors.Is(taskErr, errPoolTaskFinished) {
				if err != nil || taskErr != nil {
					return fmt.Errorf("task %s: %w", activeTask, errors.Join(err, taskErr))
				}
				return fmt.Errorf("saved worker run ended unexpectedly")
			}
		case err := <-followUpDone:
			followUpCancel()
			followUpDone = nil
			if ctx.Err() != nil {
				return nil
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
			// The follow-up ran on its task agent's session. Offer a new one.
			hosted, err := poolSlot(ctx, config.Store, pool.ID, slot.ID)
			if err != nil {
				return err
			}
			if err := config.Store.RotateInactiveWorkerSlot(ctx, pool.ID, slot.ID, hosted.Owner); err != nil {
				return err
			}
			if slot, err = poolSlot(ctx, config.Store, pool.ID, slot.ID); err != nil {
				return err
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
			if err = report(ctx, slot, slot.RunID != "" || followUpDone != nil); err != nil {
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
				activeCtx, stop := context.WithCancel(ctx)
				activeCancel = stop
				activeDone = make(chan error, 1)
				done := activeDone
				go func() {
					done <- Run(activeCtx, Config{Store: config.Store, Client: config.Client, RunID: run.ID, Open: config.Open, Observe: config.Observe, Maintenance: config.Maintenance, takeover: takeover(false), taskCheckouts: config.taskCheckouts})
				}()
				continue
			}
			select {
			case <-config.Drain:
				return nil
			default:
			}
			// An answered task keeps its saved run and takes the next idle turn
			// ahead of a new assignment. Active work is handled above.
			if adoptTask != "" {
				task, err := config.Client.Task(ctx, pool.Project, adoptTask)
				if err != nil {
					if gatewayclient.Retryable(err) {
						continue
					}
					return err
				}
				if task.Status != "todo" && task.Status != "in_progress" || task.OwnerOrigin == nil || *task.OwnerOrigin != slot.Owner {
					adoptTask = ""
				}
			}
			if adoptTask == "" {
				if err := offerNewSession(); err != nil {
					return err
				}
			}
			if err := startFollowUp(true, true); err != nil {
				return err
			}
			if slot.RunID != "" {
				continue
			}
			var pending storage.PendingWorkerTask
			if config.StreamAssignments {
				pending, err = config.Store.PendingWorkerTask(ctx, pool.Server, pool.Project, slot.Owner)
				if err != nil {
					return err
				}
				if pending.TaskID == "" {
					if err := startFollowUp(polled, false); err != nil {
						return err
					}
					continue
				}
			}
			reserved, err := config.taskCheckouts.reserveLargeCheckout(ctx, config.Client, pool.Project, pool.Directory, pending.TaskID, slot.Owner)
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
				if err := startFollowUp(polled, false); err != nil {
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
			slot.RunID, adoptTask = run.ID, ""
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
				done <- Run(activeCtx, Config{Store: config.Store, Client: config.Client, RunID: run.ID, Open: config.Open, Observe: config.Observe, Maintenance: config.Maintenance, checkoutReserved: reserved, takeover: takeover(false), taskCheckouts: config.taskCheckouts})
			}()
		}
	}
}

// Only resume conversations with a recovery journal on this host. The idle
// slot's own session is only used for discovery: any slot of the pool can host
// the task agent that owns a saved run, and Run takes over from the saved
// conversation instance.
func pendingPoolFollowUp(ctx context.Context, config PoolConfig, pool storage.WorkerPool, slot storage.WorkerPoolSlot, answeredOnly bool) (string, error) {
	ids, err := config.Client.PendingTaskConversations(ctx, pool.Project, slot.Owner)
	var response *gatewayclient.HTTPError
	if errors.As(err, &response) && response.Status == 404 {
		return "", nil // Gateway predates task conversation follow-ups.
	}
	if err != nil {
		return "", err
	}
	slots, err := config.Store.WorkerPoolSlots(ctx, pool.ID)
	if err != nil {
		return "", err
	}
	hosted := make(map[string]bool, len(slots))
	for _, other := range slots {
		hosted[other.Owner.SessionID] = true
	}
	for _, conversationID := range ids {
		id, err := config.Store.ConversationWorkerRunID(ctx, pool.Server, pool.Project, conversationID)
		if err != nil {
			return "", err
		}
		if id == "" {
			continue
		}
		run, err := config.Store.WorkerRun(ctx, id)
		if err != nil {
			return "", err
		}
		if hosted[run.Owner.SessionID] || run.Directory != pool.Directory || run.Owner.Provider != pool.Provider || run.Owner.OS != pool.OS {
			continue
		}
		if run.NativeSessionID == "" {
			// Empty-thread recovery follows the normal adoption path. Only a
			// saved native session can be attached as an answered waiting run.
			if answeredOnly {
				continue
			}
			recovered, err := missingThreadRestarted(ctx, config.Client, run)
			if err != nil {
				return "", err
			}
			if !recovered {
				continue
			}
		}
		if answeredOnly {
			task, err := config.Client.Task(ctx, pool.Project, run.ConversationID)
			if err != nil {
				return "", err
			}
			if task.OwnerOrigin == nil || *task.OwnerOrigin != run.Owner || !storage.IsActiveTaskStatus(task.Status) || task.WaitingOnUser {
				continue
			}
		}
		return id, nil
	}
	return "", nil
}

var errPoolTaskFinished = errors.New("worker pool task is no longer owned and active")
var errPoolWaiting = errors.New("idle worker is waiting for a task answer")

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
	if conv.Revoked || conv.Owner != run.Owner || (task.OwnerOrigin == nil && task.Handoff != nil && task.Handoff.Previous == run.Owner) {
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
	omitPoolSource(ctx, config, storage.PresenceReport{Source: pool.ID + "/" + slot.ID, Sequence: reportSlot.ReportSequence, OS: machineOS, Hostname: hostname})
}

// omitPoolSource reports a source with no agents, which marks them gone.
func omitPoolSource(ctx context.Context, config PoolConfig, report storage.PresenceReport) {
	if config.ClientRun != "" {
		report.ClientRun = &config.ClientRun
	}
	for ctx.Err() == nil {
		_, err := config.Client.ReportPresence(ctx, report)
		if err == nil || !gatewayclient.Retryable(err) {
			return
		}
		if pause(ctx, 100*time.Millisecond) != nil {
			return
		}
	}
}
