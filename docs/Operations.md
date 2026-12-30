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
This fleet chose to leave pre-v0.12 conversations out of the upgrade. Keep tasks,
comments, enrollments, identities, current server transcripts, and worker
journals. Preserve mixed SQLite files even when they contain legacy tables.
This choice leaves legacy records and archives physically intact.

Allow reachable workers to publish queued entries before quiescing. For
offline hosts, record pending counts and retain their journals for recovery.

Provider and Git credentials remain project-managed on each host (for example,
through the project's OpenBao or SSH setup). Transcript import and task handoff
do not copy or provision those credentials.

## Task and project commands

The person at an enrolled device uses the desktop task interface or
`amux tasks`; a bound worker conversation uses the native MCP tools, and
`amux tasks` refuses to run inside one. The current public CLI registers
`amux tasks` and `amux tools comms`, but not `amux messages`,
`amux submit-work`, or `amux work-submission`. The supported operations and MCP fields are
documented in [gateway-cli.md](gateway-cli.md). Task tools include
`task_list`, `task_get`, `task_create`, `task_delegate`,
`task_update_delegation`, `task_set_requester`, `task_claim`, `task_started`,
`task_comment`, `task_ask`, `task_ci_wait`, `task_release`, `task_user_review`, `task_done`,
`complete_work`, `task_confirm_mutation`, and `task_set_changeset`.
Routing tools include `task_agents` and managed-run `task_reassign`.

Any registered agent of a project, chat agents included, may call
`task_comment` on any task of that project. When the task is in progress under
another agent, the gateway also queues the comment as a prompt in that agent's
task conversation: a running agent receives it during its turn and a parked
agent is hosted again to read it. The same prompt delivery applies to human
comments and gateway comments that mirror delegation comments or contract
updates on in-progress or stalled tasks. `task_comment` accepts an optional
`reopen`
boolean. Set it when the comment reports a problem the task's agent must fix:
a done task returns to the queue reserved for the agent that finished it, which
is started again with its history. On a task that is not done, `reopen` is an
ordinary comment. A cancelled task, or a done task with no owner, returns an
error.

Task creation accepts `title`, optional `parent`, `root_reason`,
`specification`, and `notify_results`. Delegation accepts `title`,
`target_project`, optional `parent`, `specification`, and `notify_results`;
when called in a task conversation, `parent` defaults to that conversation's
task. A standalone conversation must supply a parent. Inspect both projects
before retrying an uncertain cross-project delegation.

For a same-project handoff, use `task_agents` to list the project's machines
with their OS, providers, rank, task agent limit, running task agents, free
capacity and checkout, then
call `task_reassign` with `id`, `machine_id`, and `provider` (and optional
`instructions`) to preview the transfer. Confirm with the same `id` and the
returned preview in `handoff`, setting `proof.confirmed` to `true`. Finish the
current provider reply promptly after confirmation is accepted.

Desktop assignment and exact task creation use the same machine and provider
target. The gateway queues the task for that pool. The pool's idle
slot adopts the task as a fresh task agent. Chat agents do not offer task
capacity. The desktop composer sets the gateway task-create request's `routing`
field to mode `machine` with a `target` containing `machine_id` and `provider`
when the user selects a machine and provider.

Result subscriptions are available through `notify_results` on task creation
and delegation or through `task_set_requester` with `id` and optional `clear`.
The subscription identifies the exact native execution separately from the task
owner. Queued results are checked again before delivery.

The [same-project delegation target](goals/tasks.md#delegation-and-recovery)
transfers ownership of the existing task and primary conversation. It preserves the task branch where
worktrees are enabled. In a large repository the successor starts in the existing
main checkout, fetches origin, and inspects the published handoff commit named
in its startup instructions.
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
# From a registered project checkout or managed task worktree; no worker needed.
amux tools comms list --state unresolved --limit 50
# From any directory, select the project explicitly.
amux tools comms --project demo list --state unresolved --limit 50
# Inside a bound Amux worker.
amux tools comms send --subject 'Review handoff' 'Review context and findings, inline.'
amux tools comms recv
amux tools comms confirm 81
```

Project selection uses, in order: an explicit `comms --project ID`; the bound
worker's `AMUX_GATEWAY_PROJECT`; the Amux-owned checkout containing the working
directory (a managed task worktree, a checkout listed under `projects` in the
device settings, or a checkout bound by the running client). If none of these
sources supplies a project, `list`, `recv`, and all write commands fail and name
the project selection options. `whoami` can report an unresolved project or a
missing worker binding without contacting the gateway.

`list` needs a resolved
project but no worker identity, so it also runs from an Amux-owned checkout in a
plain terminal. `recv` and every write (`send`, `reply`, `action`, `confirm`,
`resolve`) require the bound native worker identity; checkout resolution never
substitutes for it. An explicit `--agent-id` must match the bound session, and
a `--project` that differs from the worker's bound project is rejected.
Message IDs are positive gateway-local integers. `list` returns thread summaries;
use the native MCP `project_message_thread` tool to read the full thread. A lost
send/reply/action response is uncertain; inspect the thread list before manually
retrying. Other CLI subcommands include `reply`, `action`, `resolve`, and
`whoami`; run `amux tools comms --help` for their exact arguments.

An agent finishes file-changing work itself: it commits without attribution
lines, brings the commit onto the project's latest default branch and pushes
it. Where the project has CI the machine can see, it first calls the MCP
`task_ci_wait` tool with the task `id` and integer `minutes` (0–60), then blocks
on the run, for example `gh run watch <run-id> --exit-status`, until the pushed
commit is green; otherwise it runs the project's tests. It then calls the MCP
`complete_work` tool with `commit` (the full hash) and optionally `id`. The
tool checks that the caller owns the task, records a `Work completed: <hash>`
comment and moves the task from In Progress to Done. Reviews and follow-up
tasks check out that recorded commit. A task that changed no files is finished
with `task_done` and a null changeset.

The task branch prefix and tool approvals live in
`amux/work-preferences.json` under the OS configuration directory. Set
`work_preferences` in `~/.amux/device.yaml` or use
`AMUX_WORK_SUBMISSION_PREFERENCES` to choose another file. The Fyne browser's
**Work submission settings** section edits this same file with explicit Save
and Cancel.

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
Assignment ranks and caps machines on the gateway. **Settings > Automation >
Machines** saves one ordered list of hostnames, each with a "Max task agents"
limit from 1 to 1000; the gateway stores it under the `machines.task_agents`
setting (`GET` and `PUT /v1/machines`). The first machine is preferred. A
machine that is not in the list ranks after every listed machine and uses the
default limit of 50. A machine receives no new task while the tasks its task
agents work on, across all projects, have reached its limit; chat agents and
tasks that wait on a user answer are not counted. A task waits for a
better-ranked machine while that machine is below its limit and has a live task
session that may take the task, even when that session is busy at that moment.
A machine lowers its own limit with
`PUT /v1/machines/{hostname}/task-agent-limit`, for example when a provider
refuses more concurrent sessions; this route never raises a limit.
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
When a task becomes done or cancelled, queued receipt-linked gateway notices are
interrupted. When an active claim ends, its queued adoption prompt is rejected
before the run mapping is removed, including adoption without an assignment offer.
Claimed commands and user prompts retain their state; later follow-ups and valid
reopened work remain eligible.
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
started task is ordinary queued work: it is unowned and, unless the schedule
names a hostname, auto-routed across the project's eligible machines. A
schedule with a hostname starts tasks that only that machine takes (see
`--hostname` below). An enrolled worker pool for the project picks the task up
through normal assignment, and
the worker runs it in its own task conversation with its own execution identity
and session-scoped MCP tools (`task_get`, `task_comment`, `complete_work`,
`task_done`, and the rest).

Manage schedules from any machine with a configured client profile
(`~/.amux/config.yaml`). Every command prints JSON.

```sh
amux schedule add --project sre --name hourly-loop \
  --cron "0 * * * *" --timezone America/New_York \
  --title "SRE hourly loop" \
  --specification-file /path/to/specification.md \
  --label os:linux --hostname build-box
amux schedule list --project sre
amux schedule update --project sre --name hourly-loop \
  --cron "30 * * * *" --specification-file /path/to/specification.md
amux schedule runs --project sre --name hourly-loop --limit 24
amux schedule pause --project sre --name hourly-loop
amux schedule resume --project sre --name hourly-loop
amux schedule remove --project sre --name hourly-loop
```

`--cron` takes a five-field expression (minute, hour, day of month, month, day
of week) or a descriptor such as `@hourly` or `@daily`. `--timezone` is an IANA
name and defaults to `UTC`. Pass the task text with `--specification` or
`--specification-file`; write it so that a worker with no other context can
complete one run, for example by naming the checked-in instructions to follow.
Each started task carries that text followed by `schedule:` and
`scheduled_for:` lines. Labels apply to every started task, so `os:linux`
restricts runs to Linux workers. Names are unique within a project, and `add`
refuses an existing name, so repeating a setup command never re-enables a
paused schedule.

`update` changes a schedule in place and keeps its run records. It requires
`--project`, `--name` and at least one edit flag, and changes only the edit
flags given; every field left out keeps its saved value. The edit flags are
`--cron`,
`--timezone`, `--title`, `--specification` or `--specification-file`, `--label`
(the given labels replace the saved set, and `--label ""` alone removes every
label) and `--hostname`. The name cannot
change. The same validation as `add` applies, and a rejected update changes
nothing. A new cron expression or timezone moves an enabled schedule to the
next occurrence of the new timing; a paused schedule stays paused and resumes
on the new timing. An update applies from the next started task: tasks already
started and recorded runs are untouched.

`--hostname` names the one machine whose task agents may take the tasks a
schedule starts, with any provider enrolled there. Use the hostname that
`task_agents` and the machine settings show; case is ignored. Without it, any
eligible machine takes the task. OS labels still apply. An explicit assignment
or hand-off of such a task to another machine is refused, and a task that
returns to the queue stays on its machine. If the named machine is
not connected at an occurrence, the run is still `started`: the task waits in
`todo` for that machine and shows which machine it waits for. It stays queued,
also after the machine reconnects, until a task agent on that hostname can take
it: the agent must be idle, the machine must have a free task agent slot, and
its OS must meet the task's labels. It never goes to another machine, and while it waits the
following occurrences are recorded as `skipped_overlap`. Give different
schedules in one project different hostnames to run different work on
different machines. `--hostname ""` on `update` returns a schedule to any
machine.

The desktop shows the same definition. Each schedule above the task board opens
an editor for its cron expression, timezone, machine, title, labels and task
text, with Save schedule and Pause or Resume. The Machine field lists the
project's machines; choose Any machine, or clear the field, to return the
schedule to any machine. A task that a schedule started shows that editor above
its run list. The Labels field holds one label per line; inside a label it
shows a line break as `\n`, a carriage return as `\r` and a backslash as `\\`,
and reads them back the same way. Type a backslash twice in a label that needs
one: a single backslash followed by `n` or `r` is read as the line break or
carriage return.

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
the task's OS label and, when the schedule names one, its hostname.

Schedules require both the gateway and the client CLI to run v0.13.6 or later.
Editing a schedule in place and `--hostname` require a supporting build on the
gateway and on whichever surface makes the edit: the client CLI, the desktop,
or the host of the bound MCP `task_schedule` tool. Each sends its change to the
gateway on its own, so the others need no upgrade. The planned first release
with this support is v0.18.14, the release after v0.18.13.
Workers need no change beyond the enrolled pool they already run.

## Worker pools

Native worker pools consume ordinary and review assignments. A slot runs one
task agent, and a pool has no fixed number of slots. It always keeps one idle
slot advertising a session that no task has used. When the server assigns that
session a task, the pool adds another idle slot at once, so it runs any number
of task agents side by side. When a run ends its slot is removed, unless it is
the only idle one, in which case it continues with a new session. Every task
therefore starts on a new agent with a clean session. The gateway bounds how
many run at once: it stops assigning to a machine at its task agent limit.
The server allocates eligible FIFO work on its 30-second tick; explicit native
busy state keeps an active slot unavailable. Each assignment atomically creates
one task conversation and initial prompt. Successful retries retain the run,
conversation, and initial prompt IDs. When the conversation has a recorded
principal, only the same enrolled client can replay the assignment. Legacy
conversations without a recorded principal can still be replayed by the exact
owner origin.

A provider that fails to start or stops is retried by its own slot after a
growing delay, and the pool's other task agents keep running. When the provider
reports that the account already runs too many concurrent sessions, the task
returns to the queue and the machine asks for a lower task agent limit.

The desktop and `amux headless` manage these pools from the configured projects,
providers, fleet policy, device limits, and saved worker journal.

A task agent keeps its identity and session for the life of its task. While the
task waits for an answer from the user it holds no slot. When the answer
arrives, or a prompt is queued in the task conversation, the idle slot of the
same pool takes over that agent's session and uses its saved run to resume the
original provider session in the same checkout. A follow-up prompt runs for one
turn and leaves the task status as it was. A task returned to the queue from
user review, by a user reply or **Return to queue**, is reserved for the task
agent that ran it while its pool still reports task slots: the idle slot takes
over that agent's session, receives the assignment, and resumes the same
provider session and checkout. When the pool is gone the task is queued for a
new task agent. The pool adds a new idle slot whenever its idle slot takes
over an agent, so resumed work never waits for running tasks. If the pool is
stopped, restart `amux headless` with its original
`--state` journal so a slot can pick up the queued prompt. Follow-up discovery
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
message thread. Tool
mutations recheck the current conversation instance inside the SQLite
transaction. Credentials remain in the inherited environment; helper launch
arguments contain the credential variable name.

An agent commits and pushes its own work and then calls MCP `complete_work`
with the commit hash. The task stays In Progress until that call and then moves
to Done. See [Finishing work](gateway-cli.md#finishing-work).

The transport supports the MCP lifecycle through revision `2025-11-25`; newer
protocol revisions and broader native approval policy parity remain incomplete.
Codex MCP registration defaults Amux tools to `approve` and disables Codex's
native update-plan tool only when the caller has not supplied an explicit
override for that key. Explicit user `-c` and `--config` values are preserved.
Projects on the gateway are trusted, so gateway-bound Codex agents start with
`sandbox_mode="danger-full-access"` unless the caller supplies that key. Codex's
approval policy is left unchanged. Gateway-bound Claude agents start with
`--permission-mode bypassPermissions` unless the command already sets a
permission mode, and gateway-bound Antigravity agents have every permission
request allowed once.
Bundled catalog registration, MCP startup instructions and Codex launch
guidance are implemented. Current native memory operations use revision-checked
writes and physical deletion; complete legacy offline synchronization parity
remains incomplete. See the
official [MCP stdio specification](https://modelcontextprotocol.io/specification/2025-11-25/basic/transports).

MCP input frames are limited to 4 MiB. Ordinary trusted local tool results are
serialized in full for source-compatible output, without a 5 MiB cap.

The Fyne desktop can browse gateway projects, task status lanes, task details,
task output and the cross-project **Questions** view. The Board
tab groups tasks by status and shows the parent task on each subtask card.

Delegated tasks show `Delegated from PROJECT` on the receiving project's
board cards, task list rows and task detail header. Source tracking tasks show
`Delegated to PROJECT` in the same places, in every status. The matching
button in task details opens the linked task in the other project.

Tasks with an open `task_ask` question show **Waiting on you** in the task list, board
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

Saved project and task filters restored for the same project are populated into
the search fields on startup so active filters stay visible and synchronized
with the task list. Changing projects clears task search and selects **Active**.
Choosing any status filter—through the **Active**, **User Review** or
**Completed** buttons, or the `⋯` status menu including **All** and **User
Review**—clears task search and reloads that status scope even if the status was
already selected. Opening a task in the Tasks view from another panel also
clears task search so the target task is visible under **All**. Each resulting
filter and status selection is saved to navigation preferences.

The cross-project **Issues** view, next to Questions in the toolbar, is a
read-only table of projects whose delegated tasks have no possible runner. A
task is an issue when it is the target of a delegation, its status is `todo`,
it is not waiting on a user answer, and the gateway's queue reason for it is
one of: no machine is running agents for the project, the machine it is routed
to is not running agents for the project, no online machine meets its platform
requirement, or the machine it is routed to does not meet that requirement.
Delegated tasks that only wait for a busy or idle agent, and queued tasks that
were not delegated, are not listed. Each row shows the project, the number of
blocked tasks, the projects they were delegated from, the time since the oldest
listed task was created (not how long it has lacked a runner), why (or
`several` when the reasons differ) and the hostname and age of the last task
agent seen for the project, or `never`. Rows are ordered by the creation time
of their oldest listed task. Selecting a row lists that project's blocked tasks
under the table, and selecting a task opens it in its project. The button reads
`Issues · N` for N listed projects and stays orange on every view until the
list is empty. Issues is read again on the desktop's general navigation
refresh, when the Issues view is opened, and after a question is answered in
Questions; opening Questions or another view does not refresh it. The view
reads `GET /v1/task-issues`; against a gateway without that route it shows
`Issues unavailable` and the button is not highlighted. A row clears on the
next refresh once none of the project's delegated tasks qualifies any more:
each has a live, eligible task agent that matches its routing and platform
requirement, or has been assigned, closed or cancelled. Enrolling a machine for
the project in its `device.yaml` clears a task only if that machine is online,
is the machine the task is routed to when it names one, and meets the task's
`os:` label; rerouting clears it only if the new target has such an agent.

**Detail** → **Task settings** holds the metadata editor with explicit Save/Cancel.
Drafts remain in memory per task across navigation and incoming detail updates;
only changed fields are submitted. Failed writes keep the draft and are not
automatically retried. Existing labels with embedded line breaks are preserved
when untouched; editing those labels requires another client.

Open **New task** to enter a title, specification and optional goal. After a
successful create, the submitted inputs are cleared (edits typed while the
request was pending are kept), the drawer closes, and a "Task <id> submitted."
notice appears below the task list. **Submit a new task** dismisses the notice
and reopens the drawer. If you instead reopen **New task** and enter a valid
draft while the notice is still shown, **Create task** dismisses the notice and
submits that draft in one click. An unconfirmed (unknown) create keeps its draft and
receipt across refreshes and offers **New task request**; it is never
automatically submitted again.

Select **New Release** to start a release wait for the selected project. The
button changes to **Cancel release wait**. Select it again to cancel before the
release task is created. The gateway saves the wait per project, so it survives
desktop and gateway restarts and appears on every desktop connected to that
gateway. Archiving the project clears its wait. Only existing, unarchived
projects accept the toggle.

On the next scheduler pass after every task is `done` or `cancelled`, the
gateway clears the wait and creates one auto-routed task, **Prepare and publish
a new release**. Queued, in-progress, stalled and user-review tasks all block
creation. Pending automatic reviews also block it, including the interval before
review tasks appear in the queue. An already empty project with no reviews due
qualifies on the next pass. The assigned
agent follows the repository’s release instructions. If there are none, it
creates and pushes the next appropriate `vMAJOR.MINOR.PATCH` tag.

The desktop and gateway both require a build containing the release toggle
(the release after v0.18.14 or later). With an older gateway, the desktop shows
the request error in the browser status line.

Use **Nudge** beside the **Detail** comment composer to send “Please resume
work on this task and address its latest comments.” A live owner receives the
prompt. Work that needs reassignment goes to the first eligible worker on a
machine with the project checked out. If no machine reports a checkout, the
gateway returns `project not checked out on any machine`. Nudging a cancelled
task returns a task-state conflict.

A comment composer is pinned at the bottom of **Detail**. Posting as a user
does not save or discard metadata edits. Typing during a pending post is kept,
and late replies cannot clear another task's draft. If the outcome is unknown,
**Refresh task before retrying** must successfully reload the task before another
post is allowed; the draft remains available for review. These composer drafts
and receipts are in memory and do not survive application restart.

Paste an image into the **New task** specification or a task comment to attach
it. Both use the same [pasted image attachments](#pasted-image-attachments) as Chat.

The task details panel now offers **Close task**, **Send to user review** with a
specific review request, and **Return to queue** for parked work. The requested
decision is shown separately from any local draft. These controls act as the
user and preserve unsaved metadata and comment text. Parking and returning work
check the observed status atomically, so a concurrent close cannot be undone by
a stale request. Unconfirmed updates require an explicit refresh before retrying.
Cancelled tasks show their read-only report, including whether stopping the
executor was confirmed; viewing it never sends a cancellation request.

The **Native worker pool** panel starts workers for the selected project from an
existing local checkout. Choose Antigravity, Codex or Claude and an
optional goal. The shared Go pool engine validates the actual checkout when it
registers with the server. **Resume saved pool** uses the saved pool ID and its
original gateway, project, checkout, provider and goal; edits to the
new-pool form do not replace that configuration. **Stop pool** preserves active
run journals for recovery, and closing the desktop cancels and joins its workers.
Use **Resume saved pool** with the original journal to let any idle slot in that pool
resume the saved task agent when a conversation prompt is queued. The same-client and pre-upgrade
limits of worker pool follow-up discovery described above apply.

Set `worker_journal` in `~/.amux/device.yaml` to choose the companion client's
journal. The default is `~/.amux/workers.db`. Navigation preferences remember
the selected pool ID per gateway. Set `task_tools_command` in `device.yaml`
when workers need a specific task-tools executable.

### Enrolled worker identity

The gateway issues two kinds of agent identity to an enrolled machine.

- The **chat agent** is one UUID and display name per machine, project, and
  provider. Pools that use the same journal, gateway, project, and provider
  share one saved chat session. One pool registers the session and sends its
  heartbeats. When that pool stops, another running pool takes over with the
  same session. Registering a new session keeps the identity and retires the previous
  session, so replacing a client journal while retaining the enrollment
  preserves the agent. A chat agent is never offered, assigned, or handed a
  task, and cannot claim one.
- A **task agent** is one UUID and display name per session. Pool slots
  all register with ordinal 1 and the standalone native worker with
  ordinal 0; the gateway only records the ordinal, and it does not identify
  the agent. A new session on a slot is a new task agent, and an earlier task agent
  keeps its identity for the task it still serves. A task agent can reclaim its
  own task, and a `task_claim` for another queued task returns a conflict and
  leaves that task queued for a fresh task agent.

A task queued by an amux agent is not reserved to its creator. It waits for a
task agent of its own.

Upgrading a gateway from slot identities keeps the lowest slot's agent of each
machine, project, and provider as the chat agent, with its UUID, name, and
transcript. Other slot identities and their chats are removed, and active work
owned by slot sessions returns to the queue for new task agents.

The session and instance still identify the exact execution that owns a task
or conversation. Agent-authored task actions and comments keep their recorded
agent UUID, display name, and execution origin after a handoff or name change.
API-key worker connections can run without enrolling and have no durable agent
slots.

## Fleet conversation recovery

The same-project handoff keeps the task UUID, branch, comments, and server
transcript. Use `task_agents` to find an eligible recipient and call
`task_reassign` with `id`, `machine_id`, and `provider` to preview the branch,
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
The successor receives the handoff instructions and prior thread. For a managed
worktree, Amux checks the recorded commit before startup. In a large repository,
the agent fetches origin and inspects the recorded commit from the main checkout.
The gateway interrupts claimed commands and carries unclaimed prompts forward.
Cross-project delegation continues to create its own linked task.

Timed handoff fences the previous execution even when no eligible agent is
available. The task remains queued until another worker can take it. Recovery
uses the published branch and can discard unpublished changes in a managed
worktree once the previous worker releases its checkout lease. In a managed
worktree, a missing branch, changed commit, or checkout conflict
surfaces as a blocked prerequisite and keeps the inactivity clock paused.
For repositories above the size limit, the successor reserves the main
repository as it stands and inspects the current branch and local changes
before editing.

### Server transcripts and agent sessions

A task’s primary conversation uses its task UUID. A chat agent’s own
conversation uses its registered agent UUID. Open that agent from any enrolled
device with project access. The transcript comes from the gateway, and the
provider runs on the agent’s enrolled host. Chats and tasks use separate
agents: a chat opens however many tasks are running on that machine, and an
open chat takes no task capacity. The host can resume a replacement session for
the same chat agent. Task agents have no chat of their own; they appear on
their tasks.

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

Launch `amux` to open the project browser. Gateway connectivity comes
from `~/.amux/config.yaml`, and machine settings come from
`~/.amux/device.yaml`. First launch opens gateway setup when no configuration
has been saved.

**Chat** is the first navigation tab and the startup view. Select a project to
see one tab per provider for this machine's chat agents, in the order Codex,
Claude, Agy. Each tab shows the provider's icon, the agent's name and its
busy or idle state. A provider without a local chat agent for the project has
no tab, and these tabs cannot be closed. Task agents are not listed. Choose a
tab to chat. When you select a project or open the Chat view, the first tab on
this machine opens automatically if no conversation is selected and none is
opening. A choice you make while the agent list loads takes priority. Later
refreshes do not retry the automatic open; choose a tab after a failed open or
when a local tab appears later.
Saved conversation selection is restored, but the desktop starts in Chat even
when a different view was previously selected.

**Network Agents**, the panel on the right, lists the chat agents on other
machines, grouped by machine with its operating system and hostname. The
filter box narrows the list by machine, agent name or provider. Click an agent
to open its chat in a tab after the divider, or to return to that tab when it
is already open. The **Network Agents** button in the Chat toolbar shows or
hides the panel and counts the listed agents. The × on such a tab closes the
tab only: the conversation stays on the gateway, and opening the agent again
resumes it. The header under the tabs names the open chat's agent, provider and
machine. Use **History** to show or hide the project's chat history and select
a previous chat. History lists chat threads only.

### Pasted image attachments

Paste an image into the Chat composer to attach it. If the clipboard also
contains text, the composer pastes the text. An image paste uploads the image
to the gateway and inserts `Item_paste-N` at the cursor. Each composer numbers
its images from 1 across drafts for the life of the window.

On submit, the `Attachments:` trailer maps each remaining placeholder to
`amux-attachment:<id>`. Delete the placeholder before submitting to omit that
image. In worker prompts and MCP task results, agents receive a local file path
under `<temp dir>/amux-attachments/` ending in `<id>.png` or `<id>.jpg`. If
the download fails, the agent sees the original reference.

The gateway accepts PNG and JPEG images up to 3 MiB each. The desktop tries
an oversized PNG as a quality-85 JPEG and rejects it if it still exceeds the
limit. On failure, the composer shows `Pasted image was not attached:` and the
reason.

The gateway-wide routes are `POST /v1/attachments` for upload and
`GET /v1/attachments/{id}` for download. The gateway keeps uploaded images
in its database indefinitely, with no automatic cleanup.

### Task output

In **Tasks**, selecting a task opens the **Detail** tab. Choose **Output** to open
the most recently updated run; when several runs are loaded, it offers one button
per loaded run, and **Load more runs** fetches older ones when there are more. **Detail** pins the title, status, task ID copy and refresh, then shows the
specification, subtasks and comments, with **Task settings** in the section below.
Above the transcript, **Output** shows the agent and provider, machine,
execution date and time, last update, and time since that update. If there are no
runs, it shows “This task has no output yet.” Select **Detail** to return to the
task details. Approval notices and the list
open it the same way from any view. The prompt box sends a message to the
task's agent. Task output never appears in Chat tabs or History.

### Reading a transcript

Chats and task output open on about the last 50 lines of text. **Read more**
reveals 50 more lines above, fetching older events from the gateway when the
loaded ones run out, and **Jump to latest** returns to the newest lines. The
view follows new output until you choose **Read more** or scroll up.

A tool call is one collapsed line: green for a tool of the amux MCP server,
orange for every other tool, such as a shell command, a file edit or a tool
of another MCP server. Click the line to see its command or arguments and its
output. A call is green when its tool is named
`mcp__amux__…` or `amux_…`, or when Codex reports `amux` as its MCP server; a
call that carries neither is orange.

Agent lifecycle events are grouped the same way. Consecutive events such as
the startup steps are one grey **SYS** line, for example `Agent started` with
its step count; opening it lists each step. A failed attempt is one red
**ERR** line that shows the first line of the error, and opening it shows the
steps, the full error text and the retry delays announced so far. Attempts
that fail the same way, apart from the retry delay, stay one line that counts
them, such as `failed 4 times · next retry in 15m0s`. An interrupted gateway
connection is an **ERR** line. A failure that is still the newest item has a
heavier border. Every block starts collapsed. While visible, it counts as one
of the window's lines. **Expand all** in the header opens visible tool calls and
lifecycle blocks, and **Collapse all** closes them.

A **SYS** block fades out 15 seconds after its last event. An **ERR** block
starts the same 15-second timer once the same connection or agent process
recovers, such as when an interrupted gateway connection is re-established.
An unresolved error stays visible. Hovering a block or opening its details
keeps it visible. The 15 seconds start again after the pointer leaves or the
details are closed.

A faded block no longer counts toward the line window and is skipped by
**Read more** and **Expand all**. It is hidden only in the open view: its events
stay in the transcript, and the block reappears when the chat or task output
is reopened.

The desktop reads the conversation's watermark, fetches the page that ends
there, and streams from the watermark. It no longer replays a transcript from
its first event. `GET /v1/projects/PROJECT/conversations/ID/events` accepts
`before=SEQUENCE` for the page immediately before a sequence, returned in
ascending order, with the same `limit`, `generation` and size bounds as
`after`. A request names `after` or `before`, not both.

### Files

**Files** follows the same layout as **Chat**: the main panel displays open
files in tabs above a read-only preview (capped at 64 KiB), and **Project
Files** sits on the right with the checkout's inline-expanding directory tree,
file filter, **Collapse All**, **Expand All** and **Hidden** controls. The
**Project Files** button in the toolbar shows or hides the right-hand tree and
counts the listed items.

No file opens automatically when a project or checkout is selected; the main
panel prompts you to select a file from the tree on the right to start. Click
a file in the tree to open it in a tab (or switch to its tab if already open),
and click the × on a tab to close it. Open tabs automatically contract as more
files are opened to fit the available width, falling back to horizontal
scrolling once tabs reach their minimum width.

### Tool approval rules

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

### Go desktop milestone check · 2026-11-22

These checks record implementation evidence, not release sign-off. Keep the
KISS/YAGNI/DRY review beside each milestone; the server, desktop and package
gates remain separate.

| Milestone | Check and evidence | Remaining gate |
| --- | --- | --- |
| Desktop gateway setup | **Implemented in the dev build.** Reuses local `GatewayPreferences` and existing pairing/storage flows. Settings cover local server/client mode, peer enrollment, remote-host advertisement and explicit restart. `desktop/hud/gateway_settings_test.go::TestGatewaySettingsEnrollmentPersistsAuthenticatingPeerAcrossRestart` verifies enrollment against a disposable mTLS gateway, preference persistence without storing the invitation key, authenticated access after gateway restart, and invitation expiry. | Verify startup-mode switching and remote hosting with separately packaged devices. |
| Task-board drag/reorder | **Implemented in the dev build.** Three board lanes use the transactional reorder endpoint; same-column acknowledgements update visible rank immediately. Review drops open the required review-action flow. `desktop/hud/browser_test.go` covers cross-lane, User Review and Done reorders; `desktop/hud/task_board_test.go` checks rank display. A native devtest app confirmed Done→Done rank movement and the guided review drop. | Re-run the native interaction check on the final rebuilt package. |
| Re-cancelling a reopened task | **Implemented and verified.** A later cancellation replaces the prior report while keeping one database row. Evidence: `storage/task_cancellation_test.go::TestCancelAgainAfterCompleteAndReopenReplacesCancellation`; a live HTTP check returned the latest reason and one row. | This confirms report replacement; it does not establish that an external executor stopped. |
| Go release, upgrade and startup UI | **Partial.** Go bundles are packaged and checksummed; `update/release.go` and `update/stage.go` validate candidate assets and stage verified bytes. App controls include launch-at-sign-in and a portable-bundle update flow that verifies an update, downloads it, and offers explicit install/restart. On Linux amd64, a locally built Go candidate was overlaid on the published Rust 0.0.82 baseline; all checksums matched and the packaged GUI booted its gateway under Xvfb. The production CLI applied and relaunched a staged v0.0.83→v0.0.84 synthetic-version update, with all four replacement hashes matching. A fresh macOS arm64 package install/overlay passed. Isolated macOS updater tests passed for fixture A→B apply/relaunch and no-args relaunch. Windows amd64 executables were cross-built, bundled tools fetched, and the archive overlaid on a verified Rust 0.0.82 baseline with hashes checked. | Stable Go release publication and native Windows verification remain deferred follow-ups. |
| Conversational workspace/provider controls | **Implemented in the dev build.** Chat is the first navigation tab and the startup view; workspace-scoped navigation preferences restore conversation selection. Claude exposes model and agent settings, while Codex exposes a model setting. Current evidence: `desktop/hud/conversation_launch_test.go` and `desktop/hud/browser_test.go::TestBrowserStartsInChatAndRestoresConversationSelection`. Historical evidence from the 2026-11-22 native macOS amux devtest: it restored the then-current Conversations view, selected a task conversation, and saved the Claude model and persona. | Live provider launch was not exercised in that devtest. |

**KISS/YAGNI/DRY check:** Gateway setup reuses the existing preference and
pairing paths; board interactions reuse Fyne lists and the atomic reorder API;
re-cancellation updates the existing report row; packaging reuses the verified
bundle format; provider preferences reuse workspace navigation storage and
saved run arguments. No additional feature framework or database schema is
needed for these milestones.

The full desktop package suite passed after these UI changes. The last
repository-wide suite result predates later changes and is not final acceptance.

