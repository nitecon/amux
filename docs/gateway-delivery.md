# Gateway task delivery

Automatic task work runs on the amux server (embedded **Server** mode, or
**Client** mode against a dedicated amux server) through its event router; see
[StateMachine.md](StateMachine.md). Enable **Let the amux server assign queued
work and send task notifications to agents in this app** in Settings. Connections
use native enrolled Server or Client profiles; the retired external gateway
connection mode is no longer supported.

The desktop connects to `/v1/events/stream`, reports each running agent
(`client.heartbeat`) and its terminal activity (`terminal.activity`: last output
time on the server's clock, and whether a typed draft is present), and delivers
`agent.notify` events into the named agent's terminal. The server decides who
hears about what; the desktop decides only whether it can deliver safely now,
and reports `delivered`, `skipped` or `failed` back as `agent.notify_result`.

Notifications are a bounded `<gateway>` summary: task ID, title, event state,
sender, available provenance, and the first 200 characters of the initial details
or comment, normalized to one line and XML-escaped. Notifications older than five
minutes are skipped.

Each running agent is pinned to its terminal, workspace and native process
generation. Delivery uses the owned terminal and process identity, with no screen
parsing or prompt/footer matching. amux tees typed text and subsequent editing
keystrokes into an in-memory buffer; Enter resets it and navigation keys alone do
not count as text. A notification clears a buffered draft with End and Ctrl+U,
sends and submits the notification, then restores the draft in the same ordered
terminal write. A native End key separates the message from Enter so a
character-paste burst is flushed without a timer. Terminal protocol flags decide
bracketed-paste encoding. Notifications never synthesize Ctrl+C. The agent's
process is verified natively immediately before writing; a changed process is
reported `failed` without input.

The Events panel shows the router connection and recent notifications with their
outcome. `delivered` means the input transaction was enqueued; it does not confirm
provider understanding, task claim, execution or completion. Tasks remain
authoritative on the server.

## Requester result notices

An explicit task requester receives comment/completion notices even when another
agent owns the work. The requester is a server-stored exact native origin plus
execution generation; it is never inferred from the reporter, display name or
comment author. Project, OS, goal and own-event suppression still apply.

These notices are informational, with read-only task lookup tools. They do
not claim, reopen or schedule execution. They wait on the desktop until the
requester has had no terminal output for 30 seconds and has no draft, within the
five-minute lifetime. See [native task result controls](gateway-cli.md#requesting-task-results).

## Queued work assignment

The server emits the standard `clock.tick` event every 30 seconds, starting 30
seconds after startup. On each tick, `presence` evaluates agents before the
`assignment` plugin sweeps the queue. Agents that remain idle can receive later
queued work without another activity or task event.

For native pools, the server assigns the oldest eligible queued task to a fresh
task session advertised by an idle slot. Creation time defines FIFO. Eligibility
respects the project, OS label, goal, review and delegation rules, ownership,
and the task agent limit on the machine. Assignment also honors the selected
machine and provider or an internal reservation for a specific session. The slot
starts a dedicated agent in a clean provider session, and the gateway records the exact execution that owns the task.

In the legacy desktop terminal delivery path, immediately before pasting a
task notification, the desktop appends the
current provider-specific native-subagent policy from **Settings → Models & Routing**.
This also covers reviews, updates and deliveries that were queued before a settings
change. The lead retains custody and submission; helpers receive scoped work, not
independent Amux claims. Review notifications permit analysis only. The server's
assignment and eligibility rules are unchanged. See [models and native delegation](models.md).

For terminal delivery, Codex gets first choice of ordinary work only while available to take it; busy,
occupied, drafting or refusing Codex agents do not prevent an available Claude
agent from progressing the queue. Unknown activity remains ineligible for work.
The desktop restarts terminals after confirmed process exit or failed launch,
keeping their desired running state through the retry.

Cross-project delegation leaves the destination task unowned for that project's
agents. The source tracking task and delegation record retain the requester;
delegating does not reserve destination work for the source session. Releasing a
reserved TODO task clears its ownership even when it was already queued.

Destination completion queues the sender's delegated tracker for inspection;
it does not close that tracker. The normal assignment controller selects an
available sender-project agent with the required OS and goal and injects an
`Inspect delegated completion` notice. The delegated project receives a linked
comment saying inspection has started. After checking acceptance evidence, the
sender agent comments with its conclusion and completes its owned tracker.
That confirmation closes the delegation and notifies the destination owner.
Sender comments also appear on the destination ticket, so incomplete results
can be clarified without silently accepting them. Genuine unresolved user
decisions should be raised with `task_ask`; **User review** remains available
when parking a task for the user to take over or return later. Do not repeat
completed deployments merely to reconcile ticket state.

When a native task agent finishes its turn with an open question, it keeps
ownership and frees the slot for a different task agent. Once the user answers,
any idle slot in the same pool can use the original worker journal to resume
the saved task agent and provider session in the same checkout. Automatic
follow-up discovery requires the same enrolled client and a recorded principal.
If the owner is gone or cannot resume within the 15-minute recovery window, the gateway returns the answered task to the queue.

An explicit release of an ordinary task records the session and instance. Automatic
assignment skips the unchanged task for that session across instance changes
and server restarts. Other eligible sessions can take it. An eligible native
task conversation can call `task_claim` with
the task `id` under normal ownership rules. Task edits (title, description, specification, labels, goal,
routing or rank), moving to Done, Cancelled or User review, or a new comment from
another execution or the user clear the guard. The releasing execution's own
comments and automatic assignment comments do not clear it.

Releasing an owned review, with or without a reason, adds `review-declined:<session>`.
This permanently excludes that session from automatic assignment and explicit
`task_claim` for that review, even after task edits or comments.

For an execution dependency, keep the existing result subscription on the
handoff (`notify_results: true` or an authorized `task_set_requester`), record
what remains, then release the current task with `task_release` and its `id`.
Include the complete `changeset` array, or `null` when no files changed. Read
the dependency result when it arrives and call `task_claim` with the waiting
task's `id` when ready. A readiness comment from the
dependency owner on the waiting task also restores automatic pickup.
A result on a different task remains informational;
it does not establish readiness for every waiting task. For a blocking human
decision while keeping ownership, ask with `task_ask`; **User review** is for
parking a task outside automatic assignment.

For reused desktop terminals, Settings → General → **Clear context before new tasks** is off by default.
When enabled, an agent that has been idle for at least 30 seconds receives
`/clear`, then waits five seconds before receiving a new task. Reviews, comments,
reminders and previously started work keep their context. Typing or changing the
agent process during that wait cancels delivery. Gateways that cannot identify
new work leave context intact.

If the desktop cannot deliver the offer (the agent became busy, started typing,
or its process changed), it reports the outcome. The server releases an untouched
offer only for its captured reporting source and target; a delayed result cannot
undo subsequent progress or another claim. The next idle agent can then receive
the task. In-progress work becomes **Stalled** after five minutes without
agent output, provider messages/tool events or a task update. Heartbeats and
busy flags do not count as progress. Recovery prompts are emitted at five and
ten minutes; after another five silent minutes, the task returns to the queue
for another execution. Any new activity resumes In Progress and resets both
pings. Tasks with an open `task_ask` question (`waiting_on_user: true`) keep
their owner and progress window fresh while waiting on the user, so they are not
marked **Stalled**, pinged or requeued; once answered, a fresh progress window
starts. An owner that is about to block on CI calls `task_ci_wait` with `id`
and integer `minutes` (0–60) before a separate watch such as
`gh run watch <run-id> --exit-status`. The wait suppresses two things. While it
is unexpired and the owner's project session is present, stalled-work recovery
does not mark the task **Stalled**, ping it or requeue it. While it is
unexpired, the periodic quiet-task reminder also skips the task. Restart
notices, comments and other task delivery keep their own rules. Each call
replaces the deadline with the current time plus `minutes`, so it can shorten
or extend the remaining wait, and `minutes: 0` clears the wait. A wait belongs to one
claim: it ends when the task leaves In Progress or Stalled or its owner or
start changes, so a reopened or reclaimed task never inherits it. A live wait
also holds the requeue that follows an answered question the owner has not
picked up. Recovery prompts also
name this tool. Recovery is durable across server restarts. Queued reservations use the
same ping/release schedule while remaining Queued
until actually claimed. Output on another task cannot renew that reservation.
Releasing an unstarted reservation does not exclude its owner; the same agent
can take it once idle if no other agent has started it.
An undelivered assignment cannot hold work forever.
Idle agents can start session-reserved queued work; a queued reservation without
a pending delivery is not itself evidence that the agent is executing.

Reassignment revokes the old conversation's task-mutation and prompt authority.
Native pools stop and join their provider before releasing the slot. Recovery
excludes the old stable agent session only for work that actually started and
stalled, including after its instance rotates.
Configured clients automatically reconcile managed worktrees on gateway
broadcasts, startup, reconnect and every five minutes, even with no agents.
Open tasks, User review tasks and parents with open descendants keep their
worktrees; closed-task worktrees are removed only when unused, clean and
remotely recoverable. Unmanaged worktrees remain outside automatic cleanup.
See [worktree cleanup](worktrees.md#cleanup).
Claims without a routable owner receive recovery messages
on the task and
use the same five-minute timers before returning to the queue.

After the desktop restarts, the server also reminds resumed sessions about
their remaining in-progress tasks. A fresh execution receives an explicit
prior-execution notice without acquiring ownership. These informational
reminders wait for idle; reconnecting the same desktop does not produce another
restart reminder. The native server owns restart continuity; the desktop has no
local restart-reminder scheduler or older-gateway fallback.
The reminder plugin switch gates periodic nudges, while startup continuity
remains available.

OS-restricted tasks use one explicit `os:windows`, `os:linux` or `os:macos`
label; only agents on that OS receive them. See the project-agent and OS-routing
tools in [gateway-cli.md](gateway-cli.md#project-agents-and-os-routing).

A human comment can also trigger recovery immediately. When a machine reports a
checkout, the gateway requeues work whose execution disappeared or stalled
without waiting for the user. Recovery sets `require_checkout` and preserves
an explicit machine and provider. A comment or nudge on an already queued,
unowned task triggers assignment using its existing route. Delegation
creation and contract updates route the destination task the same way. A human
comment on a delegated tracker is mirrored to the target and resumes its work.
An answer to a specific question resumes the worker that asked it.

## Questions

A question to the user is the last resort. An agent first does what it can
itself, settles open points with the other agents on the project through task
comments and project messages, and hands a task it cannot complete to another
agent with `task_reassign`. Only when no agent on the project can do or decide
it does the owning agent of an active (`in_progress` or `stalled`) task call
the MCP tool `task_ask`, instead of moving the task to User review. This MCP-only tool accepts `id`, `question` (non-empty, at most
8192 bytes) and optional `options` (at most 8 suggested answers, each a single
non-empty line of at most 200 bytes). Only the task's active owner may ask. Task
status and ownership stay unchanged, and the question is also posted as an agent
comment on the task.

Tasks with at least one unanswered question report `waiting_on_user: true` in
task JSON (`false` for `done` and `cancelled` tasks) and display **Waiting on
you** on the desktop task list, board and task details. While `waiting_on_user`
is true, the task keeps its owner and is exempt from stalled-work pings and
requeue.

Open questions across projects appear newest first in the desktop **Questions**
view. Its toolbar button displays the open count (`Questions · N`), and each
newly arrived question sends a desktop notification. Choosing a suggested answer
or submitting a typed reply posts a user task comment quoting the question
(`Answer to question:`), closes only that question, notifies the task owner
through the existing user-comment notification, and starts a fresh stalled-work
progress window once no questions remain open.

HTTP API routes for questions:

- `POST /v1/projects/{ident}/tasks/{id}/questions`: record a question
  (`question`, optional `options`); requires complete agent origin headers and
  active task ownership.
- `GET /v1/questions`: list unanswered questions on unfinished tasks, newest
  first, with an optional `?project=` filter.
- `POST /v1/projects/{ident}/tasks/{id}/comments`: accepts optional
  `nudge: true` to post the fixed resume prompt. A nudge requires a non-empty
  `content` field and a human caller. An agent origin, non-user author type, or
  accompanying `question_id` returns HTTP 400 (`only a user can nudge a task`).
  If no machine reports a checkout, the gateway returns HTTP 409 with code
  `project_not_checked_out`. The same endpoint accepts
  `question_id` for user comments only (agent origin headers or non-user
  `author_type` are rejected) to quote the question and close that open
  question.

## User review

**User review** (`user_review`, gateway v1.27.0 or newer) is the explicit parked
state for work that must leave automatic assignment until a human returns or
closes it. When an owning agent only needs a user decision to continue, it
should use `task_ask` (see [Questions](#questions)) rather than parking the
task. Parking via the native MCP `task_user_review` tool with `id` and `action`,
or the desktop **Send to user review** control clears
ownership and requires a concrete user action. The gateway
requires `review_action` alongside `status: "user_review"` in PATCH requests;
blank actions and actions over 4096 bytes are rejected. Reordering cannot enter
review without that PATCH. The action is shown in bold directly below the task's
description (or specification when there is no description), and is cleared when
review ends. Existing parked tasks without an action remain readable.
A non-empty human comment returns an ordinary task in User review or Done to
the queue. The gateway reserves it for the previous worker when available or
uses automatic assignment. On a delegated tracker the comment acts on the
target task. Its next completion queues the applicable reviews again.
Only the exact owning agent can request this transition. The acknowledgment must
confirm that ownership and execution timestamps were cleared. An uncertain
response requires inspection before any retry.

The task panel has Active (the default), User review and Completed filters.
Users can inspect parked tasks and their comments, return them to the queue, or
close them. Returning a task uses the human connection without agent headers.
Agents cannot resume parked work themselves. Users and agents can explicitly
complete ordinary tasks regardless of status or owner, including parked,
cancelled, unclaimed and previously completed tasks. Completion does not grant
claim, release or submission rights over another execution's work.
The native MCP `task_done` tool retains file-change confirmation; pending answers stay bound
to the requesting execution and the task snapshot. Desktop Close and dragging
to Done use the same completion policy. Credential-bound dispatch tasks retain
their dedicated lifecycle API.

A delegated tracker may close while its target is unfinished. That closes only
the tracker: it neither completes the target nor records its result as accepted.

Parked tasks never enter assignment, in-progress reminders or owner
notifications. An explicit requester can still receive an informational comment
result. When the user returns work to TODO, normal eligibility resumes.

## Completion reviews

When main work completes with confirmed file changes, the server's `review`
plugin queues one code review and one documentation review as sibling tasks under
the original. Work without file changes queues neither. Agents confirm every
changed path with a `changeset` array, or explicit null for no file changes;
omitting confirmation leaves the task unchanged. Completion and User review
questions use `task_confirm_mutation` followed by `task_set_changeset` with
`id` and the complete `changeset` array, or `task_set_changeset` with
`changeset: null` when no files changed. The final call finishes the requested
transition. See [file changes and task transitions](gateway-cli.md#file-changes-and-task-transitions)
for the MCP fields and confirmation workflow.

Review assignment prefers an independent reviewer from the requested provider.
An online independent reviewer from that provider keeps the review queued even
when busy. A contributor may take a fallback review only as the sole online
project session. Fallbacks require the receiving client to advertise
`review_context_clear`.
These checks also apply to claims, reassignment, handoffs, and owner recovery.
Reviews use the same FIFO assignment
as other work, except that each ordinary assignment in a project is followed by
the oldest eligible queued review, if there is one. The server creates at most one
review of each stage per source completion. The documentation review checks
affected user and agent docs against the implementation. Generated
review/documentation tasks and their descendants never start another review
workflow, even when they report file changes.
On the host in Server mode, Settings > Gateway > Task automation switches
automatic reviews off or on for every project on that server (the
`plugin.review.enabled` setting); queued reviews remain available.

Reviews inspect the source task, its comments and actual changes. They follow
KISS/YAGNI, create tasks only for concrete actionable defects, and avoid edits,
commits, pushes and speculative scope expansion. Results are posted on the source
and review tasks, then the review task is marked done.

A TODO finding is executable queued work; its `autoreview-finding` label is
descriptive. Waiting on the user happens only for explicit **User review**
(parked) or an owned task with an open `task_ask` question (`waiting_on_user`).

Server plugins can be switched off with `PUT /v1/plugins/{id}`
(`assignment`, `notifier`, `reminder`, `review`, `reclaim`); `GET /v1/plugins`
lists them.

`GET /v1/presence/summary` returns live presence across the gateway:
`{"machines", "os", "agents", "active"}`, where machines are distinct hostnames (case-insensitive)
with a fresh heartbeat, including machines reporting no agents.
OS names are a set, so two Windows machines still count separately. Native
agent observations count before project resolution; task assignment and startup
reminders wait for a nonempty project. Active agents are observed busy agents.
Heartbeats include optional host OS and hostname metadata even with an empty
inventory. Each agent counts under its registered hostname, then its heartbeat's
hostname, then its reporting source, so machines sharing one API key still count
separately. The desktop status bar polls it every
30 seconds for its first line; the second line counts this machine's agents.

`PUT /v1/checkouts` replaces one machine's checked-out projects:
`{"hostname", "checkouts": [{"project", "origin"}]}`, where `origin` is the
workspace's Git origin URL without HTTP(S) credentials. Each machine's last report
is kept, so offline machines still show where a project lives. `GET /v1/checkouts`
lists every project with `{"ident", "canonical_remote", "machines": [{"hostname",
"origin"}], "agents", "active"}`. The local client reports every
checkout it serves every 30 seconds. A desktop with a local client only reads the
list, so its open workspaces never replace that report. The desktop lists the other projects in the sidebar: those checked out on other
machines first, then the rest, each alphabetically. Right-click one to clone it from
a reported origin into the Default Projects directory or a chosen folder. To
add a project from a checkout or a Git URL, click **+** beside **Projects** to
open **Add project**. Comment and nudge recovery also use these reports. A route with
`require_checkout` accepts only workers on machines reporting an available checkout
for the project. If no machine reports one, a nudge returns `project_not_checked_out`.
See [Queued work assignment](#queued-work-assignment).

## Built-in agent identity

amux derives a local project UUID from the normalized Git upstream and canonical
checkout directory. Subdirectories and symlink aliases resolve to the same checkout;
separate checkouts get separate UUIDs. The gateway project name is separate and
uses the lowercase repository basename, such as `amux` or `sre`. Existing verified
gateway aliases remain usable.

On an enrolled machine, the gateway keeps one persistent Chat identity per
project and provider, even when its session changes. Each new task session gets
its own agent UUID and display name. The task agent keeps that identity when
it resumes on another slot. Chat agents never receive task assignments.

The gateway selects names from a built-in pool of 500 technology contributors,
with Will Hattingh at entry 251. It uses the Chat agent’s UUID to select a Chat
name and the task session ID to select a task agent’s name. It displays the
name with the provider, for example
`Alan Turing - Codex`. The saved name persists across restarts and slot changes.
Names can repeat. Each agent has a distinct UUID.

In the legacy desktop terminal path, terminal numbers and local project UUIDs
distinguish sessions. The desktop also discovers providers started in ordinary
shell tabs after `cd`.

Amux launches each agent with its identity in `AMUX_AGENT_*` environment
variables. Bound MCP task calls use that native execution context. The top-level
`amux tasks` command acts as the enrolled human caller and is refused when
`AMUX_AGENT_SESSION_ID` or `AMUX_AGENT_INSTANCE_ID` is set; see
[gateway-cli.md](gateway-cli.md). The public CLI has no `amux whoami` command
and does not accept an `--agent` identity override. The `agent_identity` MCP tool reports the bound execution.
Notifications and reminders never ask for a caller-supplied identity.

Amux advertises each session's machine automatically. Notifications snapshot the
sender and owner hostnames from these registrations; agents need no hostname
argument or reporting step. Server-generated offers identify amux and the server's
machine. Completion reviews record their creation on the server. The task's
recorded creation host stays separate from its owner's machine. Remote owner
labels use the latest live registration for the session after a restart; task
mutation and delivery authorization still require the exact execution identity.

Use the desktop Agents view for local registrations and `task_agents` for
every machine that runs task agents for the current project, busy machines
included, with its providers and free capacity. Gateway task MCP tools use the bound worker project and configured gateway. Amux owns assignment and registration.
No agent-tools update, provider hook,
or actor announcement is required. Notifications are filtered per native agent: assigned task creation, comments,
and completion go only to the owner; unassigned TODO work waits for assignment to
an eligible idle agent. The exact `owner_origin` takes precedence. When a legacy snapshot
only has `owner_agent_id`, it must match the verified agent's actual gateway ID.
An unknown owner ID is never treated as unassigned. An exact origin suppresses
its own notification, including an agent's own comments. An explicit requester
subscription separately permits informational comment/completion returns to the
exact requesting execution, as described above. Broadcast routing cannot
override a current owner. Explicit queue-only creation still sends no notification. Named-goal events still require an
explicit matching goal and are skipped when no goal is bound.

The existing credential-bound `amux dispatch` CLI is a separate gateway protocol
and retains its documented administrator-issued machine credentials. Those
credentials are not used by desktop lifecycle notifications.

## Verification

The event client uses bounded connection attempts, a 60-second stream silence
deadline and five-second reconnect retries, including after sleep or a VPN route
change; a server without the event router is treated as an unavailable native connection. On
reconnect the server resends any notification that was not acknowledged.
Connection loss and recovery produce deduplicated, dismissible corner
notifications without resizing the terminal.

Real-server contract tests (`tests/event_stream_contract.rs`) cover subscription
by event and target, acknowledgment and resend, cursor resume, remote emits,
presence, FIFO assignment and release, owner notices, completion reviews and
plugin switches. Controlled native terminal fixtures exercise exact input,
bracketed paste, immediate delivery with restored user drafts, idle-gated offers,
failed verification and peer isolation. Controlled fixture input is not evidence
of provider understanding or task execution.

The left-side **Gateway messages** drawer presents sender bubbles with task
title, preview, project, state at the time of the event, age, and task ID. Hover
for the delivery outcome, which remains separate from task state. Historical
snapshots do not claim to be the task's current state.

Delegated-task creation uses the gateway's requester name, requester hostname,
and source project. Comments use their own author; a task's recorded hostname
is labeled **Recorded task host**, because it may differ from the commenter's
machine. Missing sender-machine metadata is shown as unavailable. The recipient's
assigned amux identity remains separate from the sender and is included for task
mutations; fetching full task details is optional when the preview suffices.
