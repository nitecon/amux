// Package worker runs the same durable native-agent engine for headless and
// desktop hosts. It owns provider lifetime; a disconnected UI is not its owner.
package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/nitecon/amux/conversation"
	gatewayclient "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/identity/agent"
	"github.com/nitecon/amux/memory"
	"github.com/nitecon/amux/providers"
	"github.com/nitecon/amux/providers/claude"
	"github.com/nitecon/amux/providers/codex"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/tools"
)

// Open transfers ownership only on success. On error it must clean up any
// partial provider resources; Run will not call methods on the failed result.
type Open func(context.Context, storage.WorkerRun, conversation.Sink) (providers.Session, error)

var errFollowUpNoProgress = errors.New("task conversation follow-up expired before a prompt started")

// EventObserver receives journal events after the gateway acknowledges them.
type EventObserver func(storage.WorkerRun, string, conversation.Event)

// Maintenance runs after provider shutdown so a finished agent cannot race
// checkout cleanup. It is also invoked by host startup reconciliation.
type Maintenance func(context.Context, storage.WorkerRun) error

type Config struct {
	Observe           EventObserver
	Maintenance       Maintenance
	Store             *storage.Store
	Client            *gatewayclient.Client
	RunID             string
	Open              Open
	followUp          bool
	takeover          func(context.Context, *storage.WorkerRun, agent.Origin) (*storage.WorkerRun, error)
	checkoutReserved  *os.File
	AdvertisePresence bool
}

// OpenNative selects the provider persisted with the worker run. Keeping this
// decision on the saved origin makes restart independent of CLI defaults.
func OpenNative(ctx context.Context, r storage.WorkerRun, sink conversation.Sink) (providers.Session, error) {
	provider, ok := providers.Lookup(r.Owner.Provider)
	if !ok {
		return nil, fmt.Errorf("provider %q is not implemented", r.Owner.Provider)
	}
	return provider.Start(ctx, providers.StartOptions{
		Command: r.Command, Directory: r.Directory, ResumeID: r.NativeSessionID,
	}, sink)
}

// Flush publishes the local ordered outbox using the persisted origin. Call
// before instance takeover so previously recorded output cannot become stale.
func Flush(ctx context.Context, store *storage.Store, client *gatewayclient.Client, runID string) error {
	return flush(ctx, store, client, runID, nil)
}

func flush(ctx context.Context, store *storage.Store, client *gatewayclient.Client, runID string, observe EventObserver) error {
	for {
		r, err := store.WorkerRun(ctx, runID)
		if err != nil {
			return err
		}
		if r.Server != client.Endpoint() {
			return fmt.Errorf("worker journal belongs to another gateway")
		}
		entries, err := store.WorkerOutbox(ctx, runID, 100)
		if err != nil {
			return err
		}
		if len(entries) == 0 {
			return nil
		}
		for _, entry := range entries {
			publication, err := lifecyclePublisher(ctx, client, *r, entry)
			if err != nil {
				return err
			}
			sequence, err := client.Publish(ctx, publication, entry)
			if err != nil {
				return err
			}
			if err = store.AckWorkerOutbox(ctx, runID, entry.Sequence, sequence); err != nil {
				return err
			}
			if observe != nil && entry.Kind == "event" {
				var event conversation.Event
				if err := json.Unmarshal(entry.Payload, &event); err == nil {
					observe(publication, entry.ID, event)
				}
			}
		}
	}
}
func pause(ctx context.Context, delay time.Duration) error {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
func retry(ctx context.Context, operation func() error) error {
	delay := 100 * time.Millisecond
	for {
		err := operation()
		if err == nil || !gatewayclient.Retryable(err) {
			return err
		}
		if err = pause(ctx, delay); err != nil {
			return err
		}
		if delay < 5*time.Second {
			delay *= 2
			if delay > 5*time.Second {
				delay = 5 * time.Second
			}
		}
	}
}
func Run(parent context.Context, config Config) (runErr error) {
	if config.checkoutReserved != nil {
		defer config.checkoutReserved.Close()
	}
	if config.Store == nil || config.Client == nil || config.RunID == "" {
		return fmt.Errorf("worker requires local journal, gateway and run ID")
	}
	release, err := config.Store.AcquireWorkerRun(config.RunID)
	if err != nil {
		return err
	}
	defer release()
	if config.Open == nil {
		config.Open = OpenNative
	}
	// A staged handoff can outlive this process. Recover it before rotating the
	// worker instance or opening a provider, so the exact old origin can drain
	// its journal and replay the same operation if the gateway response was lost.
	saved, err := config.Store.WorkerRun(parent, config.RunID)
	if err != nil {
		return err
	}
	if handoff, readErr := config.Store.WorkerHandoff(parent, config.RunID); readErr != nil {
		return readErr
	} else if handoff != nil {
		done, finishErr := finishStagedHandoff(parent, config, saved, handoff, true)
		if finishErr != nil {
			return finishErr
		}
		if done {
			return nil
		}
	}
	// A staged restart must settle before a lifecycle event can use its binding.
	// Ordinary pending events retain the normal startup/outage journaling path.
	entries, err := config.Store.WorkerOutbox(parent, config.RunID, 1)
	if err != nil {
		return err
	}
	recoveredRestart := false
	if len(entries) > 0 && entries[0].Kind == "restart_missing" {
		if err := retry(parent, func() error { return flush(parent, config.Store, config.Client, config.RunID, config.Observe) }); err != nil {
			return err
		}
		afterFlush, err := config.Store.WorkerRun(parent, config.RunID)
		if err != nil {
			return err
		}
		recoveredRestart = saved.NativeSessionID != "" && afterFlush.NativeSessionID == ""
	}
	phase := "connect"
	backgroundFailure := false
	handedOff := false
	defer func() {
		if handedOff {
			return
		}
		finishCtx, cancel := context.WithTimeout(context.WithoutCancel(parent), 5*time.Second)
		defer cancel()
		// Handoff owns its own final publication barrier. Do not append behind
		// it or report a successfully transferred task as a worker failure.
		handoff, err := config.Store.WorkerHandoff(finishCtx, config.RunID)
		if err != nil {
			runErr = errors.Join(runErr, err)
			return
		}
		if handoff != nil {
			return
		}
		status := "worker_stopped"
		if runErr != nil && (parent.Err() == nil || backgroundFailure || (!errors.Is(runErr, context.Canceled) && !errors.Is(runErr, context.DeadlineExceeded))) {
			status = "worker_failed"
		}
		if err := recordLifecycle(finishCtx, config, phase, status, runErr); err != nil {
			runErr = errors.Join(runErr, err)
			return
		}
		runErr = errors.Join(runErr, flushWithLifecycle(finishCtx, config))
	}()
	if err := recordLifecycle(parent, config, phase, "worker_starting", nil); err != nil {
		return err
	}
	if err := flushWithLifecycle(parent, config); err != nil {
		return err
	}
	phase = "prepare"
	planned, err := config.Store.PrepareWorkerInstance(parent, config.RunID)
	if err != nil {
		return err
	}
	if config.followUp && planned.NativeSessionID == "" && !recoveredRestart {
		allowed, err := missingThreadRestarted(parent, config.Client, planned)
		if err != nil {
			return err
		}
		if !allowed {
			return fmt.Errorf("follow-up requires the saved native session")
		}
		recoveredRestart = true
	}
	owner := planned.Owner
	owner.InstanceID = planned.PendingInstanceID
	takeover := config.takeover
	if takeover == nil {
		takeover = func(ctx context.Context, planned *storage.WorkerRun, owner agent.Origin) (*storage.WorkerRun, error) {
			return resumeWorker(ctx, config, planned, owner)
		}
	}
	phase = "claim"
	r, err := takeover(parent, planned, owner)
	if err != nil {
		return err
	}
	var checkoutLease *os.File
	defer func() {
		if checkoutLease != nil {
			_ = checkoutLease.Close()
		}
	}()
	if config.Observe != nil {
		defer config.Observe(*r, "", conversation.Event{Kind: "closed"})
	}
	if config.Maintenance != nil {
		maintenanceCtx, cancel := context.WithTimeout(context.WithoutCancel(parent), 15*time.Second)
		_ = config.Maintenance(maintenanceCtx, *r)
		cancel()
	}
	clientRun := ""
	if config.AdvertisePresence {
		clientRun = uuid.NewString()
	}
	ctx, cancelRun := context.WithCancelCause(parent)
	defer func() {
		// Foreground I/O may report cancellation after a background failure
		// cancels the run, before the main loop can consume that failure.
		cause := context.Cause(ctx)
		backgroundFailure = cause != nil && !errors.Is(cause, context.Canceled) && !errors.Is(cause, context.DeadlineExceeded) && !errors.Is(cause, errPoolTaskFinished)
		if errors.Is(runErr, context.Canceled) && cause != nil && !errors.Is(cause, context.Canceled) && !errors.Is(cause, errPoolTaskFinished) {
			runErr = errors.Join(runErr, cause)
		}
	}()
	stop := func() { cancelRun(nil) }
	var group sync.WaitGroup
	var session providers.Session
	defer func() {
		stop()
		if session != nil {
			session.Close()
		}
		group.Wait()
		if config.Maintenance != nil {
			maintenanceCtx, cancel := context.WithTimeout(context.WithoutCancel(parent), 15*time.Second)
			_ = config.Maintenance(maintenanceCtx, *r)
			cancel()
		}
		if config.AdvertisePresence {
			omitRunPresence(config.Client, config.Store, r.ID, clientRun)
		}
	}()
	if config.AdvertisePresence {
		phase = "presence"
		current, report, hostname, reportErr := nextRunPresence(parent, config.Store, r.ID, clientRun, false)
		if reportErr != nil {
			return reportErr
		}
		if reportErr = retry(parent, func() error { return sendRunPresence(parent, config.Client, current, report, hostname) }); reportErr != nil {
			return reportErr
		}
	}
	failures := make(chan error, 3)
	launch := func(fn func() error) {
		group.Add(1)
		go func() {
			defer group.Done()
			if err := fn(); err != nil && ctx.Err() == nil {
				select {
				case failures <- err:
				case <-ctx.Done():
				}
				cancelRun(err)
			}
		}()
	}
	var stopFlusher context.CancelFunc
	var flusherDone <-chan struct{}
	startFlusher := func() {
		flusherCtx, cancel := context.WithCancel(ctx)
		stopFlusher = cancel
		done := make(chan struct{})
		flusherDone = done
		launch(func() error {
			defer close(done)
			for {
				changed := config.Store.ConversationChanges()
				if err := flushWithLifecycle(flusherCtx, config); err != nil {
					if flusherCtx.Err() != nil {
						return nil
					}
					return err
				}
				select {
				case <-flusherCtx.Done():
					return nil
				case <-changed:
				}
			}
		})
	}
	startFlusher()
	defer func() { stopFlusher() }()
	phase = "checkout"
	if err := recordLifecycle(ctx, config, phase, "worker_starting", nil); err != nil {
		return err
	}
	checkoutLease, err = taskCheckoutRecovered(ctx, config.Client, r, config.checkoutReserved, config.followUp, recoveredRestart)
	if err != nil {
		if parent.Err() != nil {
			return nil
		}
		return err
	}
	type preload struct {
		instructions string
		watermark    int64
	}
	promptState := &tools.PromptState{}
	phase = "preload"
	if err := recordLifecycle(ctx, config, phase, "worker_starting", nil); err != nil {
		return err
	}
	history, err := retryValue(ctx, func() (preload, error) {
		instructions, watermark, err := preloadConversation(ctx, config.Client, r, promptState)
		return preload{instructions, watermark}, err
	})
	if err != nil {
		return err
	}
	if config.AdvertisePresence && !config.followUp {
		taskRun := *r
		launch(func() error {
			conv, err := retryValue(ctx, func() (*storage.Conversation, error) {
				return config.Client.Conversation(ctx, taskRun.Project, taskRun.ConversationID)
			})
			if err != nil {
				return err
			}
			taskID := conv.TaskID
			if taskID == "" {
				return nil
			}
			ticker := time.NewTicker(time.Second)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return nil
				case <-ticker.C:
				}
				err := checkRunTask(ctx, config.Store, config.Client, taskRun.ID, taskID)
				if errors.Is(err, errPoolTaskFinished) {
					cancelRun(errPoolTaskFinished)
					return nil
				}
				if err != nil {
					return err
				}
			}
		})
	}
	var mu sync.Mutex
	var replayingPrompt bool
	// pending holds the permission requests awaiting a decision, by provider
	// request ID. A request leaves it only when the provider accepted a decision
	// or the provider or the turn ended it, so a decision the provider refuses
	// leaves the request open to the conversation and to the task question.
	type permissionRequest struct {
		eventID  string             // The published event a conversation decision must name.
		event    conversation.Event // The request, to publish it again after a refused decision.
		deciding bool               // The provider is being asked to accept a decision.
	}
	pending := map[string]*permissionRequest{}
	// claimPermission takes the turn to decide a request. A conversation
	// decision names the event it answers; the task question passes "".
	claimPermission := func(request, eventID string) bool {
		mu.Lock()
		defer mu.Unlock()
		p := pending[request]
		if session == nil || p == nil || p.deciding || (eventID != "" && p.eventID != eventID) {
			return false
		}
		p.deciding = true
		return true
	}
	// settlePermission gives the turn back and returns the request when it
	// still waits for a decision.
	settlePermission := func(request string, accepted bool) (conversation.Event, bool) {
		mu.Lock()
		defer mu.Unlock()
		p := pending[request]
		if p == nil {
			return conversation.Event{}, false
		}
		p.deciding = false
		if accepted {
			delete(pending, request)
		}
		return p.event, !accepted
	}
	var sink conversation.Sink
	// A request nobody decides in the conversation becomes a task question, and
	// the answer resolves it like a decision made in the conversation.
	answerFromTask := func(event conversation.Event) {
		answered := answerApproval(ctx, config.Client, *r, event, approvalRequest{
			pending: func() bool {
				mu.Lock()
				defer mu.Unlock()
				return pending[event.RequestID] != nil
			},
			claim: func() bool { return claimPermission(event.RequestID, "") },
			resolve: func(option string) error {
				mu.Lock()
				provider := session
				mu.Unlock()
				err := provider.ResolvePermission(ctx, event.RequestID, option)
				settlePermission(event.RequestID, err == nil)
				return err
			},
		})
		if answered {
			_ = sink(ctx, conversation.Event{Kind: "permission_resolved", SessionID: event.SessionID, RequestID: event.RequestID, Status: "resolved"})
		}
	}
	sink = func(_ context.Context, event conversation.Event) error {
		// Local commits remain available during network loss and bounded shutdown.
		saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		mu.Lock()
		defer mu.Unlock()
		// The worker already recorded the actual user request. Provider
		// echoes of the context bootstrap would duplicate the transcript.
		if replayingPrompt && (event.Kind == "user_delta" || event.Kind == "user_snapshot") {
			return nil
		}
		id, err := config.Store.QueueWorkerEvent(saveCtx, r.ID, event)
		if err != nil {
			return err
		}
		switch event.Kind {
		case "permission":
			// A request published again keeps its task question.
			if p := pending[event.RequestID]; p != nil {
				p.eventID, p.event = id, event
			} else {
				pending[event.RequestID] = &permissionRequest{eventID: id, event: event}
				go answerFromTask(event)
			}
		case "permission_resolved":
			delete(pending, event.RequestID)
		case "turn_completed":
			clear(pending)
		}
		return nil
	}
	phase = "provider_start"
	if err := recordLifecycle(ctx, config, phase, "worker_starting", nil); err != nil {
		return err
	}
	opened, err := config.Open(ctx, *r, sink)
	missingNative := (r.Owner.Provider == "codex" && errors.Is(err, codex.ErrMissingThread)) ||
		(r.Owner.Provider == "claude" && errors.Is(err, claude.ErrMissingSession))
	if err != nil && missingNative && r.NativeSessionID != "" && !r.Standalone {
		stopFlusher()
		<-flusherDone
		// Publish the failure and every earlier event before rotating the binding.
		if saveErr := recordLifecycle(ctx, config, phase, "worker_failed", err); saveErr != nil {
			return errors.Join(err, saveErr)
		}
		if saveErr := flushWithLifecycle(ctx, config); saveErr != nil {
			return errors.Join(err, saveErr)
		}
		if saveErr := config.Store.StageMissingWorkerThreadRestart(ctx, *r); saveErr != nil {
			return errors.Join(err, saveErr)
		}
		if saveErr := retry(ctx, func() error { return flush(ctx, config.Store, config.Client, config.RunID, config.Observe) }); saveErr != nil {
			return errors.Join(err, saveErr)
		}
		loaded, loadErr := config.Store.WorkerRun(ctx, config.RunID)
		if loadErr != nil {
			return loadErr
		}
		if loaded.Owner != r.Owner || loaded.ThreadGeneration != r.ThreadGeneration || loaded.NativeSessionID != "" {
			return storage.ErrConversationConflict
		}
		r.NativeSessionID = ""
		promptState = &tools.PromptState{}
		history, err = retryValue(ctx, func() (preload, error) {
			instructions, watermark, err := preloadConversation(ctx, config.Client, r, promptState)
			return preload{instructions, watermark}, err
		})
		if err != nil {
			return err
		}
		opened, err = config.Open(ctx, *r, sink)
		if err == nil {
			startFlusher()
		}
	}
	if err != nil {
		return err
	}
	mu.Lock()
	session = opened
	mu.Unlock()
	if err := recordLifecycle(ctx, config, phase, "worker_connected", nil); err != nil {
		return err
	}
	phase = "running"
	launch(func() error {
		disconnected := false
		return retry(ctx, func() error {
			current, err := config.Store.WorkerRun(ctx, r.ID)
			if err != nil {
				return err
			}
			current.EventCursor = max(current.EventCursor, history.watermark)
			err = config.Client.WatchWithReady(ctx, *current, func(c storage.ConversationCommand) error {
				return config.Store.ObserveWorkerCommand(ctx, r.ID, c)
			}, func() error {
				disconnected = false
				return recordLifecycle(ctx, config, "gateway_stream", "worker_connected", nil)
			})
			if err != nil && ctx.Err() == nil && gatewayclient.Retryable(err) && !disconnected {
				disconnected = true
				if saveErr := recordLifecycle(ctx, config, "gateway_stream", "worker_disconnected", err); saveErr != nil {
					return saveErr
				}
			}
			return err
		})
	})
	if config.AdvertisePresence {
		launch(func() error {
			ticker := time.NewTicker(15 * time.Second)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return nil
				case <-ticker.C:
				}
				current, report, hostname, err := nextRunPresence(ctx, config.Store, r.ID, clientRun, false)
				if err != nil {
					return err
				}
				err = retry(ctx, func() error { return sendRunPresence(ctx, config.Client, current, report, hostname) })
				if err != nil {
					if ctx.Err() != nil {
						return nil
					}
					// A permanent binding/validation error stops further admission
					// while leaving the selected provider and its journal running.
					omitRunPresence(config.Client, config.Store, r.ID, clientRun)
					return nil
				}
			}
		})
	}
	type turnResult struct {
		id  string
		err error
	}
	var followUpDeadline <-chan time.Time
	if config.followUp {
		timer := time.NewTimer(30 * time.Second)
		defer timer.Stop()
		followUpDeadline = timer.C
	}
	turns := make(chan turnResult, 1)
	activeID := ""
	var cancelTurn context.CancelFunc
	handoffPoll := time.NewTicker(250 * time.Millisecond)
	defer handoffPoll.Stop()
	defer func() {
		if cancelTurn != nil {
			cancelTurn()
		}
	}()
	for {
		changed := config.Store.ConversationChanges()
		commands, err := config.Store.WorkerCommands(ctx, r.ID)
		if err != nil {
			if ctx.Err() != nil {
				break
			}
			return err
		}
		var retryDelay <-chan time.Time
		promptClaimUnsettled := false
		for _, entry := range commands {
			c := entry.Record
			if c.TargetInstanceID != r.Owner.InstanceID || (c.State != "queued" && c.State != "claimed") {
				if entry.State == "claiming" {
					if err := config.Store.ReleaseWorkerPromptClaim(ctx, r.ID, c.ID); err != nil {
						return err
					}
				}
				continue
			}
			prompt := c.Command.Kind == "prompt"
			if prompt && (activeID != "" || promptClaimUnsettled) {
				continue
			}
			if prompt && entry.State != "claiming" {
				if err = config.Store.ReserveWorkerPromptClaim(ctx, r.ID, c.ID); err != nil {
					if errors.Is(err, storage.ErrWorkerHandoffFrozen) || errors.Is(err, storage.ErrConversationConflict) {
						continue
					}
					return err
				}
			}
			claimed, err := config.Client.Claim(ctx, *r, c.ID)
			if err != nil {
				var response *gatewayclient.HTTPError
				conflict := errors.As(err, &response) && response.Status == 409
				if prompt && conflict {
					if err := config.Store.ReleaseWorkerPromptClaim(ctx, r.ID, c.ID); err != nil {
						return err
					}
				}
				retryable := gatewayclient.Retryable(err)
				if conflict || retryable {
					// An unavailable response might follow a committed claim.
					// Keep the reservation and retry it before later prompts.
					promptClaimUnsettled = prompt && retryable
					if retryDelay == nil {
						retryDelay = time.After(time.Second)
					}
					continue
				}
				if ctx.Err() != nil {
					break
				}
				return err
			}
			if prompt && (claimed.ID != c.ID || claimed.ConversationID != r.ConversationID ||
				claimed.TargetInstanceID != r.Owner.InstanceID || claimed.State != "claimed") {
				return fmt.Errorf("gateway did not confirm the reserved prompt claim")
			}
			if claimed.State != "claimed" {
				continue
			} // Expired controls are rejected atomically by the server.
			if err = config.Store.StartWorkerCommand(ctx, r.ID, c.ID); err != nil {
				if errors.Is(err, storage.ErrWorkerHandoffFrozen) {
					// A control can race the final drain after its claim.
					continue
				}
				return err
			}
			if prompt {
				turnCtx, cancel := context.WithCancel(ctx)
				followUpDeadline = nil
				activeID = c.ID
				cancelTurn = cancel
				group.Add(1)
				firstTurnContext := history.instructions
				history.instructions = ""
				go func(id, text, prior string) {
					defer group.Done()
					// Record input before invoking the provider; do not rely on a provider
					// echoing user text in its update stream.
					current, err := config.Store.WorkerRun(turnCtx, r.ID)
					var promptContext tools.PromptContext
					if err == nil {
						binding := promptBinding(current)
						binding.Directory = r.Directory
						promptContext = tools.BuildPromptContext(turnCtx, config.Client, binding, text, promptState)
						err = sink(turnCtx, conversation.Event{Kind: "user_message", SessionID: current.NativeSessionID, MessageID: id, Text: text, Data: promptContext.Receipt})
						if err == nil {
							promptState.Accept(promptContext.Receipt)
						}
					}
					if err == nil {
						mu.Lock()
						replayingPrompt = prior != ""
						mu.Unlock()
						prompt := text
						if promptContext.Text != "" {
							prompt += "\n\n" + promptContext.Text
						}
						recall, recallErr := memory.TurnRecall(turnCtx, config.Client, r.Project, text)
						if recall != "" {
							prompt += "\n\n[Relevant memory]\n" + recall
						}
						if recallErr != nil {
							// Make the missing memory visible without blocking the turn.
							_ = sink(turnCtx, conversation.Event{Kind: "state", SessionID: current.NativeSessionID, Status: "memory_recall_failed", Text: "This turn ran without memory: " + recallErr.Error()})
						}
						prompt = boundRestoredContext(prior, prompt) + prompt
						if err = turnCtx.Err(); err == nil {
							_, err = session.Prompt(turnCtx, prompt)
						}
						mu.Lock()
						replayingPrompt = false
						mu.Unlock()
					}
					if prior != "" && providerContextLimit(err) {
						const block = "The provider could not accept the complete saved conversation. Which provider or model with a larger context should continue this work?"
						if thread, lookupErr := config.Client.Conversation(ctx, r.Project, r.ConversationID); lookupErr == nil && thread.TaskID != "" {
							if _, askErr := config.Client.AskTaskQuestion(ctx, r.Project, thread.TaskID, block, nil, &r.Owner); askErr != nil {
								err = errors.Join(err, askErr)
							}
						} else if lookupErr == nil {
							err = errors.Join(err, sink(ctx, conversation.Event{Kind: "local_error", SessionID: current.NativeSessionID, Text: block}))
						}
					}
					outcome := "done"
					if err != nil {
						outcome = "interrupted"
						if ctx.Err() == nil && errors.Is(err, context.Canceled) {
							outcome = "done"
						}
					}
					saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
					saveErr := config.Store.CompleteWorkerCommand(saveCtx, r.ID, id, outcome)
					cancel()
					if saveErr != nil {
						err = saveErr
					}
					turns <- turnResult{id, err}
				}(c.ID, c.Command.Text, firstTurnContext)
				continue
			}
			outcome := "done"
			switch c.Command.Kind {
			case "permission":
				request := c.RequestID
				if !claimPermission(request, c.Command.PermissionEventID) {
					outcome = "rejected"
				} else {
					err = session.ResolvePermission(ctx, request, c.Command.OptionID)
					if event, waits := settlePermission(request, err == nil); err != nil {
						outcome = "rejected"
						// The gateway accepts one decision per published request, so
						// publish the refused request again to let the user decide it.
						if waits {
							if err = sink(ctx, event); err != nil {
								return err
							}
						}
					} else {
						current, readErr := config.Store.WorkerRun(ctx, r.ID)
						if readErr != nil {
							return readErr
						}
						if err = sink(ctx, conversation.Event{Kind: "permission_resolved", SessionID: current.NativeSessionID, RequestID: request, Status: "resolved"}); err != nil {
							return err
						}
					}
				}
			case "cancel":
				if activeID != c.Command.PromptCommandID || cancelTurn == nil {
					outcome = "rejected"
				} else {
					cancelTurn()
				}
			default:
				outcome = "rejected"
			}
			if err = config.Store.CompleteWorkerCommand(ctx, r.ID, c.ID, outcome); err != nil {
				return err
			}
		}
		select {
		case <-ctx.Done():
			select {
			case err := <-failures:
				return err
			default:
			}
			if parent.Err() != nil || errors.Is(context.Cause(ctx), errPoolTaskFinished) {
				return nil
			}
			return fmt.Errorf("worker stopped unexpectedly")
		case err := <-failures:
			return err
		case <-session.Done():
			if parent.Err() != nil || errors.Is(context.Cause(ctx), errPoolTaskFinished) {
				return nil
			}
			if err := session.Err(); err != nil {
				return err
			}
			return fmt.Errorf("native provider session stopped")
		case <-followUpDeadline:
			return errFollowUpNoProgress
		case result := <-turns:
			if result.id == activeID {
				activeID = ""
				if cancelTurn != nil {
					cancelTurn()
					cancelTurn = nil
				}
			}
			// A provider/transport failure ends this instance. Restart only through
			// exact native session recovery; never silently create a fresh session.
			if result.err != nil && !errors.Is(result.err, context.Canceled) {
				return result.err
			}
			if handoff, readErr := config.Store.WorkerHandoff(ctx, r.ID); readErr != nil {
				return readErr
			} else if handoff != nil {
				done, finishErr := finishStagedHandoff(ctx, config, r, handoff, false)
				if finishErr != nil {
					return finishErr
				}
				if done {
					handedOff = true
					return nil
				}
			}
			if config.followUp {
				return nil
			}
		case <-handoffPoll.C:
			// The agent CLI can stage intent from a separate process/store handle;
			// such a write does not signal this process's in-memory change channel.
			// Poll while idle so that request is not stranded without another turn.
			if activeID != "" {
				continue
			}
			handoff, readErr := config.Store.WorkerHandoff(ctx, r.ID)
			if readErr != nil {
				return readErr
			}
			if handoff != nil {
				done, finishErr := finishStagedHandoff(ctx, config, r, handoff, false)
				if finishErr != nil {
					return finishErr
				}
				if done {
					handedOff = true
					return nil
				}
			}
		case <-changed:
		case <-retryDelay:
		}
	}
	select {
	case err := <-failures:
		return err
	default:
	}
	if parent.Err() != nil || errors.Is(context.Cause(ctx), errPoolTaskFinished) {
		return nil
	}
	return ctx.Err()
}

func resumeWorker(ctx context.Context, config Config, planned *storage.WorkerRun, owner agent.Origin) (*storage.WorkerRun, error) {
	if err := retry(ctx, func() error { return config.Client.Resume(ctx, *planned, owner) }); err != nil {
		return nil, err
	}
	if err := config.Store.ActivateWorkerInstance(ctx, planned.ID, owner.InstanceID); err != nil {
		return nil, err
	}
	return config.Store.WorkerRun(ctx, planned.ID)
}
