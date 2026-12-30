# Native workspace design

The visual reference is [the owner-provided TSX prototype](amux_ui_redesign_prototype.tsx).
The desktop remains a native Rust/Iced application with native terminal panes.

## Product decisions

- Settings uses the reference's in-window modal.
- Repository matching is required for task delivery.
- Activity means native terminal output within 30 seconds. Input alone does not
  activate a session; output echoed by the terminal still counts. It does not
  imply that a model is reasoning. No rendered terminal text drives this metric.
- Sample transcripts, file locks, model names, quotas and the simulation panel
  from the prototype are illustrative data and are not shipped as live features.
- Workspace creation retains existing-folder, clone and script workflows, with
  an optional saved display name. The home-directory workspace remains Default.

## Implemented surfaces

The header exposes connection state and agent activity. The global bar places
Single, Split Right and Split Down on the left, with Events, the update bell and
Settings on the right. `Ctrl+,` opens Settings without forwarding the shortcut
to the terminal or replacing its typed input. A 256-pixel project sidebar selects local workspaces
or remote gateway projects. Local and remote projects share a full task queue and
detail view. Each pane has its own top navigation Tasks |
Terminals | Files | Git, followed by actions for that pane's view (Terminals: New
Terminal, New Codex, New Claude; Tasks: New Task, New Release). Controls focus and
act on the pane that contains them. Tasks, Files and Git respect splits, so each
pane keeps its own view. Pane controls scroll horizontally in narrow panes.
Remote task workspaces show task actions and Check out locally.

The **+** button beside **Projects** opens the **Add project** page. Pick an
existing checkout or clone from a Git repository URL. Amux registers the project
with the gateway, and the checkout must have a Git origin. **Clone in Projects
Directory** is available after you set the projects directory in **Settings → Workspace**.

A repository-backed gateway project without a repository mapping cannot be checked
out. Select the project in the sidebar, open **Settings → Workspace → Repository
mapping**, enter its SSH or HTTPS Git URL and choose **Save repository mapping**,
then retry the checkout. The mapping is stored on the gateway and shared by all
machines. These controls are enabled only while a gateway project is selected,
not a local-only workspace. Invalid Git remote URLs and repositories already
mapped to another project are rejected.

Project stars pin favorites above the rest of the list and persist on this device
with the saved layout. Added local projects sort alphabetically without changing
workspace or session identity; unadded local checkouts remain before remote
projects. Remote projects with agents sort before those without agents, each
alphabetically. The sidebar filter is case-insensitive and first matches exact
project names (including the gateway name of a renamed local workspace). Only
when no exact match exists does it match substrings across the list. Filtering
and pinning do not select projects or start checkouts.
The UI uses the fresh native-notification preference; legacy manual-reminder
controls that enter screen-based readiness are not exposed.
Single view maximizes a pane; Restore panes brings its peers back without
terminating their sessions. Tabs retain close controls and directory subtitles.

Tasks default to Active (queued and in-progress), with User review and Completed
as the other filters and a pinned composer. Parked review tasks show their details
and comments, with human actions to return them to the queue or close them.
Agents request review through `amux tasks user-review <id> "<specific user action>"`
using their assigned identity. The required action appears in bold directly below
the description (or specification when there is no description); parked tasks are excluded from agent reminders, pickup and injection.
The full task view can detach into a larger window.
Docking or closing that window restores the task view
without closing sessions or losing drafts. Gateway
acceptance and uncertain submission receipts remain visible, with no automatic
POST retries or fabricated ownership. Lifecycle events refresh matching task
lists; concurrent refreshes coalesce. The left-side Gateway messages drawer shows sender bubbles with title, 200-character
preview, task state at the event, provenance, task ID and age. It retains the latest
50 previews across restart and searches messages, receipts and connection information. Clear hides entries from that view and never deletes
or acknowledges delivery records.

Open a task to manage it in the right-hand column. The **Detail** tab opens by
default, and **Output** shows the execution details and transcript. **Detail** displays its
description, specification and comment thread. **Nudge** beside the composer
asks a worker to resume the task. Close task is among the header
actions. Edit and Assign are in the **Task settings** section below the comments. Edit changes the title, description and specification; Close task marks
it completed. Comments are posted as the user. Assignment lists the gateway's
machine and provider pairs with their free task capacity and queues the task
for the selected pool. Each active task card also has a direct Assign
action. Opening assignment refreshes local presence across matching workspaces
before reading the gateway directory.
The gateway retains normal inactivity-based unassignment. Pending actions block
duplicate submission, and unconfirmed results require a refresh before repeating
the action; drafts are retained. Switching workspaces never retargets a pending
operation.

Files browses actual workspace directories and previews text. Git shows the
history of a branch or tag as a commit graph with each commit's committer, hash
and commit date. It opens on the default branch as the checkout records it, without contacting
a remote: the local branch named by `origin/HEAD`, else that remote branch,
else local `main`, `master`, the checked-out branch, then the first local
branch. The references panel on the right lists branches, every configured
remote with its fetched branches, and tags. Each group lists up to 200
references; the filter above them narrows every group by name to reach the
rest. Selecting a commit shows its author,
message and changed files, plus the committer when its name, email or time
differs from the author's. Uncommitted changes lead the checked-out branch,
with every untracked file listed on its own, including those in a new
directory. The list of uncommitted changes is read with a 4 MiB limit: a
checkout with so many untracked, unignored files that the list exceeds it
shows **Git history unavailable** for the whole page until they are
committed, ignored or removed.
History loads 1000 commits at a time as the list is scrolled. Every graph
lane keeps its own column, and a graph wider than the page scrolls sideways. A long
changed-file list starts with 300 files, and **Show more files** adds up to 300
more below them. Clicking a changed file replaces the commit details with
that file's diff: a commit's change against its first parent, or against
nothing for a root commit, whose files show as added; or an uncommitted
change against `HEAD`, or against nothing before the first commit, with an
untracked file shown as added.
**Back**, or a click on the same history row, returns to the details that
were showing; a click on another row shows that row's details. A diff shows
its first 2000 lines. A patch larger than 4 MiB, or an untracked path that is
not a regular file of at most 4 MiB, such as a symlink or a directory, shows
**Diff unavailable** instead of a partial diff. A rename or copy is read
together with any other change to its source, and a rename between a file
and a path inside a directory of the same name with the other changes under
that name, so the limit applies to their combined patch. When Git no
longer pairs a listed rename, the diff shows whichever patches Git returns
for its two paths: for example, after the renamed file is rewritten without
staging it, the new file as added and the old one as removed, or only the
old one as removed when the renamed file was deleted. An unpaired copy shows
only the patch for its new file. Both are read-only. Settings
persists process-exit notifications and startup agent resume alongside the
existing gateway preferences. General changes do not rebind the gateway or
discard an uncertain task request. The update bell uses the existing verified
binary installer and restart flow.

## Task routing

The composer supports automatic project routing, queue unassigned, broadcast,
and routing to a specific machine and provider. The composer lists each available
pair with its free slot count. The gateway recipient directory is scoped to
the workspace's canonical Git remote. Ordinary agent presence uses the existing
URL/API key and the terminal's assigned native identity; no additional machine
or session keys are required. Availability refreshes every 30 seconds and uses
the gateway's 120-second lease. Closed agents stop advertising and expire there.

Human task creation sends no agent origin headers. If the selected machine and provider
lose their listed capacity, the composer prompts the user to refresh recipients
or choose another route. Submission rechecks the actual Git
remote and project, and explicit routing must be acknowledged by the gateway.
Errors retain an uncertain receipt and never automatically replay a POST.

Queue-only creation does not immediately inject a lifecycle notification. With
automatic gateway delivery enabled, an agent idle for 30 seconds without output
and without a draft or owned active task can receive the first eligible queued
item. The same 30-second clock drives the workspace indicators. The app confirms
one claim for the first eligible idle session, then injects a request to evaluate
the task, implement viable work, or discuss/close obsolete work with a reason.
Task ownership and native idleness are checked again before input. Unconfirmed
claims or input are fenced and never automatically repeated after restart.
Broadcast creates one
unclaimed task and fans out to matching local agents; agents still arbitrate
ownership through normal claims. Exact creation targets only the selected
machine and provider pool, whose eligible task agent acquires ownership. Later comments follow current ownership, and released tasks can route
normally. Existing repository, goal, self-origin and offline-history gates remain.

Gateway support was delegated through task
`01a16f17-6788-7791-b5d2-a052b207c38a` and deployed in v1.23.0. Older gateways
retain automatic routing while the UI explains that explicit recipients are
unavailable. The published v0.0.11 testing release predates this integration.

## Validation

Local native Linux screenshots were compared with a rendered TSX reference at
1600×1000 and tested at 1100×700. An isolated HTTP fixture verified a single
accepted task POST after a double-click, exact multiline context, and absence of
agent impersonation headers. Named workspace creation and persistence, task
filtering, Files/Git views, Settings and Events were exercised in the native app.
No live gateway mutation or model turn was used for these checks. Evidence is
under ignored `artifacts/design-preview/`, including `native-evidence.json`.

Core, desktop, terminal protocol and notification checks run through the normal
CI workflow on Linux and Windows. The initial review commit `ba0449c` passed both platforms, including native
terminal tests and optimized builds ([CI run](https://github.com/nitecon/amux/actions/runs/40119844767)).
Both artifact sets had their binary hashes, source revision, Windows executable
subsystems and bundled Lucide notice checked. The final design commit `c1f7b0c`
also passed both platforms ([CI run](https://github.com/nitecon/amux/actions/runs/40124785852));
both portable bundles were verified against their hashes and source revision.
Native Windows visual review remains an owner testing step.

Recipient integration has local HTTP and durable queue tests for attribution,
repository fences, all delivery modes and stale execution handling. An isolated
native GUI fixture submitted each of the four composer modes exactly once with
matching repository metadata and no agent impersonation headers. Evidence is
`artifacts/design-preview/routing-native/evidence.json`.
