# Server State Machine

## Current Go implementation

The gateway state machine lives in `fism`. A controller subscribes to one or
more event types and can declare dependencies on other controllers. `fism`
uses the shared `queues` manager and Go channels to run independent controllers,
wait for required outcomes, and apply retry policy. Intermediate execution
state stays in memory for these reconciliation passes.

The gateway accepts task snapshots, presence observations, notification inputs
and feedback, inbound messages, and legacy review completions into durable
domain records. After restart, it starts fresh passes from accepted inputs and
current domain state. Active controllers participate in those passes. Committed
outcomes and domain operation identities let controllers recognize effects that
already happened. Settled inputs leave the source when their final writes commit.

WebSocket consumers read the publication journal using their own acknowledgment
cursors. Those cursors govern stream delivery. Reconciliation reads accepted
domain inputs and uses publication identities where needed to preserve cursor
ordering and deduplicate effects.

At startup the gateway recovers valid inputs associated with unfinished SQLite
delivery rows and retires the old progress in the same transaction. The active
controllers reconcile those inputs against current state. Terminal outcomes and
WebSocket publications stay available. The legacy scheduler is outside the
gateway startup path. See the [state machine upgrade plan](goals/statemachine-upgrade.md).

Explicit assignment, handoff, and exact task creation persist routing mode
`machine` with a `target` containing `machine_id` and `provider`. The pending
reservation has no execution owner. The assignment controller matches the
idle task slot of that pool and offers it the task. The pool then adds a new
idle slot. Its session
becomes the execution owner when the offer is reserved. A replaced idle slot
session leaves the pool reservation intact. A chat agent cannot receive the offer.

## Historical design proposal

The sections below describe the original server event router and plugin design.
Their file references and size estimates use main at v0.0.42 (705286c). The
current implementation and upgrade plan above govern the Go cutover.

## Goal

Move every automatic task behaviour (queue pickup, assignment, reminders,
completion review, reclaim, agent activity) out of the desktop client and into
the amux server, built as:

1. A **lean, generic event router** that never changes except for bug fixes and
   optimizations.
2. **Events** as first-class citizens with one contract for defining and
   emitting them.
3. **Plugins**: self-contained consumers that run `pre_exec`, `exec` and
   `post_exec` steps when an event they subscribe to arrives.

New features (threat modelling, etc.) are added as new events and plugins only;
the router and existing plugins are not modified.

## Principles

- The router knows nothing about tasks, agents, idle/busy, reviews or timers.
  It only routes events to subscribers.
- Plugins never invoke another controller's reconciliation steps. Events drive
  changes; explicit read contracts expose authoritative observations such as
  Presence's live-agent snapshot.
- An event with no subscribers is skipped and not stored.
- Delivery is at least once. Every plugin must be idempotent.
- Independent plugins run in parallel; ordering is expressed only through
  `depends_on`.
- KISS: no feature logic in the core, no speculative extension points beyond
  the contracts below.

## Scope

- **In scope:** the embedded/native amux server (`crates/gateway-backend`),
  desktops and CLIs connected to it in Server or Client mode.
- Retired external gateways are no longer a connection mode. Native Server and
  Client connections use enrolled mTLS profiles.
- **Out of scope:** changing the existing task REST API contract; the external
  channel plugins' wire protocols (Discord/WhatsApp) stay as they are. Their
  internal message ingestion uses the same durable controller machinery.
  TLS credential repair, parent leases and socket keepalives belong to
  transport hosting, independent of domain controllers.

## Core router

The router is the only component that is "the state machine".

The router admits claimed deliveries to bounded per-plugin inboxes using the
shared Go `queues` package. SQLite holds delivery claims and outcomes, including
work that must resume after a restart.

```text
emit(event) -> validate -> lookup subscribers(event.id, version)
            -> none: skip (nothing stored)
            -> persist event + one pending delivery per subscriber
            -> build dependency graph from depends_on
            -> run each plugin when its dependencies have completed
               (independent plugins in parallel)
            -> record per-plugin outcome; event complete when all settled
```

Responsibilities, and nothing more:

- Accept events from the emitter (server code and remote clients).
- Persist each event that has subscribers, with its deliveries, before
  acknowledging the emit.
- Resolve subscribers from the registry when accepting an event. That set
  determines the delivery rows created for the event.
- Schedule plugin execution per the `depends_on` graph.
- Record per-plugin delivery state (`pending`, `running`, `retrying`,
  `completed`, `stopped`, `skipped`, `failed`) for the current delivery journal.
- Forward events to remote consumers that subscribed to them.

It holds no timers (time comes from a Clock plugin) and no domain state.

## Contracts

### 1. Event definition

```rust
struct Event {
    id: EventId,          // event type, e.g. "task.completed"; dotted, lowercase
    version: u32,         // payload schema version
    event_uid: Uuid,      // unique per emitted instance; idempotency key
    payload: Value,       // validated against the registered schema
    source: Source,       // server plugin id, or authenticated remote client
    emitted_at: i64,      // ms since epoch
    correlation: Option<Uuid>, // uid of the event that caused this one
}
```

- Every event id is declared once in an event registry with its version and
  payload schema. Emitting an undeclared id or an invalid payload is rejected.
- Event ids are append-only: a breaking payload change is a new version, and
  consumers state the versions they accept.
- `correlation` lets a chain of events (e.g. `task.completed` ->
  `task.created` review) be traced end to end.

### 2. Emitter

- Server code: `bus.emit(event)` returns once the event is persisted.
- Plugins emit through the step context (`ctx.emit(event)`), which sets
  `source` and `correlation` automatically.
- Remote clients emit with an `emit` frame on `/v1/events/stream` (below). The
  server sets `source` from the authenticated principal (`client:<node>` for
  mTLS peers, `client:api-key` for the bearer key); a client cannot forge
  another source. Only event ids marked `remote_emit: true` in the registry are
  accepted from clients.
- Existing task REST mutations keep their API. SQLite triggers write each task
  change to `router_task_outbox` in the mutation's own transaction, and the task
  event source drains it into `task.*` events, so an event is never lost or
  emitted for a rolled-back change. The legacy-compatible `task_events` journal
  and `/v1/tasks/stream` are not changed.

### 3. Plugin (event consumer)

```rust
trait Plugin {
    fn id(&self) -> &'static str;
    fn subscriptions(&self) -> Vec<Subscription>;
    fn retry_policy(&self) -> RetryPolicy; // defaults to Forever
    fn fifo(&self) -> bool; // defaults to false
    fn pre_exec(&self) -> Vec<Box<dyn Step>>;
    fn exec(&self) -> Vec<Box<dyn Step>>;
    fn post_exec(&self) -> Vec<Box<dyn Step>>;
}

struct Subscription {
    event: EventId,
    versions: RangeInclusive<u32>,
    depends_on: Vec<&'static str>, // plugin ids that must complete first for this event
}

trait Step {
    async fn run(&self, event: &Event, ctx: &StepContext) -> StepOutcome;
}

enum StepOutcome { Continue, Stop, Fail(String) }
enum RetryPolicy { Forever, MaxAttempts(NonZeroU32) }
```

- Phases run in order: all `pre_exec`, then `exec`, then `post_exec`. Steps
  within a phase also run strictly in list order; there is no step-level
  parallelism.
- A plugin completes when every step returns `Continue`.
- `Stop` ends the plugin for this event without running later steps, and its
  dependents are `skipped` (e.g. an eligibility check that finds nothing to do,
  or a veto).
- `Fail` aborts this run. The plugin's retry policy either retries from its
  first step or records a terminal `failed` delivery with its last error.
  Steps must be idempotent because retries and restart recovery can rerun
  an unfinished delivery.
  `MaxAttempts` counts failed runs including the initial run; one lets it fail
  without retrying. `Forever` preserves the default controller behaviour.
- A plugin may subscribe to one or more events. Each subscription is an
  independent subscriber: it receives and consumes its own event stream. The
  router does not correlate different event types. A plugin can opt into
  global FIFO delivery: its oldest unfinished event blocks its later events,
  including during retries. Other plugins remain parallel. Indexed head
  selection keeps a blocked FIFO backlog out of runnable claim pages.
- A plugin receives events accepted after its subscription becomes active.
  Adding a plugin or subscription creates no deliveries for retained events.
  The router has no plugin history replay or backfill operation.
- A plugin's state lives in its own tables; it never reads another plugin's
  tables directly. Presence exposes a typed live-agent snapshot read contract
  (`presence::agents`) for controllers, rather than separate copies of the
  same busy/idle state. Assignment, Reminder, Reclaim and Notifier use it.

### 4. `depends_on` (replaces ranking)

- `depends_on` is declared per subscription and names other plugins subscribed
  to the **same event**. The dependent plugin runs only after all of its
  dependencies **completed** for that event instance.
- `depends_on` is optional. A subscription without it runs as soon as the event
  arrives, in parallel with everything else, and is never held or skipped by
  another plugin's retry or `Stop`. Only plugins that opt in wait.
- If a dependency returns `Stop` or exhausts its retry policy, its dependents
  are `skipped` for that event.
  This is the veto mechanism: e.g. a threat-model plugin that assignment
  depends on can block an assignment.
- While a dependency is retrying after `Fail`, its dependents wait.
- The graph is validated when plugins are registered at startup: cycles,
  subscriptions matching no declared version, and dependencies missing any
  consumed event version are startup errors. Recovery skips unfinished
  deliveries whose plugin no longer subscribes to their event version.

### 5. Remote consumers

- Clients (desktop UI, terminal delivery, CLI watchers) connect to
  `/v1/events/stream`, a WebSocket authenticated like `/v1/tasks/stream`
  (mTLS peer or bearer key). It is a separate endpoint so the legacy-compatible
  stream contract stays unchanged.
- Remote delivery is itself a plugin (`remote`): it subscribes to every
  forwarded event id, so those events are stored, and wakes connections. Each
  consumer keeps a durable cursor in `remote_consumers`.
- Frames, client to server:
  - `{"type":"subscribe","consumer_id":uuid,"events":[ids],"targets":[session ids],"after":seq?}`.
    A consumer seen within the last 24 hours resumes after its last ack; a new
    or expired one starts after the newest stored event unless `after` is given. A newer connection for the
    same consumer takes over. Only forwarded event ids are accepted.
  - `{"type":"ack","seq":n}` acknowledges the event in flight.
  - `{"type":"emit","id","version","payload","correlation"?}` emits a
    `remote_emit` event; the reply is `{"type":"emitted","uid"}` or an error.
  - `{"type":"heartbeat"}`.
- A successful `subscribed` frame includes `server_restart_reminders`, based
  on whether Reminder subscribes to heartbeat v1. The client parses but does not
  act on the flag; there is no client compatibility journal, and the flag does
  not enable assignment.
- Server to client: `subscribed`, `event` (`seq`, `id`, `version`, `uid`,
  `payload`, `source`, `emitted_at`, `correlation`), `acked`, `emitted`,
  `heartbeat`, `error`.
- One event is in flight per consumer. Until it is acked it is resent with the
  router backoff (1 s doubling to 30 s), and it is resent after a reconnect.
- Events whose payload has a `target` (agent session id) go only to consumers
  that listed that target; other events go to every subscribed consumer.
- Acks are transport-only. A client reports an outcome (e.g. a notification
  skipped because the agent turned busy) by emitting an event correlated with
  the one it answers; the originating plugin consumes that.
- The UI is just a consumer: e.g. it updates an agent's activity indicator on
  `agent.busy` / `agent.idle`.

## Delivery guarantees

- **At least once.** Events are persisted before the emit returns. Per-plugin
  and per-remote-consumer delivery state is persisted.
- The current delivery journal returns interrupted work to pending on restart.
  The upgrade replaces that behavior with a fresh reconciliation run from the
  last complete state. Remote consumers have their own acknowledgment cursors.
- Failed plugin runs are retried with exponential backoff: first retry after
  1 s, doubling each time (1, 2, 4, 8, 16 s), capped at 30 s between attempts.
  By default retries continue at the 30 s cap until the run completes or stops.
  A plugin may instead declare `MaxAttempts`; exhausted deliveries retain
  their failure and settle their dependents. When a retrying delivery first reaches the cap, the router emits
  `router.retrying` for visibility.
- The same backoff applies to remote consumer deliveries that are not acked.
- Plugins must be idempotent, keyed on `event_uid` (e.g. review creation
  already deduplicates by source task and `done_at`).
- Retention: settled events are pruned by the Clock-driven Retention plugin
  only after every unexpired remote consumer has advanced past them. Client
  traffic renews a consumer's 24-hour replay lease. Recent offline consumers
  protect their unread range; Retention deletes expired registrations in the
  same transaction as cleanup, so abandoned desktops cannot retain history
  forever. An expired consumer resumes at the tail by default; explicit `after`
  can request whatever history remains. Unfinished plugin deliveries survive
  consumer expiry.
- The router scans pending work in bounded pages, runs at most 64 deliveries
  concurrently and owns their tasks. Delayed work does not hide other
  plugins’ runnable deliveries; an opted-in FIFO plugin holds its own tail.
  Shutdown cancels controller execution. In the current delivery journal,
  recording an outcome retries independently after storage failures,
  so a failed bookkeeping write does not rerun completed plugin steps.

## Event catalogue

All events are version 1. Payload schemas are validated by the registry.

| Event | Emitted by | Payload |
|---|---|---|
| `clock.tick` | Clock source, every 30 s | `{at}`; the only source of time |
| `retention.startup` | server runtime | `{}`; requests immediate startup cleanup |
| `channel.message_received` | channel input adapter | `{channel_name, room_id, message: {id, content, author_kind}}`; internal only |
| `task.created` / `task.updated` / `task.commented` / `task.assigned` / `task.started` / `task.user_review` / `task.completed` / `task.cancelled` / `task.unclaimed` | task event source (outbox) | `{project, task, comment, actor}`; `assigned` fires whenever the owner is set or changes (claim or assign) |
| `client.heartbeat` | remote client (`remote_emit`) | `{client_run?: uuid, agents: [{session_id, instance_id, provider, os, project, name?, goal?, agent_id?, generation?, canonical_remote?, review_context_clear?}]}`, every agent the client runs; `client_run` identifies one desktop lifetime across reconnects |
| `terminal.activity` | remote client (`remote_emit`) | `{session_id, instance_id, output_at, draft}`; `output_at` is the last terminal output on the server's clock |
| `agent.online` / `agent.idle` / `agent.busy` / `agent.gone` | Presence | `{agent}` as reported in the heartbeat, plus its `source` |
| `agent.notify` | Assignment, Notifier, Reminder | `{target, project, mode, event, heading, instructions, require_idle}`; `event` is the task-event shape terminals already render, `mode` is `assigned` (already claimed for the agent) or `recipient` |
| `agent.notify_result` | remote client (`remote_emit`) | `{target, status, reason}`, correlated with the `agent.notify` it answers; `status` is `delivered`, `skipped` or `failed` |
| `router.retrying` | router | `{event_uid, event, plugin, attempts, error}` when a delivery reaches the 30 s retry cap |

## Plugins

| Plugin | Consumes | Emits | Replaces (client code) |
|---|---|---|---|
| Clock (source) | (timer) | `clock.tick` | client 1 s scheduling ticks |
| Task events (source) | outbox rows | `task.*` | — |
| Channel input (source) | bounded transport queue | `channel.message_received` | direct message/cursor database writes in runtime |
| `inbound` | `channel.message_received` | — | direct runtime message ingestion |
| `remote` | every forwarded event | — (wakes stream connections) | — |
| `presence` | `client.heartbeat`, `terminal.activity`, `clock.tick` | `agent.online/idle/busy/gone` | `backlog_ready`, idle detection as a scheduling input |
| `assignment` | `clock.tick` (depends on `presence`), `agent.idle`, `task.created`, `task.unclaimed`, `task.commented`, `agent.notify_result` | `agent.notify` | `desktop_backlog.rs`, `backlog.rs` FIFO/eligibility |
| `notifier` | `task.created/commented/completed` | `agent.notify` | audience selection in `delegation.rs` / `delegation_queue.rs` |
| `reminder` | `clock.tick`, `client.heartbeat` (depends on `presence`) | `agent.notify` | periodic updates and current-server restart reminders |
| `review` | `task.completed` | (review task via `task.created`) | `desktop_autoreview.rs`, client review journal |
| `reclaim` | `clock.tick` (depends on `presence`) | (`task.unclaimed` via the task store) | the 15-minute sweep and per-request reclaims |
| `retention` | `retention.startup`, `clock.tick` | — | independent daily server cleanup timer |
| UI (remote) | `agent.*` | — | local activity indicator |
| Future: threat modelling | e.g. `task.completed` | its own events | — |

Rules carried over from the desktop:

- **Presence:** an agent is idle when its terminal has had no output for 30 s
  and it has no draft; until its first activity report its state is unknown.
  It is gone 90 s after its client's last heartbeat. Only the client that
  reported an agent may report its activity, and output time only moves
  forward. Durable source-heartbeat and session-activity sequence checks
  reject reordered or replayed reports. Evaluation time never moves backward;
  a delayed heartbeat may restore a session only while that report is fresh.
- **Assignment:** every 30-second tick runs Presence first, then sweeps all
  reported sessions across every workspace/project. Each currently idle agent
  that owns no in-progress or stalled task gets the oldest eligible queued task in its
  project (OS label, goal, delegation, owner and session
  routing). Idle sessions are taken in machine rank order, with a random order
  among machines of equal rank. The saved machine list (`machines.task_agents`
  setting) gives the rank and each machine's task agent limit; an unlisted
  machine ranks last with a limit of 50. A session is skipped while the busy
  tasks owned by non-chat sessions of its hostname, across all projects and
  including tasks assigned earlier in the same pass, have reached the limit. A
  task is deferred for a session while a better-ranked machine is below its
  limit and has a live opted-in task session, idle or busy, that passes the
  same eligibility checks for that task; sessions that can never take the task
  do not defer it. After each ordinary assignment, the project's next assignment
  goes to the oldest eligible queued `task-review`, if any. Queued
  `autoreview-finding` tasks remain ordinary work; **User review**
  is the explicit parked state. It claims the
  task as that agent through the normal task store, comments why, and sends
  `agent.notify` with `require_idle`. A `skipped` or `failed` result releases
  the claim; the next tick revalidates idle sessions and offers queued work.
  The refusing session is skipped until its terminal reports new output, so
  other idle sessions receive the task instead of the same refusal repeating.
  An explicit release of an ordinary task skips that unchanged task for the releasing
  session and instance, durably across server restarts and terminal output.
  Other executions and explicit claims remain eligible. Task content/routing/
  rank edits, Done/Cancelled/User review or another execution's/user's comment reset this guard;
  own comments and automatic assignment comments do not. Existing dependency
  result subscriptions remain active, and callers reclaim released work once
  readiness is established (see [caller workflow](gateway-delivery.md#queued-work-assignment)).
  Releasing an owned review, with or without a reason, adds `review-declined:<session>`.
  This permanently excludes that session from automatic assignment and explicit
  `task_claim` for that review, even after task edits or comments.
  Ordinary queued work prefers Codex when an available Codex report matches
  the project, OS, goal and routing requirements. Busy, occupied, drafting and
  refusing Codex agents do not block an available Claude agent. Explicit
  ownership and explicit routing retain precedence. Within each provider,
  sessions are considered oldest terminal output first, then session ID. The
  sweep fills every eligible free session while work remains; empty or blocked
  projects do not stop other workspaces. Fresh Presence state is authoritative,
  including sessions that stayed idle since the previous tick. Task creation, unclaim and agent-idle events also trigger assignment against
  fresh presence. A `task.commented` event from a user or `agent-gateway`
  triggers an assignment pass for that task alone. It skips machine-rank
  deferral so an eligible idle worker can take it immediately. The first clock
  tick is 30 s
  after startup; missed ticks are skipped rather than replayed in a burst.
  Claim conflicts skip an ineligible task; storage failures fail the delivery
  for retry. A rejected notification consumes its offer and releases the task
  in one transaction, preserving compensation context if either write fails.
  Results must match the offer's captured authenticated source and target as
  well as its notification UID, even after Presence disappears. Legacy offers
  without captured reporter authority retain their claims but cannot authorize
  a callback transition; ordinary task actions or expiry retire them.
  Any subsequent task or comment mutation invalidates the old offer in that
  mutation's transaction, so a delayed rejection cannot undo progress or a
  newer claim, even when timestamps match.
- **Column ordering:** crossing into `user_review` requires a PATCH with a specific
  `review_action`; reordering cannot supply it and rejects that transition (see
  [User review](gateway-delivery.md#user-review)). Other status crossings use
  the ordinary agent or human task-update rules, including claim eligibility
  and inspection notices.
  Sorting within the current column changes rank without releasing queued
  reservations or changing lifecycle timestamps. This differs from an explicit
  PATCH `todo` request, which releases work even when it is already queued.
  A rejected batch rolls back all rows and transition side effects together.
- **Completion:** users and agents may close ordinary tasks in any state,
  regardless of ownership, through PATCH or desktop Done transitions. File-change
  confirmation still applies to agents. Claim and release retain
  their ownership rules; credential-bound dispatch tasks use their dedicated API.
  Closing an unfinished delegation tracker leaves its target open and unaccepted.
  An agent that changed files in a managed checkout finishes with
  `complete_work` and the pushed commit hash; the task moves from In Progress
  straight to Done and the commit is recorded in a task comment.
- **Review generation:** an agent leaving active work confirms its mutated files
  in the transition request, using `changeset: [paths]` or explicit null. Missing
  confirmation returns a question and rolls back the task mutation. Completion
  and User review also retain a durable pending request, fenced to the requesting
  execution and task snapshot. `set-task` confirms file mutation; `set-changeset`
  supplies the files (or null directly for no mutation) and applies the original
  transition through the same handler. A changed task invalidates the pending
  answer. Inline confirmation remains supported. Confirmed paths
  accumulate on the task, so a later null keeps files confirmed by an earlier
  release, park or cancellation. Task creation
  has no agent-selected classification. A completed main task with file changes
  queues independent code and documentation reviews as siblings under the source;
  null queues neither. Generated review/documentation steps and their workflow
  descendants never create another review workflow. A non-empty human comment
  returns an ordinary task in Done or User review to the queue. A comment on a
  delegated tracker acts on its target. An agent can reopen a completed task
  by reporting a defect with `task_comment` and `reopen`.
  The task returns to `todo` reserved for the agent that finished it, or to the
  automatic queue when that agent cannot be reached. Its next completion queues
  reviews again, except for a stage whose earlier review is still open.
  Durable `(source, completion, stage)` identities prevent replay duplicates;
  existing workflow identities migrate without losing queued tasks. Review
  metadata, platform requirements and provider preferences remain preserved.
- **Review provider:** reviews prefer an available opposite-provider agent in
  their project, OS and goal. Independence metadata is a secondary preference,
  not a hard exclusion. Busy, drafting, occupied or refusing agents do not block
  fallback. If no better reviewer is available, the same provider or contributor
  may review with a required context reset. Automatic fallback notifications set
  `clear_context`; only desktops advertising `review_context_clear` receive them.
  The desktop sends `/clear`, waits five seconds and re-verifies process/input
  before delivery, regardless of its optional clear-on-task setting. Existing
  queued review metadata remains useful for ranking without rewriting tasks.
  The task store applies the same best-effort preference to claims and handoffs;
  an already claimed review may finish when another reviewer later connects.
  Human status changes that nominate no reviewer remain available.

- **Notifier:** owners hear about activity on their tasks, explicit requesters
  receive comment/completion results, actors never hear about their own
  changes, and queued or user-review work is left to Assignment and the user.
  Recipients come from live Presence at execution time, including replayed
  task events; there is no separately maintained identity projection. A source
  event's completion marker commits with all notifications, so replay after a
  crash cannot emit a second set of notification UIDs. Retiring the source
  event also removes that marker.
  Any registered agent of the project may comment on any task. A comment by
  another agent, a human comment, or a gateway comment mirroring a delegation
  comment or contract update on an in-progress or stalled task is also queued
  as a prompt in
  the owner's task conversation, with the comment ID as command ID; the
  notifier skips the owner for a comment that has such a command, as it does
  for a user answer.
- **Reminder:** startup continuity remains informational. The previous
  ten-minute update reminder is suppressed for tasks tracked by Reclaim.
  Stalled-work recovery prompts can be queued while the provider is busy.
  A new `client_run` also prompts a resumed
  session about its in-progress work, once per execution and desktop lifetime.
  A fresh instance gets an explicit prior-execution notice addressed to that
  receiver; this does not transfer task ownership. Restart notices are
  informational and wait for idle. Reconnects do not create a new run, stale
  heartbeats cannot reintroduce one, and emission plus deduplication commit
  together. Clients sharing a reporting source retain independent run markers.
  Older clients without `client_run` keep periodic reminders.
- **Reclaim and stalled progress:** in-progress work becomes `stalled` after
  five minutes without exact-execution output, provider messages/tool events,
  or a task update. Client heartbeats and a busy flag do not renew progress. The controller sends a recovery prompt at
  five minutes, a second after another five minutes, then requeues the task if
  a further five minutes passes without activity. Pings and counters commit
  together and survive restart. New activity restores `in_progress` and resets
  the ping sequence. While an owned task has an open `task_ask` question
  (`waiting_on_user`), the controller keeps its progress window fresh so the
  task keeps its owner and is exempt from stalled-work pings and requeue;
  answering the question starts a fresh progress window. For work that actually started and stalled, the old agent
  session is excluded from automatic reassignment even after instance rotation;
  OS, goal and project eligibility still apply. Existing task-change and comment
  release-guard resets still apply. Revoked conversations retain
  transcripts but cannot resume, claim new prompts or mutate tasks. Native pools
  stop and join the old provider before freeing its slot. Configured clients
  reconcile managed worktrees on gateway broadcasts, startup, reconnect and
  every five minutes, without agent participation. Open tasks (including User
  review) and parents with open descendants retain their worktrees; closed-task
  worktrees are removed only when unused, clean and remotely recoverable.
  Unmanaged worktrees remain outside automatic cleanup (see
  [worktree cleanup](worktrees.md#cleanup)).
  Queued reservations use the same ping/release schedule but stay `todo` until
  explicitly claimed; unrelated owner output cannot promote or renew them.
  Releasing an unstarted reservation does not exclude its owner from later
  pickup when idle.
  Claims without a routable execution receive recovery messages on the task
  instead; they use the same timers and return to the executable queue.
  With the router running, Clock owns recovery; reads never reclaim work.
- **Retention:** cleans messages under the existing retention policy at
  startup and daily through Clock. Cleanup and its last-success marker commit
  together; failures retry through the router. Unfinished events are retained.
- **Inbound:** input persistence retries with bounded queue backpressure.
  Once accepted by the bus, insertion and backfill cursor advancement commit
  together and retry durably. Inbound opts into global FIFO, preserving the
  previous serial ingestion order and unread message IDs. A retry holds later
  input while other controllers continue. Deliveries cannot rewind the cursor;
  provider duplicates do not insert or advance it. The adapter starts before
  channel backfill to avoid filling the startup queue before it can drain.

### Agent identity and leases

Enrolled machines register two kinds of agent. The chat agent of a machine,
project and provider is persistent and is excluded from assignment: it is never
a candidate for a machine and provider route, and claim, reservation and
assignment reject it as an owner. Every other registered session is a task agent with an
identity of its own. Direct claims and assignments reject a session bound to
another task, including after release or reassignment. An open chat is not an
assignment input. A task that returns to the queue from user review is routed to
the session of the task agent that ran
it while that agent's worker pool still reports task slots; the pool's idle
slot hosts the session again and adopts the task.

The server has one identity directory in `task_target_presence`. The legacy
REST target adapter and event-driven Presence use explicit read/write contracts
for this shared domain resource; controllers do not maintain identity copies.

- A routing advertisement retains its validated repository binding, exact
  origin/generation and 120-second lease. Manual routing uses this contract.
- An event report has its own authenticated source, activity state and
  90-second lease on the same identity row. Automatic controllers use this
  observation contract; a REST-only advertisement supplies no idle evidence.
- Existing v1 event-only clients remain supported. Observation-only rows do
  not grant validated REST routing authority. Native reports include their
  confirmed repository binding when available.
- Advertisement and event updates only write their own lane; delayed REST
  advertisements cannot erase newer busy/source observations. Registered
  hostname history survives lease expiry and event departure as display
  provenance, independently of routing authority. Event-only observations
  cannot forge a registered hostname.
- Machine summaries count fresh heartbeat sources independently of agent rows,
  including empty inventories. Optional heartbeat `os` describes a host before
  any agent is discovered. Native observations with unresolved projects still
  count as agents, but task controllers wait for project binding. Unresolved
  observations cannot claim work, suppress reclaim, or consume restart-reminder
  deduplication.
- Credential-bound `task_sessions` represents enrollment and revocation,
  rather than a second presence directory, and stays separately scoped.

Repository normalization lives in `projects::canonical_remote` and is reused
by the client: default protocol ports normalize, custom endpoints remain
distinct, and URLs with query/fragment/password metadata are rejected. Ordinary
task OS requirements live in the backend `task_platform` domain module. Client
JSON/CLI adapters and server controllers use that validation rather than
maintaining separate eligibility rules. Local read-only Git process handling
is shared by checkout and gateway identity observation.

Plugins whose behaviour a user may want off (`assignment`, `notifier`,
`reminder`, `review`, `reclaim`) use an `Enabled` pre-exec step for the server
setting `plugin.<id>.enabled`. They are enabled by default. For Reminder this
switch gates periodic nudges only; startup continuity remains available, as
in the original desktop restart behavior.

In desktop Settings > Gateway > Task automation, the host in Server mode can
toggle automatic code and documentation reviews. This changes the existing
`plugin.review.enabled` server setting immediately, for every project on that
server. Client mode directs users to the host. Disabling it stops future review
generation, including documentation follow-ups; queued reviews remain available.
The administrator API is `GET /v1/plugins` and
`PUT /v1/plugins/review` with `{"enabled": false}` (or `true`).

## Client after the change

The client keeps only what the server cannot observe or do:

- Local process/PTY observation: the agent scan binds each terminal to its
  native process and identity (`delegation_process.rs`), the input tee tracks
  typed drafts, and both are reported as `client.heartbeat` and
  `terminal.activity` (`desktop_events.rs`, via `event_client.rs`).
- Delivery of `agent.notify` into the named agent's terminal with the existing
  safety: native process re-verify, draft clear/restore in one ordered write,
  bracketed paste, never Ctrl+C. The client acknowledges each `agent.notify` as
  soon as it is queued locally, so one agent's wait never holds up the stream;
  pending notices end with the app and are not replayed. A resubscription to
  the same logical connection preserves queued notices and delivered-UID
  suppression; a connection/identity reset clears them.
  `require_idle` notices are only delivered while the agent is idle: an
  `assigned` work offer to a busy agent is reported `skipped` so the server can
  offer it elsewhere, and an informational notice (a requester result) waits
  for the agent to go quiet within its five-minute lifetime.
  Eligibility is checked again after asynchronous process verification. Each
  verification attempt carries its own token, and in-flight notifications
  participate in duplicate suppression. The intended session, instance and
  project are frozen on receipt and checked again before paste; requester
  notices also retain their execution-generation fence. A changed native
  attachment can resume only for the same logical owner execution.
  Immediately before paste, the client appends the current provider-specific
  native-subagent guidance from saved Models & Routing settings. This is lead
  guidance, with retained custody and review scope; it adds no client scheduler.
- The UI as a consumer: server `agent.idle` / `agent.busy` drive each terminal's
  activity indicator, and `task.*` events refresh that project's task panel.
- Manual task UI and CLI (`desktop_tasks.rs`, `task_routing.rs`,
  `desktop_routing.rs`).
- One process-lifetime `client_run` value reported in heartbeats. The server owns
  restart eligibility and task lookup. A missing or unavailable event router is
  a connection error; it does not enable local scheduling or reminder fallback.

Local and remote gateway projects use the same full task view. Selecting a
remote project from the authenticated inventory opens a task context without
cloning a repository or advertising a local executor. Task lists, details,
comments, assignment and dispatch use the existing gateway APIs. Terminal,
file and Git actions require a real local workspace; local workspaces show
split and utility controls in the global bar, with view and context controls
inside each pane. Remote projects show task actions and Check out locally. The
client retains project drafts and request receipts independently of terminal selection, fences replies by context
identity and connection generation, and refreshes the visible task view even
when no local agent is running. Scheduling remains entirely server-owned.

Removed from the client in phase 5: the desktop backlog scheduler, client
autoreview and its journal, the legacy task-stream delivery journal
(`delegation_queue.rs`) and its desktop bridge, the opt-in reminder/dispatch
recovery path (`desktop_recovery.rs`) with its delivery ledger,
`Gateway::enqueue_completion_review`, the Autoreview setting, and the legacy
`amux reviews` CLI (`autoreview.rs` keeps `held_finding` and the guidelines
text). `delegation_connection.rs` remains as the client for the
legacy-compatible `/v1/tasks/stream`, which the server still serves.

The `delivery`, `readiness`, `submission`, `recipient` and
`delegation_readiness` library primitives and their contract probes remain
available for the planned memory/context work. Removing the old desktop
integration did not retire these APIs. Current automatic task notifications
use the event delivery boundary above, rather than that provisional prompt
classifier or local ledger. Raw legacy stream filters remain compatibility
helpers, with no automatic scheduling authority.

The client connects to `/v1/events/stream` on its enrolled native server. Failed
connections retry without transferring controller authority to the client.
Native projects and message storage are independent of external channel plugins;
see [ServerArchitecture.md](ServerArchitecture.md#native-projects-and-messaging).

## Architecture checks

The application and backend test suites exercise these boundaries directly:

| Invariant | Evidence in the repository |
|---|---|
| Durable outcomes, dependency ordering, finite/indefinite retries, bounded claims and owned worker shutdown | `router.rs` unit tests |
| One identity directory, independent leases, compatible v1 reports, stale-report fencing and schema upgrades | Presence unit tests and task-routing contracts |
| Controllers own expiry, reminders, retention and ingestion; task reads do not reconcile ownership | Reclaim/Reminder/Retention/Inbound tests and the task-read purity regression |
| Notification batches and assignment compensation are atomic and replay-safe | Notifier and Assignment fault-injection tests |
| Clients observe/report and deliver safely across reconnects and process changes | Native desktop delivery tests and `tests/event_stream_contract.rs` |
| Repository identities and OS requirements agree across client/store/controllers | Project and platform tests; Git/project identity contracts |
| Native database upgrades retain application data | Backend schema-upgrade tests |

Run `cargo test -p amux -p amux-gateway-backend`,
`cargo clippy -p amux -p amux-gateway-backend --all-targets -- -D warnings`,
and `cargo fmt --all -- --check` for the application/backend gates.

## Historical behavior preservation

The consistency refactor was checked against the changes that introduced the
behavior, not only the current call graph:

| Prior contract | Preserved behavior and checks |
|---|---|
| `4839646`, `b9de9d1`: restart continuity | Stable-session reminders survive instance replacement and same-client resubscription; old-router fallback remains, without ownership transfer. |
| `b6428fc`: periodic owner nudges | Exact live owners receive periodic updates; disabling periodic reminders does not suppress startup continuity. |
| `32a29df`: automatic hostname provenance | Trusted registration metadata survives routing lease expiry; event-only reports cannot invent it. |
| `921ea75`, `21662f6`: native delivery and planned primitive reuse | Immediate native notifications remain; public safety primitives and installed-provider probes are retained for context work. |
| `eae8ff1`: server-owned task scheduling | The retired desktop assignment/review/recovery UI stays retired; its removal does not retire unrelated library APIs. |
| Serial channel ingestion | Opt-in FIFO preserves message ID/unread ordering across retries, while other controllers run independently. |

One upgrade limitation is deliberate: pre-upgrade assignment offers lacking
captured reporter authority cannot authorize rejection callbacks. Source history
alone cannot prove that the claim has had no later mutation. Their claims and
rows are retained for ordinary task actions or expiry rather than inferring
authority. The callable storage reclaim utility remains available; request-time
implicit reclaim is replaced by the running server’s controller.

## Delivery plan

Each phase is a full verified release; no phase changes the router once phase 1
ships, other than bug fixes.

Status: phase 1 shipped in v0.0.43, phase 2 in v0.0.44. Phases 3 and 4 were
tagged as v0.0.45 and v0.0.46, but their release builds stopped on a Presence
test that assumed the test's clock instead of the heartbeat's server time on
slower runners; phase 5 was tagged v0.0.47 with that fix but its build stopped on
macOS/Windows-only lint in the desktop; v0.0.48 ships phases 3–5.

| Phase | Deliverable | Acceptance |
|---|---|---|
| 1. Router | Event registry, emitter, plugin/step contracts, `depends_on` graph and validation, parallel runner, persistence, replay, retry, Clock plugin, test plugins | Unit and restart tests: no-subscriber skip, parallel independents, dependency wait, stopped dependency skips dependents, retrying dependency holds dependents, backoff 1 s doubling to 30 s, cycle rejected at startup, at-least-once after kill/restart, idempotent replay. No behaviour change for users. |
| 2. Event sources and remote consumers | Task mutations emit `task.*` via outbox; `remote` plugin and `/v1/events/stream` with subscriptions by event id and target, ack/resend and cursor resume; remote emit of `client.heartbeat` / `terminal.activity` | Real two-client test: every task mutation emits exactly one event; each consumer receives only what it subscribed to; unacked events are resent; reconnect resumes after the last ack; clients can emit only `remote_emit` events with valid payloads. |
| 3. Client connection, Presence, Assignment, Notifier | Desktop connects to `/v1/events/stream` on embedded/native servers, emits `client.heartbeat` / `terminal.activity`, delivers `agent.notify` and reports the outcome; UI activity consumer; plugins ported from client logic (FIFO, OS, review exclusion, one task per idle agent) | Real-server test: idle agent receives the oldest eligible task; busy or drafting agent does not; a skipped delivery leads to re-offer; UI activity follows `agent.*`. |
| 4. Review, Reminder, Reclaim | Plugins; 15-minute sweep moves into Reclaim | Completed task creates exactly one review; a busy owner's task is not reclaimed; a gone owner's task is. |
| 5. Client strip | Remove client scheduling/review code and settings; journal format simplified | Desktop against embedded server behaves as phases 3–4; against a legacy gateway does nothing automatic; full core/desktop suites pass on Linux, Windows, macOS. |

Phase 5 touches `desktop.rs` heavily. The legacy gateway migration wizard it
previously had to wait for landed in v0.0.42 (705286c) and touched none of the
scheduler files listed above.

## Size estimate

| Piece | Code (lines) | Notes |
|---|---|---|
| Router and contracts | 500–800 | the critical part; heaviest tests |
| Plugins | 1,000–1,300 | presence ~200, assignment ~400, notifier ~150, reminder ~150, review ~100, reclaim ~100, clock ~50 |
| Stream/remote consumer extensions | ~250 | |
| Client removal | −3,000 to −3,500 | plus ~1,200 lines split |

Tests are expected to equal or exceed the code size, following the existing
backend modules.

## Open questions

- Whether `router.retrying` should surface in the UI (it is available to any
  remote consumer either way).
- Channel providers retain their existing acceptance behavior: their enqueue
  acknowledgment precedes durable bus persistence. The input adapter retains
  and retries accepted input while running; a crash before persistence still
  relies on provider redelivery/backfill. Strengthening provider acknowledgments
  would change the transport contract and is outside this refactor.
