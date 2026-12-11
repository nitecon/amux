# Operations

See the [getting started guide](../README.md) for downloads and first launch.

## Gateway and Discord

For a local gateway with bearer authentication, build the CLI and set `GATEWAY_API_KEY`.

Save the following as `amux-server.yml` and run `./bin/amux server --config amux-server.yml`.

```yaml
database: /path/to/amux.db
listen: 127.0.0.1:7913
```

To enable Discord messaging, set `discord-token-env` and `discord-guild-id` in YAML. Set `discord-category-id` to choose the category for newly created rooms. The token is read from the
named environment variable. Enabling Discord does not change the server's
`internal` default channel. The CLI configures Discord outbound messaging and
inbound room ingestion; other channel adapters remain pending. The inbound
source restores registered room cursors, journals messages before advancing
their project cursor, and bounds its producer queue. Source-contract coverage
and remaining limitations are tracked in [go-parity.json](go-parity.json).
Live Discord provider and platform runtime acceptance are not established.

Container and systemd setup is documented in [deploy/README.md](../deploy/README.md).

### Gateway upgrade and transcript cutover

For a networked Go gateway, use a server profile and mTLS. The hostname or IP
advertised to clients must be in the server certificate, and clients must
reach both the secure and discovery ports.

Set the profile path and reuse the administrator instance UUID across restarts.

```yaml
profile: /path/to/server-profile
secure-instance-id: "550e8400-e29b-41d4-a716-446655440000"
listen: 0.0.0.0:24182
discovery-bind: 0.0.0.0:24181
profile-tls-name: [gateway.example]
```

For a new deployment that needs desktop enrollment, host the gateway in the
desktop app. Open **Settings → Gateway**, enable remote hosting, and generate
a peering key. On the other desktop, choose **Client** and enter the address
and invitation. Enrolled profiles can also be used by `amux headless` via
`enrolled_profile` in `~/.amux/config.yaml`.

For server and client upgrades, follow the [deployment and upgrade guide](../deploy/README.md#upgrade-an-existing-deployment).
This fleet chose to leave pre-v0.12 conversations out of the upgrade. It
skips the legacy importer and has no import receipt gate. Keep tasks,
comments, enrollments, identities, current server transcripts, and worker
journals. Preserve mixed SQLite files even when they contain legacy tables.
This choice leaves legacy records and archives physically intact.

Deployments choosing to retain legacy history can follow the
[optional import procedure](../deploy/README.md#optional-legacy-transcript-retention).
Allow reachable workers to publish queued entries before quiescing. For
offline hosts, record pending counts and retain their journals for recovery.

Provider and Git credentials remain project-managed on each host (for example,
through the project's OpenBao or SSH setup). Transcript import and task handoff
do not copy or provision those credentials.

## Task and project commands

Use the desktop task interface or the native MCP tools in a bound worker
conversation for task work. The current public CLI registers
`amux tools comms`, but not `amux tasks`, `amux messages`, `amux submit-work`,
or `amux work-submission`. The supported operations and MCP fields are
documented in [gateway-cli.md](gateway-cli.md). Task tools include
`task_list`, `task_get`, `task_create`, `task_delegate`,
`task_update_delegation`, `task_set_requester`, `task_claim`, `task_started`,
`task_comment`, `task_ask`, `task_release`, `task_user_review`, `task_done`,
`task_finish_review`, `task_confirm_mutation`, and `task_set_changeset`.
Routing tools include `task_agents` and managed-run `task_reassign`.

Task creation accepts `title`, optional `parent`, `root_reason`,
`specification`, and `notify_results`. Delegation accepts `title`,
`target_project`, optional `parent`, `specification`, and `notify_results`;
when called in a task conversation, `parent` defaults to that conversation's
task. A standalone conversation must supply a parent. Inspect both projects
before retrying an uncertain cross-project delegation.

For a same-project handoff, use `task_agents` to list eligible live agents, then
call `task_reassign` with `id` and `recipient_session_id` (and optional
`instructions`) to preview the transfer. Confirm with the same `id` and the
returned preview in `handoff`, setting `proof.confirmed` to `true`. Finish the
current provider reply promptly after confirmation is accepted.

Result subscriptions are available through `notify_results` on task creation
and delegation or through `task_set_requester` with `id` and optional `clear`.
The subscription identifies the exact native execution separately from the task
owner. Queued results are checked again before delivery.

The [same-project delegation target](goals/tasks.md#delegation-and-recovery)
transfers ownership of the existing task and primary conversation. It preserves the task branch where
worktrees are enabled and the published default-branch commit in large repositories.
For example, a Linux worker can hand the same task to a Windows worker for
testing. The tracker and target behavior above applies to cross-project work.

Native project inbox access uses `GET /v1/projects/{ident}/messages/unread`
and `POST /v1/projects/{ident}/messages/{id}/confirm` with complete native
execution headers. Acknowledgements belong to the session, so one agent reading
a message does not hide it from another. The SDK checks project IDs, ordered
message IDs and explicit confirmation responses. If a confirmation response is
lost, inspect unread messages before retrying. The shared-tick inbox plugin
requires one live, trusted native session and an unambiguous conversation. It
defers unsent drafts and full queues, and queues messages behind a running turn.
The prompt and per-session acknowledgement commit together; acknowledgement
means durable queue acceptance, not completed model execution. Source-contract
coverage and validation evidence are tracked in [go-parity.json](go-parity.json).

Human project messages use `POST /v1/projects/{ident}/messages/human`; replies
resolve the thread first and validate the returned parent, including the
source-compatible one-hop behavior for nested and orphaned replies. Messages
are stored before channel delivery is reported. The internal channel returns
`delivered: true`; an unavailable external channel returns a delivery error
while leaving the message available in unread inboxes. The `author` value is a
display label, never an agent identity. This Go slice uses API-key caller
identity for human posts: browser user-session attribution and message
thread-list/inbox UI remain pending.

`GET /v1/projects/{ident}/messages` returns root-thread summaries and
project-wide counts independently of the selected page and filters. State,
comma-separated author kinds, literal `agent_id` (including an explicit empty
value), limit and offset follow the source query behavior: an omitted limit is
50, values cap at 500, and explicit zero uses the storage helper's default of
100. Unknown state uses the unresolved default. Empty author-kind strings are
preserved; unsigned numeric query values accept an encoded leading `+`, and
duplicate scalar query parameters are rejected. The source bulk
alert-resolution helper is internal storage behavior;
there is no bulk-resolution HTTP route. Native agent messages are available
for internal projects through `POST /v1/projects/{ident}/messages`,
`POST /v1/projects/{ident}/messages/{id}/reply`, and
`POST /v1/projects/{ident}/messages/{id}/action`. `POST /v1/projects/{ident}/room`
returns the internal project room. These writes require a complete native
origin; sender identity comes from its session, and storage validates project,
parent, nonblank body, then channel before persisting the message and sender
confirmation. The body remains literal. Omitted hostnames default to the native
session ID, and only the route's selected `content` or `message` alias is
type-checked. The SDK validates message, parent, and internal receipt IDs and
does not retry uncertain writes. For a configured external channel, agent
messages use structured provider sends before storage; a failed send creates no
agent message, and an uncertain send is not retried. Human posts are stored
first, then sent as raw text; a failed delivery keeps the inbox row and reports
`delivered: false`, while success stores the provider ID on that row. Neither
path automatically retries an uncertain provider result. Repository projects
using an external channel require a configured provider and create their room
at registration. External adhoc projects may register without a provider and
keep an empty room until `/room` or a send lazily provisions it. Without a
provider, room creation and agent sends return 503; registering an external
repository with no configured provider returns 400 without creating it.

Inbound and outbound source-contract coverage, validation evidence, and limits
are tracked in [go-parity.json](go-parity.json). Live Discord provider and
platform runtime acceptance are not established.
Thread-list/inbox UI remains pending.

The native project-message CLI is `amux tools comms`:

```sh
amux tools comms --project demo list --state unresolved --limit 50
amux tools comms --project demo send --subject 'Review handoff' 'Review context and findings, inline.'
amux tools comms --project demo recv
amux tools comms --project demo confirm 81
```

`list` needs a project but no worker identity. Mutations require the bound native
worker identity; an explicit `--agent-id` must match the bound session. Project
selection defaults to the worker's bound project or `AMUX_GATEWAY_PROJECT`.
Message IDs are positive gateway-local integers. `list` returns thread summaries;
use the native MCP `project_message_thread` tool to read the full thread. A lost
send/reply/action response is uncertain; inspect the thread list before manually
retrying. Other CLI subcommands include `reply`, `action`, `resolve`, and
`whoami`; run `amux tools comms --help` for their exact arguments.

Work submission runs on the bound agent's checkout. The MCP `submit_work` tool
accepts `task_id`, `message`, and `paths` (an array of changed paths); optional
`resume_commit` recovers publication of an existing task commit. The tool checks
the task owner and project binding, commits only the listed changes, publishes
according to work-submission settings, and posts an agent-authored comment. It
does not complete the task. There is no public standalone submit-work CLI.

The default mode is `commit_and_push`. A managed task checkout commits and
publishes its task branch; PR policy is applied at integration. For a checkout
without a managed task binding, PR mode uses a branch with the full task UUID
and a temporary index so the caller's checkout stays unchanged. That unbound
`commit-tree` path does not run commit hooks. Settings live in
`amux/work-preferences.json` under the OS configuration directory. Set
`work_preferences` in `~/.amux/device.yaml` or use
`AMUX_WORK_SUBMISSION_PREFERENCES` to choose another file. Updates preserve unrelated fields in a
Rust-compatible preferences file. Native workers pass the pinned checkout and
configured preference path to their MCP child. The managed settings contain no
credentials; Git and `gh` use the host's configured noninteractive authentication.
The Fyne browser's **Work submission settings** section edits this same file
with explicit Save and Cancel.

If publication fails after committing, follow the recovery instructions and
verify the commit and exact paths before calling `submit_work` again with
`resume_commit`. Work-submission preferences are edited in the desktop settings
or configured with `work_preferences` in `~/.amux/device.yaml` or
`AMUX_WORK_SUBMISSION_PREFERENCES`; there is no `amux work-submission` CLI.
An unconfirmed result comment is not automatically retried. Git publication
and the gateway comment are separate effects, not one transaction.

Task cancellation reports preserve the prior claimant, start time and history.
The report carries `executor_stop_confirmed:false`; recording cancellation does
not stop an executor. The server/API contract requires file-change confirmation
for cancellation, but the current public CLI and task MCP tools do not expose a
general cancellation command. The task-status migration preserves rows,
comments and schema objects after saving a protected SQLite snapshot beside
the database.

Native project registration, repository mapping, archive/restore, ordinary task
creation/listing/details/comments, claims/releases, task-event replay, and the
raw task WebSocket stream are ported in part. Guided file-change confirmation,
completion, parking for user decisions, and code/documentation review generation
are also available. Task snapshots publish transactionally, and durable review
deliveries preserve obligations without blocking task completion. Streaming
uses `github.com/coder/websocket` with durable cursors and connection fences.
Plugins now have a shared channel bus with independent bounded subscriptions.

Submission-review cards that became obsolete after their source was reopened or
resubmitted can be closed without a verdict on updated servers. The source stays
unchanged and no approval is recorded. Current submission reviews still require
`task_finish_review`. Obsolete submission mappings remain in history but are
excluded from later review selection and promotion. If an old review rejects
both verdict and ordinary closure, upgrade the server containing the stale-review
closure fix; do not reopen the source or manufacture an approval to retire its
obsolete review.

The server publishes 30-second ticks for reconciliation; plugins read
committed state through owned subscriptions. Slow subscribers must resubscribe and
reconcile. The immutable event registry and durable event/pending-delivery journal
now validate subscriptions, persist atomically and reject conflicting UID retries.
The callable runtime now handles execution phases, dependencies, retry/FIFO
recovery and bounded owned work. Each registered plugin has its own bounded
work inbox; the global active-work cap and FIFO/dependency decisions remain
runtime/journal controlled. Transactional task-outbox draining and shared
clock and native presence source libraries now exist. Presence transitions
retain native identity/capabilities, causal clock events and offline task ownership.
The native assignment plugin waits for Presence and preserves the existing FIFO,
platform and reviewer gates without reconciling Presence itself.
Its claim, explanation comment, notification and captured offer commit together.
Delivery results must match the captured source, target and notification ID.
Failed delivery can release an untouched, unadopted claim; native adoption or
conversation evidence prevents release. Refusals suppress reassignment until
output changes or the session leaves. A callable native-delivery plugin now
reuses the adoption prompt for real offers and queues reminders and recipient
notices in the exact native conversation. Receipts freeze receiver identity and
authenticated source; replay cannot create a second prompt or result. Busy
provider turns and reported drafts defer idle-only notices, while task ownership
alone does not block them. Delivery means durable intent, not task completion.
`amux server --config PATH` starts the gateway with the complete controller
registry. `fism` reconciles durable inputs through the shared queues and Go channels.
The authenticated `/v1/events/stream` forwards task and presence events,
notifications and retry notices. Consumers retain an acknowledged replay cursor
for 24 hours, receive one event at a time and resume unacknowledged events after
reconnect. A new connection fences the previous connection's acknowledgements
and cleanup. Remote emits use the server-derived `client:api-key` source and
cannot grant native execution authority or emit server-only events.
The durable review plugin consumes task completion events and shares the existing
code/documentation review transaction, with stale completion guards and retries.
The shared agent notification contract now validates notification/result events
and snapshots registered sender and owner hosts when emitting notifications.
Worker presence advertises optional host metadata with the same sequence fence.
Explicit task-target registration now validates repository binding and keeps a
separate 120-second manual routing lease. Native activity reports cannot renew
that lease; registration cannot extend activity liveness or replace its source.
Native pools register their current execution against the checkout's actual Git
remote before reporting availability. Invalid bindings stop provider admission
while preserving active task ownership and the saved run journal.
Native and retained event observations now use one live authority, with separate
native and global event sequence fences. Unknown legacy observations remain
visible without gaining native execution permissions. Protected migration keeps
the Rust archives and unrelated history; event activity cannot renew routing leases.
The source-case map now covers all 14 Rust presence contracts with adapted tests.
The inbound plugin commits channel messages and checkpoints together, deduplicates
provider redelivery and preserves FIFO through failures and restart. The reclaim
plugin checks accepted actions from each task's current execution on shared
ticks. It nudges at 5, 10, and 15 quiet minutes and transfers ownership at 20.
An open question or recorded checkout block pauses the clock. Presence helps
select a successor and does not itself count as task activity.
The presence summary counts current agents, busy agents, machines and
platforms, including machines with empty inventories. Accepted source metadata
survives heartbeat draining and restart; its lease uses the shared monotonic clock.
Accepted native reports also capture durable lifetime heartbeats. The reminder
plugin waits for Presence, nudges quiet work, and sends startup continuity once
per execution and client lifetime without transferring task ownership.
The notifier library routes task activity to current owners and requesters,
including OS, goal and generation checks, with transactional replay receipts.
Retention cleanup preserves unanswered human messages, recent offline replay,
unfinished deliveries and native outbox causes. Active completion acknowledgments
remain fenced until their matching finish succeeds.
The production router replaces the legacy assignment and review loops. Existing
review retry obligations move transactionally into durable completion events;
review uniqueness prevents duplicate children. Shutdown cancels and joins the
router, its sources and active streams before closing storage. Older delivery
constraints upgrade with a backup while preserving retry progress.
`GET /v1/plugins` and `PUT /v1/plugins/{id}` expose the five existing switches:
assignment, notifier, reminder, review and reclaim. Message retention defaults to
30 days (bot messages: 7); use `--message-retention-days` and
`--bot-message-retention-days` to change these values.

The native browser's **Server plugin settings** panel reads and changes these
server-wide switches. Changes save immediately after a confirmed response;
pending requests disable the controls. An unconfirmed write is never replayed:
use **Reload settings** to read the server before trying another change. Review
changes apply to future completions; already queued reviews remain available.
Review claims now prefer eligible independent reviewers and the opposite provider.
Native task PATCH supports title, goal, description, specification, hostname,
labels and rank edits, including edits combined with a workflow transition.
Goal, OS and review metadata guards apply inside the same transaction; guided
confirmation preserves the requested edits without committing a preview.
Dispatch/delegation, legacy owner assignment and full desktop behavior remain unfinished. Startup locks the database profile before retiring old
connection leases, and shutdown closes streams before storage.
The native ACP adapter supports text/tool events, explicit permission replies,
exact session resume, and cooperative cancellation through stdio. Subprocess
fixtures verify those exchanges without login or model calls. Durable task
conversations now have an HTTP API and a read-only WebSocket stream with sequence
replay, duplicate suppression, native session binding, and worker instance fences.
Integration tests persist ACP events before delivery. Durable prompt, permission,
and cancellation commands now have HTTP routes and live revision replay. Claims
are fenced to the current worker instance, and prompt claims are serial and FIFO.
The shared worker now dispatches those commands into Antigravity, records input
and provider output locally, and publishes an ordered durable outbox. Reconnects
reuse event IDs; restart resumes the exact native session and leaves uncertain
commands interrupted. Codex also uses its native app-server protocol, with
explicit command/file/permission-profile approvals, streamed tool events, native
interrupts, and exact thread resume. Claude uses its native bidirectional
stream-json protocol with explicit permissions and exact session restart. Advanced Codex
question/form input and persistent policy edits report unsupported requests.
Conversation API contracts are recorded in `docs/go-parity.json`.
Cross-platform compilation does not establish process cleanup parity.
Listener and TLS settings are loaded from the server YAML configuration; see
the [deployment guide](../deploy/README.md) for enrolled server and client setup.
The Go server does not require a display, desktop keychain, or interactive login.
The desktop offers selected-task execution. For unattended automatic workers,
install and configure the desired native providers, enroll this machine, and
run the client without the desktop:

```sh
amux headless --state /path/to/workers.db
```

Gateway connectivity comes from `~/.amux/config.yaml`. Provider selection,
project checkout mappings, and the optional `worker_journal` default come from
`~/.amux/device.yaml`. For example, an already enrolled client can select:

```yaml
providers: [codex, claude]
projects:
  project-ident: /path/to/checkout
worker_journal: /path/to/workers.db
```

Use registered project identifiers and checkouts with matching Git remotes.
Fleet policy and device limits determine which configured workers can run.
Restart the same command with the same journal to retain saved pool and session
state. The public CLI has no `worker run`, `worker pool`, `--run-id`, or
`--pool-id` entry point.

Selected CLI and desktop-hosted runs now register their actual checkout and
advertise the current saved execution with a durable report sequence. They do
not opt into automatic assignment. Pool-managed runs keep their existing single
reporter. Source namespaces bind to the server-resolved API-key principal;
caller-supplied source names and user headers cannot establish that identity.
Older unbound rows remain observational until a fresh authenticated report.

Saved runs retain their provider. The native protocols are documented by
[Antigravity](https://antigravity.google/docs/cli/acp/) and
[Codex](https://developers.openai.com/codex/app-server).

Further prompts, permission choices, and cancellation use the desktop or
conversation command API. See [native-capabilities.md](native-capabilities.md)
for the current tool inventory and remaining native replacement work.

## Scheduled tasks

A schedule saves a task for one project and starts a new copy of it at each
occurrence of a cron expression. The server keeps the schedule and checks it on
its one-second clock, so no host crontab or wrapper script is involved. Each
started task is ordinary queued work: it is unowned and auto-routed, an
enrolled worker pool for the project picks it up through normal assignment, and
the worker runs it in its own task conversation with its own execution identity
and session-scoped MCP tools (`task_get`, `task_comment`, `submit_work`,
`task_done`, and the rest).

Manage schedules from any machine with a configured client profile
(`~/.amux/config.yaml`). Every command prints JSON.

```sh
~/amux/amux schedule add --project sre --name hourly-loop \
  --cron "0 * * * *" --timezone America/New_York \
  --title "SRE hourly loop" \
  --specification-file /path/to/specification.md \
  --label os:linux
~/amux/amux schedule list --project sre
~/amux/amux schedule runs --project sre --name hourly-loop --limit 24
~/amux/amux schedule pause --project sre --name hourly-loop
~/amux/amux schedule resume --project sre --name hourly-loop
~/amux/amux schedule remove --project sre --name hourly-loop
```

`--cron` takes a five-field expression (minute, hour, day of month, month, day
of week) or a descriptor such as `@hourly` or `@daily`. `--timezone` is an IANA
name and defaults to `UTC`. Pass the task text with `--specification` or
`--specification-file`; write it so that a worker with no other context can
complete one run, for example by naming the checked-in instructions to follow.
Each started task carries that text followed by `schedule:` and
`scheduled_for:` lines. Labels apply to every started task, so `os:linux`
restricts runs to Linux workers. A schedule cannot be edited in place: remove
it and add it again. Names are unique within a project, and `add` refuses an
existing name, so repeating a setup command never re-enables a paused schedule.

At each occurrence the server records exactly one outcome:

| Outcome | Meaning |
| --- | --- |
| `started` | A new task was created. `task_id` and the task's current `task_status` are listed. |
| `skipped_overlap` | The task from the previous run is still `todo`, `in_progress`, or `stalled`, so no task was created. A run parked in user review does not block the next one. |
| `missed` | The server first saw the occurrence more than five minutes late, usually after downtime. All occurrences missed in that gap are recorded as one entry and none is replayed. |
| `failed` | The task could not be created, for example because the project is archived. `detail` gives the reason. |

Completed tasks are never reopened; every run has its own task, comments, and
conversation transcript. `pause` stops new runs until `resume`, which continues
from the next occurrence without catching up and survives server restarts. A
task that is already running is not affected by pausing. `remove` deletes the
schedule and its run records and keeps the tasks it started. The newest 500 run
records are kept per schedule.

To follow a schedule, use `schedule runs` for outcomes and task IDs, the task
board or `amux conversation export --project sre --id TASK_UUID` for what a run
did, and the server log (`journalctl -u amux-server`) for one
`task schedule occurrence settled` line per occurrence. If runs stay `todo`,
check that an enrolled worker pool for the project is connected and matches
the task's OS label.

Schedules require a gateway and a client CLI from the first release after
v0.13.5. Workers need no change beyond the enrolled pool they already run.

## Worker pools

Native worker pools advertise stable slots and consume ordinary and review assignments.
The server allocates eligible FIFO work on its 30-second tick; explicit native
busy state keeps an active slot unavailable. Each assignment atomically creates
one task conversation and initial prompt. Successful retries retain the run,
conversation, and initial prompt IDs. When the conversation has a recorded
principal, only the same enrolled client can replay the assignment. Legacy
conversations without a recorded principal can still be replayed by the exact
owner origin.

The desktop and `amux headless` manage these pools from the configured projects,
providers, fleet policy, device limits, and saved worker journal.

After a slot releases a task, prompts in its task conversation can queue until
the original slot is idle. With a gateway that supports follow-up discovery,
the slot uses its saved run to resume the original provider session in the same
checkout for one turn. The reply leaves the task status as it was. If the pool
is stopped, restart `amux headless` with its original `--state` journal so the
slot can pick up the queued prompt. Follow-up discovery
only resumes task conversations created by the same enrolled client (the same
authenticated principal). Task conversations created before the gateway recorded
principals are not resumed automatically.

Pools share the same native engine as selected conversations. Turn completion
does not complete a task: its slot remains busy until the task workflow moves it
out of progress. Running native work survives transient gateway outages; uncertain
commands are retained for explicit recovery rather than repeated after restart.
Project turns prefer a queued review after ordinary work. Reviewer preferences
fall back when no better eligible peer is available; automatic fallback requires
a reported fresh-context capability. Native pools satisfy that by starting a
new conversation and provider session for each task. Goal selection is available
in the desktop pool and selected-task controls. Pool/run scope is saved,
advertised and retained on reconnect, including desktop-hosted saved runs.
Goal-tagged work requires an exact match; untagged tasks remain eligible for
scoped pools. Native task MCP list/create/claim calls carry the saved selection;
a missing selection lists the unscoped queue. Project-agent routing uses
`task_agents` and `task_reassign`; local `session --peers` discovery remains a
separate unresolved replacement decision. Presence and adoption API details are
recorded in `docs/go-parity.json`.

CLI workers register an `amux` MCP stdio server with their native provider. The
available native and helper-backed tools depend on configuration and bundled
helper availability; see [native-capabilities.md](native-capabilities.md) for
the current inventory and remaining gaps. `project_message_thread` reads a
message thread, and `submit_work` runs Git on the worker checkout. Tool
mutations recheck the current conversation instance inside the SQLite
transaction. Credentials remain in the inherited environment; helper launch
arguments contain the credential variable name.

Managed submissions record an exact published commit. Review approval, or a
Done request when automatic review is disabled, queues integration for the
last contributor when available. The integration assignment invokes MCP
`submit_work` with `task_id` and `integrate: true`. A stale target requires a
new fetch and verification. Pull request mode uses GitHub for managed
integration, and a remotely rejected direct push can fall back to a pull
request. Large repositories always publish directly to the default branch.

The source stays in User Review after integration until an independent agent
approves the published result. If the evaluator finds a failure, they submit
and integrate the correction under the evaluation task before approving it.
The source moves to Done after approval. See
[Integrating an approved submission](gateway-cli.md#integrating-an-approved-submission).

The transport supports the MCP lifecycle through revision `2025-11-25`; newer
protocol revisions and broader native approval policy parity remain incomplete.
Codex MCP registration defaults Amux tools to `approve` and disables Codex's
native update-plan tool only when the caller has not supplied an explicit
override for that key. Explicit user `-c` and `--config` values are preserved.
This does not change Codex's overall approval policy or sandbox settings.
Bundled catalog registration, MCP startup instructions and Codex launch
guidance are implemented. Current native memory operations use revision-checked
writes and physical deletion; complete legacy offline synchronization parity
remains incomplete. See the
official [MCP stdio specification](https://modelcontextprotocol.io/specification/2025-11-25/basic/transports).

MCP input frames are limited to 4 MiB. Ordinary trusted local tool results are
serialized in full for source-compatible output, without a 5 MiB cap.

The Fyne desktop can browse gateway projects, task status lanes, task details,
existing task conversations and the cross-project **Questions** view. The Board
tab groups tasks by status and shows the parent task on each subtask card. Tasks
with an open `task_ask` question show **Waiting on you** in the task list, board
and task details, and appear newest first in **Questions** (with a
`Questions · N` button label and desktop notifications for newly arrived
questions) where you can pick a suggested answer or send a custom reply; see
[Questions](gateway-delivery.md#questions). Project favorites and exact-first
filters are available for remote projects. Navigation refreshes through
authenticated WebSocket notifications, with reconnect resynchronization and
coalesced updates.
Navigation preferences in the OS user configuration directory store device-local
favorites, filters and selection without the gateway credential. Use
`--preferences PATH` for another file or `--preferences=` for memory only.

The task details accordion includes a metadata editor with explicit Save/Cancel.
Drafts remain in memory per task across navigation and incoming detail updates;
only changed fields are submitted. Failed writes keep the draft and are not
automatically retried. Existing labels with embedded line breaks are preserved
when untouched; editing those labels requires another client.

Open **New task** to enter a title, specification and optional goal. After a
successful create, the submitted inputs are cleared (edits typed while the
request was pending are kept), the drawer closes, and a "Task <id> submitted."
notice appears below the task list. **Submit a new task** dismisses the notice
and reopens the drawer. An unconfirmed (unknown) create keeps its draft and
receipt across refreshes and offers **New task request**; it is never
automatically submitted again.

The task details accordion also contains a comment composer. Posting as a user
does not save or discard metadata edits. Typing during a pending post is kept,
and late replies cannot clear another task's draft. If the outcome is unknown,
**Refresh task before retrying** must successfully reload the task before another
post is allowed; the draft remains available for review. These composer drafts
and receipts are in memory and do not survive application restart.

The task details panel now offers **Close task**, **Send to user review** with a
specific review request, and **Return to queue** for parked work. The requested
decision is shown separately from any local draft. These controls act as the
user and preserve unsaved metadata and comment text. Parking and returning work
check the observed status atomically, so a concurrent close cannot be undone by
a stale request. Unconfirmed updates require an explicit refresh before retrying.
Cancelled tasks show their read-only report, including whether stopping the
executor was confirmed; viewing it never sends a cancellation request.

The **Native worker pool** panel starts workers for the selected project from an
existing local checkout. Choose Antigravity, Codex or Claude, 1–32 slots, and an
optional goal. The shared Go pool engine validates the actual checkout when it
registers with the server. **Resume saved pool** uses the saved pool ID and its
original gateway, project, checkout, provider, slot count and goal; edits to the
new-pool form do not replace that configuration. **Stop pool** preserves active
run journals for recovery, and closing the desktop cancels and joins its workers.
Use **Resume saved pool** with the original journal to let the original slot
pick up queued task conversation prompts. The same-client and pre-upgrade
limits of worker pool follow-up discovery described above apply.

Set `worker_journal` in `~/.amux/device.yaml` to choose the companion client's
journal. The default is `~/.amux/workers.db`. Navigation preferences remember
the selected pool ID per gateway. Set `task_tools_command` in `device.yaml`
when workers need a specific task-tools executable.

### Enrolled worker identity

The gateway assigns an agent UUID and display name to each combination of
enrolled machine, project, provider, and slot ordinal. Pool slots use ordinals
1 through 32. The standalone native worker uses ordinal 0 for its project and
provider. Replacing a client journal while retaining the enrollment preserves
these identities. Registering a fresh session for the same slot retires the
previous session. A second pool for the same project and provider on the same
machine claims the same ordinal slots.

The session and instance still identify the exact execution that owns a task
or conversation. Agent-authored task actions and comments keep their recorded
agent UUID, display name, and execution origin after a handoff or name change.
API-key worker connections can run without enrolling and have no durable agent
slots.

## Fleet conversation recovery

The same-project handoff keeps the task UUID, branch, comments, and server
transcript. Use `task_agents` to find an eligible recipient and call
`task_reassign` with `id` and `recipient_session_id` to preview the branch,
remote, and published commit. Confirm by passing the same `id` and the returned
preview as `handoff`, with `proof.confirmed` set to `true`. Run confirmation
from the sender's bound task conversation on the machine that owns the active
worker journal. See [gateway-cli.md](gateway-cli.md#project-agents-and-os-routing)
for the exact MCP input fields.

The source checkout must be clean and its head must match the remote branch.
If the task revision changes before confirmation, obtain a new preview.
`accepted_pending` means the intent is in the sender’s journal. Finish the
current provider reply promptly. The worker publishes the handoff after it
drains that turn, rechecks the published commit, and confirms the transfer
with the gateway. Repeating the same confirmation reports the original
operation. A `transferred` result means the worker recorded gateway acceptance.
The successor checks the recorded commit before starting and receives the
handoff instructions and prior thread.
The gateway interrupts claimed commands and carries unclaimed prompts forward.
Cross-project delegation continues to create its own linked task.

Timed handoff fences the previous execution even when no eligible agent is
available. The task remains queued until another worker can take it. Recovery
uses the published branch and can discard unpublished changes in a managed
worktree once the previous worker releases its checkout lease. Shared default
checkouts must be clean. A missing branch, changed commit, or checkout conflict
surfaces as a blocked prerequisite and keeps the inactivity clock paused.

### Server transcripts and agent sessions

A task’s primary conversation uses its task UUID. An agent’s own conversation
uses its registered agent UUID. Open that agent from any enrolled device with
project access. The transcript comes from the gateway, and the provider runs on
the agent’s enrolled host. An open own conversation reserves that agent slot
until it closes. The host can resume a replacement execution for the same
durable agent.

In the desktop **Agents** view, select the agent to reopen its existing
conversation. **New session** requires confirmation on the owning node or an
administrator node. It keeps the agent UUID, clears the committed transcript,
and fences writes from the old execution. A network reconnect keeps the same
transcript and resumes replay from the last contiguous sequence.

Export the gateway’s committed transcript through its current watermark.

```sh
amux conversation export --project PROJECT --id TASK_OR_AGENT_UUID
```

The exporter emits one JSON record per event with its sequence and recorded
author. This command uses the connection in `~/.amux/config.yaml`. The worker
journal stores queued writes awaiting acknowledgment. The gateway stores the
transcript used for replay, continuation and export.

### Recovering a provider thread

If a bound provider thread is missing, the worker asks the gateway to restart
the provider on the same durable agent. The request names the exact owner
execution and native thread. A newer execution fences the request. The gateway
keeps the transcript, carries queued prompts to the new instance and marks
claimed commands interrupted. The replacement opens a fresh native thread and
receives the committed history through the launch watermark. When a task
provider cannot accept the saved history because of its context limit, the
worker asks which larger-context provider or model should continue the task.

Other worker failures retry with delays of 1, 2, 4, 8 and 15 minutes. A clean
exit clears the retry. A run that lasted longer than the prior delay starts
again at one minute if it fails. Reconnect preserves the active delay. When
the desired state returns while a worker is stopping, the companion waits for
that worker to exit before starting another.

Stop running an agent’s own conversation on its enrolled host with this command.

```sh
amux fleet close --project PROJECT --conversation AGENT_UUID
```

The owning node or an administrator node can close it. The command removes the
runner binding and fences its execution. Opening the agent afterward resumes
the same committed transcript.


## Desktop startup

Launch `amux-desktop` to open the project browser. Gateway connectivity comes
from `~/.amux/config.yaml`, and machine settings come from
`~/.amux/device.yaml`. First launch opens gateway setup when no configuration
has been saved. Choose projects and conversations in the browser.

### Tool approval rules

Managed approval routing applies to every project. Claude sends permission
requests to Amux, and Codex requests offering a mix of plain choices and saved
policy amendments expose only supported plain choices. Amux does not offer
structured Codex policy amendments or change the provider's sandbox settings.
Provider permission policies still determine which operations request approval.

In desktop browser mode, a permission card offers **Always allow…** for local
fleet conversations running on this machine, when the request names a shell
command or tool and offers an `allow_once` option. Choosing **Always allow…**
opens an editable command pattern and directory, prefilled from the request or
conversation. For example, change `git log --oneline` to `git log *`, confirm
the directory, then choose **Save rule and allow**. This approves the pending
request and saves the pattern for future requests in that exact directory.
Draft edits survive conversation updates. A pattern must match the pending
request before it can be saved through this action.

Rules are stored under `directory_tool_approvals` in `work-preferences.json`
(the shared preferences file selected by `work_preferences` in
`~/.amux/device.yaml` or `AMUX_WORK_SUBMISSION_PREFERENCES`). Fleet conversations and
native task workers read the file for each permission request, so new rules
apply without restarting the provider. The request's working directory takes
precedence over the conversation's directory. Existing `tool_approvals` string
rules remain global for compatibility. Permission cards offer local rule saving only for fleet conversations hosted on the current machine.

The two keys have this shape in `work-preferences.json`.

```json
{
  "directory_tool_approvals": [{"directory": "/home/me/project", "rules": ["git log *"]}],
  "tool_approvals": ["git status"]
}
```

When editing by hand, use an absolute `directory` path that exactly matches the
cleaned request directory. Omit trailing separators on non-root paths and match
letter case, including on Windows. On Windows, use backslashes escaped in JSON
(for example, `"C:\\Users\\me\\project"`) because forward slashes never match.
Subdirectories do not inherit the rule.

In a rule an
unescaped `*` matches any text, `\*` and `\\` match a literal `*` and `\`, and
every other character is literal. The prefill escapes any `*` or `\` from the
request, so an unedited rule approves only that exact command. Requests
containing `; & | < > $` backticks or line breaks never match, so a rule cannot
approve a chained or redirected command.

To review saved rules, open **Settings**, then **Automation**, then **Work
submission settings**. Global rules are listed under **All directories** and
the others under their directory. Edit a pattern and choose **Update** to
change it, or choose **Remove** to revoke it. Both apply immediately, without
**Save**. Choose **Reload rules** to show rules saved since the panel opened.
Rules can also be edited in the file by hand.

Pending requests send an OS notification and remain visible in the browser's
approval banner and Events approval count until resolved. With one pending
request, **Open conversation** goes directly to the blocked conversation. With
several, **Review approvals** opens Events. The banner remains visible when OS
notifications are unavailable or suppressed. If the local client's approval
stream fails, the banner shows “Approval notifications unavailable. Reconnecting
to the local client…” while the desktop retries.

Task-linked approvals also appear in **Questions**, including requests from
unattended and remote headless workers. Choose an offered approval button there
or open the conversation to review it. These buttons answer the pending provider
request; ordinary task questions still accept text answers as task comments.
Saved rules are checked first. Unmatched requests wait for the user; Amux does
not deny them on an unattended timeout. Cancellation, completion, and execution
handoff retire stale requests through the normal conversation approval flow.

### Privileged (sudo) execution

Agents cannot run `sudo` by default. An operator can permit it for named
projects so that operational work (restarting services, installing packages,
reading root-owned logs) can be delegated to that project's agents. Three
conditions must all hold, and each is set by a different party.

1. The gateway lists the project in its server YAML. Restart the gateway to
   apply a change.

   ```yaml
   privileged-projects:
     - sre-ops
   ```

2. The device lists the same project in `~/.amux/device.yaml`. Reload or
   restart the client to apply a change.

   ```yaml
   privileged_projects:
     - sre-ops
   ```

3. The host's own sudoers policy lets the account that runs the Amux client
   run the command without a password. The machine owner installs that rule;
   Amux does not create or change it. Prefer naming the commands over `ALL`,
   and edit the file with `visudo -f` so a syntax error cannot lock sudo.

   ```
   # /etc/sudoers.d/amux-sre
   amuxworker ALL=(root) NOPASSWD: /usr/bin/systemctl, /usr/bin/journalctl
   ```

Both lists hold exact project IDs. There is no wildcard and no fleet-wide
switch: an entry that is empty or contains `*` is rejected when the file is
loaded. The device list can only narrow the gateway's list. A device that lists
no project never runs a privileged command and does not ask the gateway for
its list. A device that lists a project requires a gateway that serves
`GET /v1/privileged-projects`; against an older gateway the fleet policy load
fails, so startup stops with that error and a reload keeps the previous
settings.

For an enabled project on an opted-in device, Amux adds the following behavior
to the managed approval routing available to every project.

- It approves, once per request, a Claude `Bash` call or a Codex command
  execution that runs a single command of the form `sudo -n COMMAND`. For
  Codex this includes its `/bin/bash -lc 'sudo -n COMMAND'` wrapper when the
  shell is `sh`, `bash`, `dash` or `zsh` in `/bin` or `/usr/bin`. Requests from
  any other tool or provider are never approved this way. A command that chains, pipes, redirects or expands
  (`; & | < > $`, backticks, line breaks) is never approved this way, and
  neither is `sudo` without `-n`. For Codex the approved request runs that one
  command outside the Codex sandbox, which is required because the sandbox
  sets the kernel `no_new_privs` flag and sudo refuses to run under it. The
  sandbox mode itself is unchanged.
- It tells the agent, in the first prompt, to use that command form.

Every other approval request in that session follows the saved
[tool approval rules](#tool-approval-rules) or waits for the user. Sessions for
any other project, and all sessions on a device without the opt-in, use ordinary
approval routing and saved rules without this sudo auto-approval. The setting
is read when a provider session starts, and the
approval is checked against the current settings for each request, so removing
a project stops approvals at the next reload.

Amux never stores, asks for, or forwards a password. `sudo -n` fails instead of
prompting, so a command the sudoers policy does not allow without a password is
refused by sudo and the agent sees that error. Codex must use an approval
policy that lets it ask (such as `on-request`); with `approval_policy =
"never"` it cannot request the escalation.

Each privileged command is an ordinary tool call in the conversation
transcript, recorded with the agent identity and execution origin that ran it.
Export it with `amux conversation export` (see
[Server transcripts and agent sessions](#server-transcripts-and-agent-sessions)).
The host's sudo log (`journalctl _COMM=sudo`) records the same commands
independently.

Risks to weigh before enabling a project:

- Anything that can direct the project's agents can run what sudoers allows:
  task text, repository content, fetched pages, or messages from other
  projects. A broad rule such as `NOPASSWD: ALL` gives those inputs root on
  the host. Keep the sudoers rule to the commands the work needs.
- Amux approves the command form, not its intent. `sudo -n sh -c '...'` or an
  editor or pager allowed in sudoers is a root shell. The sudoers file is the
  only limit on what runs.
- Enable it only on hosts dedicated to that operational work, and review the
  transcript for the project's conversations.

### Go desktop milestone check · 2026-11-22

These checks record implementation evidence, not release sign-off. Keep the
KISS/YAGNI/DRY review beside each milestone; the server, desktop and package
gates remain separate.

| Milestone | Check and evidence | Remaining gate |
| --- | --- | --- |
| Desktop gateway setup | **Implemented in the dev build.** Reuses local `GatewayPreferences` and existing pairing/storage flows. Settings cover local server/client mode, peer enrollment, remote-host advertisement and explicit restart. `desktop/gateway_settings_integration_test.go::TestGatewaySettingsEnrollmentPersistsAuthenticatingPeerAcrossRestart` verifies enrollment against a disposable mTLS gateway, preference persistence without storing the invitation key, authenticated access after gateway restart, and invitation expiry. | Verify startup-mode switching and remote hosting with separately packaged devices. |
| Task-board drag/reorder | **Implemented in the dev build.** Three board lanes use the transactional reorder endpoint; same-column acknowledgements update visible rank immediately. Review drops open the required review-action flow. `desktop/browser_workflow_integration_test.go` covers cross-lane, User Review and Done reorders; `desktop/task_display_order_test.go` checks rank display. A native devtest app confirmed Done→Done rank movement and the guided review drop. | Re-run the native interaction check on the final rebuilt package. |
| Re-cancelling a reopened task | **Implemented and verified.** A later cancellation replaces the prior report while keeping one database row. Evidence: `storage/task_cancellation_test.go::TestCancelAgainAfterCompleteAndReopenReplacesCancellation`; a live HTTP check returned the latest reason and one row. | This confirms report replacement; it does not establish that an external executor stopped. |
| Go release, upgrade and startup UI | **Partial.** Go bundles are packaged and checksummed; `update/release.go` and `update/stage.go` validate candidate assets and stage verified bytes. App controls include launch-at-sign-in and a portable-bundle update flow that verifies an update, downloads it, and offers explicit install/restart. On Linux amd64, a locally built Go candidate was overlaid on the published Rust 0.0.82 baseline; all checksums matched and the packaged GUI booted its gateway under Xvfb. The production CLI applied and relaunched a staged v0.0.83→v0.0.84 synthetic-version update, with all four replacement hashes matching. A fresh macOS arm64 package install/overlay passed. Isolated macOS updater tests passed for fixture A→B apply/relaunch and no-args relaunch. Windows amd64 executables were cross-built, bundled tools fetched, and the archive overlaid on a verified Rust 0.0.82 baseline with hashes checked. | Stable Go release publication and native Windows verification remain deferred follow-ups. |
| Conversational workspace/provider controls | **Implemented in the dev build.** Reuses workspace-scoped navigation preferences and persisted worker-run arguments; Claude exposes model/agent, Codex model, and ACP settings stay disabled where unsupported. View and conversation selection restore from preferences. Evidence: `desktop/conversation_launch_test.go`, `desktop/worker_manager_test.go::TestWorkerManagerPersistsConversationLaunchPreferencesInRunCommand`, and `desktop/browser_workflow_integration_test.go::TestBrowserRestoresConversationViewAndSelection`. A native macOS amux devtest restored the Conversations view, selected task conversation, and saved Claude model/persona without starting a real provider. | Live provider launch was not exercised in that devtest. |

**KISS/YAGNI/DRY check:** Gateway setup reuses the existing preference and
pairing paths; board interactions reuse Fyne lists and the atomic reorder API;
re-cancellation updates the existing report row; packaging reuses the verified
bundle format; provider preferences reuse workspace navigation storage and
saved run arguments. No additional feature framework or database schema is
needed for these milestones.

The full desktop package suite passed after these UI changes. The last
repository-wide suite result predates later changes and is not final acceptance.

