package worker

import (
	"context"
	"encoding/json"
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
	// ReduceTaskAgentLimit lowers this machine's task agent limit after a provider
	// refused a run for too many concurrent sessions. running counts the task
	// runs active on this machine without the refused one, and is at least one.
	ReduceTaskAgentLimit func(ctx context.Context, running int) error
	// ClientRun identifies this worker engine lifetime across transport retries.
	ClientRun               string
	resolvePresenceCheckout presenceCheckoutResolver
	taskCheckouts           taskCheckoutOps
	followUpDeadline        <-chan time.Time
}

var poolGuards sync.Map

// RunPool drives a pool's slots using the same durable worker engine as Run.
// A slot runs one task agent. The pool keeps one idle slot offering a new
// session beside its busy ones: when that slot takes work the pool adds
// another, and a slot that finishes is removed while another is idle. So the
// pool runs any number of task agents, limited by what the gateway assigns,
// and no session serves two tasks. Slot state is the recovery record: active
// runs resume in place. The pool also advertises its persistent chat agent,
// which never takes a task.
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
	saved, err := config.Store.WorkerPoolSlots(parent, config.PoolID)
	if err != nil {
		return err
	}
	// Busy slots resume their runs beside one idle slot. A second idle slot is
	// left over from a process that stopped before removing it. The gateway
	// may still hold its session for it, so it is reported gone first.
	var initial []storage.WorkerPoolSlot
	idle := false
	for _, slot := range saved {
		if slot.RunID == "" {
			if idle {
				omitPoolSlot(config, *pool, slot)
				if err := config.Store.RemoveWorkerPoolSlot(parent, pool.ID, slot.ID); err != nil {
					return err
				}
				continue
			}
			idle = true
		}
		initial = append(initial, slot)
	}
	if !idle {
		slot, err := config.Store.AddWorkerPoolSlot(parent, pool.ID)
		if err != nil {
			return err
		}
		initial = append(initial, *slot)
	}
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	var group sync.WaitGroup
	poolDone := make(chan struct{})
	var resultMu sync.Mutex
	var result error
	slots := &poolSlots{idle: 1, drain: config.Drain, busy: make(map[string]bool)}
	for _, slot := range initial {
		slots.busy[slot.ID] = slot.RunID != ""
	}
	// A slot error concerns the whole pool and stops it. A failed provider run
	// is retried by its own slot and never reaches here.
	start := func(slot storage.WorkerPoolSlot) {
		group.Add(1)
		go func() {
			defer group.Done()
			if err := runPoolSlot(ctx, config, *pool, slot, slots, retryNow); err != nil && (ctx.Err() == nil || !errors.Is(err, ctx.Err())) {
				err = fmt.Errorf("worker pool slot %s: %w", slot.ID, err)
				if slotRejected(err) {
					// The slot's saved session or run is no longer valid on the gateway.
					// Its siblings keep running and a parked run is hosted again on demand.
					omitPoolSlot(config, *pool, slot)
					if dropErr := config.Store.DropWorkerPoolSlot(ctx, pool.ID, slot.ID); dropErr == nil {
						kept, addErr := slots.drop(slot.ID, retryNow())
						if kept && addErr == nil {
							log.Warn().Err(err).Msg("dropped a worker pool slot the gateway rejected")
							return
						}
					}
				}
				log.Error().Err(err).Msg("worker pool slot stopped")
				resultMu.Lock()
				result = errors.Join(result, err)
				resultMu.Unlock()
				cancel()
			}
		}()
	}
	slots.add = func() error {
		slot, err := config.Store.AddWorkerPoolSlot(ctx, pool.ID)
		if err != nil {
			return err
		}
		start(*slot)
		return nil
	}
	// The chat agent stays up while any slot runs and never keeps the pool alive.
	chatDone := make(chan struct{})
	go func() {
		defer close(chatDone)
		runPoolChat(ctx, config, *pool)
	}()
	for _, slot := range initial {
		start(slot)
	}
	go func() { group.Wait(); close(poolDone) }()
	select {
	case <-parent.Done():
	case <-poolDone:
	}
	cancel()
	group.Wait()
	<-chatDone
	return result
}

// poolSlots keeps one idle slot beside the pool's busy ones, so the pool runs
// any number of task agents and always offers a new session.
type poolSlots struct {
	mu   sync.Mutex
	idle int
	// busy holds the slots that took work.
	busy map[string]bool
	// dropped holds when the gateway last rejected slots of this pool.
	dropped []time.Time
	// finished counts the slots that ended their work.
	finished int
	drain    <-chan struct{}
	add      func() error
	// Follow-up discovery moves from slot to slot, so its retry delay is the pool's.
	followUpRetryAt time.Time
	followUpDelay   time.Duration
}

// followUpEnded delays the next follow-up after a failed one.
func (s *poolSlots) followUpEnded(failed bool, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !failed {
		s.followUpDelay, s.followUpRetryAt = 0, time.Time{}
		return
	}
	s.followUpDelay = min(max(2*s.followUpDelay, time.Second), 30*time.Second)
	s.followUpRetryAt = now.Add(s.followUpDelay)
}

func (s *poolSlots) followUpWaits(now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return now.Before(s.followUpRetryAt)
}

func (s *poolSlots) finishedSlots() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.finished
}

// taken records that an idle slot took work and starts its replacement. A
// draining pool takes no new work and gets none.
func (s *poolSlots) taken(slot string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.busy[slot] = true
	s.idle--
	if s.idle > 0 {
		return nil
	}
	select {
	case <-s.drain:
		return nil
	default:
	}
	if err := s.add(); err != nil {
		return err
	}
	s.idle++
	return nil
}

// released reports whether a slot that finished its work is surplus because
// the pool already has an idle slot. Otherwise the slot becomes the idle one.
func (s *poolSlots) released(slot string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.busy, slot)
	s.finished++
	if s.idle > 0 {
		return true
	}
	s.idle++
	return false
}

// drop forgets a slot the gateway rejected and keeps one idle slot in the pool.
// It reports false when the gateway rejected three slots within a minute, which
// concerns the whole pool.
func (s *poolSlots) drop(slot string, now time.Time) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	recent := s.dropped[:0]
	for _, at := range s.dropped {
		if now.Sub(at) < time.Minute {
			recent = append(recent, at)
		}
	}
	s.dropped = append(recent, now)
	if len(s.dropped) >= 3 {
		return false, nil
	}
	if s.busy[slot] {
		delete(s.busy, slot)
	} else {
		s.idle--
	}
	if s.idle > 0 {
		return true, nil
	}
	select {
	case <-s.drain:
		return true, nil
	default:
	}
	if err := s.add(); err != nil {
		return true, err
	}
	s.idle++
	return true, nil
}

// slotRejected reports a gateway answer that refuses this slot's own request,
// such as a session the gateway no longer accepts. Retrying it cannot succeed.
func slotRejected(err error) bool {
	var response *gatewayclient.HTTPError
	if !errors.As(err, &response) {
		return false
	}
	switch response.Status {
	case 400, 404, 409, 410, 422:
		return true
	}
	return false
}

// taskAgentOrdinal is the slot ordinal every task agent registers with. The
// gateway only records it, and zero is the chat agent.
const taskAgentOrdinal = 1

// reduceTaskAgentLimit lowers this machine's limit to the task runs that are
// active, after a provider refused the run on slot for too many sessions.
func reduceTaskAgentLimit(ctx context.Context, config PoolConfig, pool storage.WorkerPool, slot storage.WorkerPoolSlot) {
	if config.ReduceTaskAgentLimit == nil {
		return
	}
	running, err := config.Store.ActiveWorkerPoolRuns(ctx, pool.Server, slot.ID)
	if err == nil {
		err = config.ReduceTaskAgentLimit(ctx, max(running, 1))
	}
	if err != nil {
		log.Warn().Str("project", pool.Project).Err(err).Msg("could not lower the task agent limit")
	}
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
		return registerAndReportPresence(ctx, config.Client, pool.Project, pool.Directory, current.Owner, hostname, taskAgentOrdinal, false, report, config.resolvePresenceCheckout)
	})
}

// runPoolChat keeps the pool's chat agent registered and present. The session
// is saved with the pool, so the same agent answers across restarts. A failed
// report is retried on the next heartbeat and never stops task work.
func runPoolChat(ctx context.Context, config PoolConfig, pool storage.WorkerPool) {
	machineOS, hostname := poolMachineMetadata()
	chatID, err := config.Store.WorkerPoolChatID(ctx, pool.ID)
	if err != nil {
		log.Warn().Err(err).Msg("could not find shared chat session")
		return
	}
	heartbeat := time.NewTicker(config.HeartbeatInterval)
	defer heartbeat.Stop()
	for {
		lock, err := config.Store.LockWorkerPoolChat(chatID)
		if err != nil {
			log.Warn().Err(err).Msg("could not lock shared chat session")
		}
		if lock != nil {
			defer lock.Close()
			break
		}
		select {
		case <-ctx.Done():
			return
		case <-heartbeat.C:
		}
	}
	source := chatID + "/chat"
	send := func(rotate bool) error {
		chat, err := config.Store.NextWorkerPoolChatReport(ctx, chatID, rotate)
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
			if chat, err := config.Store.NextWorkerPoolChatReport(omitCtx, chatID, false); err == nil {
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

func runPoolSlot(ctx context.Context, config PoolConfig, pool storage.WorkerPool, initial storage.WorkerPoolSlot, slots *poolSlots, retryNow func() time.Time) error {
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
	busy := slot.RunID != ""
	// A failed run is retried on its own slot, so its siblings keep running.
	var runStarted, runRetryAt time.Time
	var runDelay time.Duration
	// takeWork marks the slot busy; the pool starts another idle slot.
	takeWork := func() error {
		if busy {
			return nil
		}
		busy = true
		return slots.taken(slot.ID)
	}
	// goIdle ends the slot's work. It reports true after removing the slot,
	// which it does while the pool has another idle one.
	goIdle := func() (bool, error) {
		runDelay, runRetryAt = 0, time.Time{}
		if !busy {
			return false, nil
		}
		busy = false
		if !slots.released(slot.ID) {
			return false, nil
		}
		omitPoolSlot(config, pool, slot)
		return true, config.Store.RemoveWorkerPoolSlot(ctx, pool.ID, slot.ID)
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
			if removed, err := goIdle(); removed || err != nil {
				return err
			}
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
	// idleOwner is the unused session the slot offered before it hosted a task
	// agent. The slot offers it again afterwards, so a follow-up does not
	// register another agent.
	var idleOwner agent.Origin
	var followUpCancel context.CancelFunc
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
		if !polled || slots.followUpWaits(retryNow()) {
			return nil
		}
		finished := slots.finishedSlots()
		id, err := pendingPoolFollowUp(ctx, config, pool, slot, answeredOnly)
		if err != nil {
			log.Warn().Str("project", pool.Project).Err(err).Msg("could not check task conversation follow-ups")
			return nil
		}
		// A slot that finished during discovery may have just run this follow-up
		// and left the pool. Look again on the next pass.
		if id == "" || slots.finishedSlots() != finished {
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
			idleOwner = slot.Owner
			slot.Owner = owner
			return true, takeWork()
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
		// An earlier follow-up may have registered a newer execution of this task
		// agent. The run below prepares its own, so the saved one being retired
		// is no reason to give up the slot.
		if err := report(ctx, slot, true); err != nil && !gatewayErrorCode(err, "agent_instance_retired") {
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
				if removed, err := goIdle(); removed || err != nil {
					return err
				}
				if err := report(ctx, slot, false); err != nil {
					return err
				}
				scan = ready
				continue
			}
			if err != nil && providerConcurrencyLimit(err.Error()) {
				// The account runs too many sessions. Lower this machine's limit
				// and return the task to the queue; the released run then
				// finishes below like any other.
				reduceTaskAgentLimit(ctx, config, pool, slot)
				releaseErr := retry(ctx, func() error {
					run, err := config.Store.WorkerRun(ctx, slot.RunID)
					if err != nil {
						return err
					}
					_, err = config.Client.ReleaseTask(ctx, pool.Project, activeTask, &run.Owner, pool.Goal, json.RawMessage("null"))
					return err
				})
				if releaseErr != nil {
					log.Warn().Str("project", pool.Project).Str("task", activeTask).Err(releaseErr).Msg("could not return the task to the queue")
				}
			}
			if taskErr := checkPoolTask(ctx, config, &slot, activeTask); !errors.Is(taskErr, errPoolTaskFinished) {
				if taskErr != nil {
					return fmt.Errorf("task %s: %w", activeTask, errors.Join(err, taskErr))
				}
				// The task still belongs to this run. Start the run again after a
				// growing delay, which a run that lasted a minute resets.
				if retryNow().Sub(runStarted) >= time.Minute {
					runDelay = 0
				}
				runDelay = min(max(2*runDelay, time.Second), 15*time.Minute)
				runRetryAt = retryNow().Add(runDelay)
				log.Error().Str("project", pool.Project).Str("task", activeTask).Dur("retry_in", runDelay).Err(err).Msg("task agent run stopped")
				continue
			}
		case err := <-followUpDone:
			followUpCancel()
			followUpDone = nil
			if ctx.Err() != nil {
				return nil
			}
			if err != nil {
				log.Warn().Str("project", pool.Project).Str("session", slot.Owner.SessionID).Err(err).Msg("task conversation follow-up stopped")
				if providerConcurrencyLimit(err.Error()) {
					reduceTaskAgentLimit(ctx, config, pool, slot)
				}
			}
			slots.followUpEnded(err != nil, retryNow())
			if removed, err := goIdle(); removed || err != nil {
				return err
			}
			// The follow-up ran on its task agent's session. Offer a new one.
			hosted, err := poolSlot(ctx, config.Store, pool.ID, slot.ID)
			if err != nil {
				return err
			}
			used := true
			if idleOwner.SessionID != "" && idleOwner.SessionID != hosted.Owner.SessionID {
				if used, err = config.Store.WorkerSessionUsed(ctx, idleOwner.SessionID); err != nil {
					return err
				}
			}
			if used {
				err = config.Store.RotateInactiveWorkerSlot(ctx, pool.ID, slot.ID, hosted.Owner)
			} else {
				// A new execution of the same session keeps its registered agent.
				idleOwner.InstanceID = uuid.NewString()
				err = config.Store.SetInactiveWorkerSlotOwner(ctx, pool.ID, slot.ID, hosted.Owner, idleOwner)
			}
			idleOwner = agent.Origin{}
			if err != nil {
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
				// A running task or follow-up registers its own execution, which
				// retires the one the slot was saved with.
				if (slot.RunID != "" || followUpDone != nil) && gatewayErrorCode(err, "agent_instance_retired") {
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
						if removed, err := goIdle(); removed || err != nil {
							return err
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
						if removed, err := goIdle(); removed || err != nil {
							return err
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
				if retryNow().Before(runRetryAt) {
					continue
				}
				runStarted = retryNow()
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
				if removed, err := goIdle(); removed || err != nil {
					return err
				}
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
			if err = errors.Join(takeWork(), report(ctx, slot, true)); err != nil {
				if reserved != nil {
					_ = reserved.Close()
				}
				return err
			}
			activeTask = assignment.Task.ID
			runStarted = retryNow()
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
