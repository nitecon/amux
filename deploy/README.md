# Standalone server deployment

The `amux server` command runs the Go server without the desktop application or an interactive login. It defaults to `127.0.0.1:7913`. Bearer mode requires a nonempty API key in `GATEWAY_API_KEY` and TLS for a non-loopback listener. Set `database` for a standalone SQLite database or `profile` to keep `application.sqlite` and the installation identity in `security.sqlite` under one directory. Profile mode retains an existing Rust installation ID and valid root certificate and key, creates a root pair for a fresh profile, and holds the security owner lock for the lifetime of the process. Incomplete or mismatched root material prevents startup.

Start with [amux-server.yml](amux-server.yml). Set exactly one of `database` or `profile`. Relative paths resolve from the server process’s working directory.
Keep credentials in the environment variables referenced by the configuration.

Start the server with `amux server --config /absolute/path/to/amux-server.yml`.
For systemd, use that command as `ExecStart` and keep the existing
`EnvironmentFile`. The same command works as the service program and
arguments for Windows or macOS. Set `profile-tls-name` to a YAML list of DNS names or IP addresses.

Run native providers through a configured Amux client.

With `profile`, list each DNS name or IP address in `profile-tls-name` to serve HTTPS with a server certificate signed by the profile root. Clients must trust the public `root.pem` and connect using a configured name. Configure profile TLS names or a manual certificate/key pair. Keep all private keys in the profile directory.

For certificate authentication, add `secure-instance-id` to profile mode and reuse that administrator instance ID across restarts. Profile-managed TLS includes localhost, loopback IPs, and the system hostname (`hostname -f` when available). For remote enrollment, add any additional DNS names or IPs clients use with `profile-tls-name` and bind both listeners to reachable addresses. Restart the server to apply SAN changes. The public discovery listener serves the profile CA and secure port. It defaults to the secure listen host on port 24181 and can be set with `discovery-bind`.

For new installations that need to enroll desktop clients, use **Server** mode
in the desktop app to configure network hosting and generate peering keys.
On each client, choose **Client** and enter the server address and the key.
For an existing secure profile moved to a standalone service, reuse the enrolled
client manifests and credentials. Keep private keys readable only by their owner.

## Upgrade an existing deployment

Older deployments must be upgraded before they can resume work. A per-user
installer replaces the app bundle. A systemd service or container needs its
own binary or image update.

1. Before quiescing, let reachable workers finish and reconnect so their
   queued journal entries can publish. Then stop the old gateway and connected
   desktops or headless workers. Closing a desktop window can leave its
   background processes running. For systemd,
   use `systemctl stop amux-client.service` and `systemctl stop amux-server.service`
   on their respective hosts. For Docker, stop the container and keep its state volume.
2. Back up the full server profile or the standalone SQLite database and its
   sidecar files, along with the service configuration and environment file.
   Keep each client's enrollment credentials, YAML files, local transcript
   archives, and worker journal. For a journal that cannot reconnect, record
   the pending event count and retain the journal unchanged. Keep undelivered
   entries available for recovery. A
   read-only inventory for a journal at `JOURNAL` is:

   ```sh
   sqlite3 JOURNAL "SELECT r.id, SUM(o.kind='event') AS pending_events, COUNT(o.sequence) AS pending_entries FROM amux_worker_runs r LEFT JOIN amux_worker_outbox o ON o.run_id=r.id GROUP BY r.id ORDER BY r.id;"
   ```
3. Install the same release on the server and clients. Translate standalone server
   launch flags into YAML starting from [amux-server.yml](amux-server.yml). Set
   exactly one of `database` or `profile` to the existing state location. Update
   the service command to `amux server --config /absolute/path/to/amux-server.yml`.
   For Docker, rebuild or replace the image and reuse the data volume and YAML
   mount. For systemd, reload the unit definitions with `systemctl daemon-reload`.
4. Start the gateway first and check its logs. Startup can upgrade SQLite and
   recover valid accepted work from the previous scheduler. Start the updated
   clients and confirm that they reconnect and see their projects and tasks.

For a same-host Rust-to-Go upgrade, retain the existing `application.sqlite`,
`security.sqlite`, installation CA certificate and key, and local administrator
instance ID by reusing the complete profile. Keep the original gateway hostname
and ports reachable and include the client-facing name in `profile-tls-name`.
Existing enrollments can reconnect using their saved credentials. To roll back
after the gateway has opened the database, restore the pre-upgrade backup
before starting the old binary.

### Release B transcript cutover

Release B reads the new server transcript format. This fleet chose to leave
pre-v0.12 conversations out of the upgrade. The fleet does not run the legacy
importer or require an import receipt. Leaving legacy history out does not
authorize physical deletion. Preserve the database and worker journals,
including mixed SQLite files that contain both legacy and current records.
Projects, tasks, comments, enrollments, agent identities, current server
transcripts, and their pending writes remain in scope for preservation.

#### Optional legacy transcript retention

Deployments choosing to retain their pre-v0.12 conversations can use the
separately shipped `migrate-v0.12.0` importer from the checksummed release
assets. The steps below apply only to those deployments.

The importer requires the Release B schema, so first install the matching
Release B server and clients. Start just the gateway to initialize its schema.
For standalone imports or explicit author mappings, register each required slot
while workers are stopped. From the enrolled host, send its certificate-authenticated
`POST /v1/projects/<project>/task-targets` with the slot ordinal, enrolled
project’s canonical remote (null for an adhoc project), and a fresh execution
generation. Use the normal X-Agent-Session-Id, X-Agent-Instance-Id,
X-Agent-Provider, and X-Agent-OS headers, with the instance UUID as the
generation. Record the returned `agent.id` against the source inventory.
Registration alone starts no provider and claims no task. Stop the gateway
before running the importer. Keep the pre-upgrade server backup. Copy local
archives into a staging directory for `--archive-root` and retain the original
archives or a separate backup; `--apply` removes the verified files from the
staging roots after the database commit. Verify the server backup can be read
and restored on an isolated copy before `--apply`; retain it and the original
archive backup until the imported history is verified and the rollback window
has closed.

Use one `--worker-journal` for every inventoried device journal on both the
dry run and apply commands. The importer checks these journals before opening
the gateway database and refuses to proceed if a journal cannot be inspected
or still has undelivered outbox entries. If an offline journal cannot be
checked, keep the cutover unresolved until its entries are recovered and
verified. Use one `--archive-root` for each collected local transcript
directory. The dry run reads the gateway database and archives and rolls back
all database changes. Include an explicit mapping file for standalone conversations that
cannot be resolved from existing enrollment data:

```sh
./amux-migrate-v0.12.0-linux-x86_64 --database /path/to/application.sqlite \
  --worker-journal /path/to/device-1/workers.db \
  --worker-journal /path/to/device-2/workers.db \
  --archive-root /path/to/collected/transcripts \
  --standalone-map /secure/path/standalone-map.json \
  --author-map /secure/path/author-map.json
```

The standalone map is keyed by legacy conversation UUID, with values such as
`{"agent_id":"AGENT_UUID","principal":"ENROLLED_MACHINE_ID"}`. The optional
author map is nested by project and legacy session UUID, for example
`{"project":{"LEGACY_SESSION_UUID":"AGENT_UUID"}}`. It assigns historical
message authors only; it does not create or change agent registrations. The
importer checks mapped identities against the existing project and provider.
Unmapped historical authors retain their original execution origin without an
invented agent identity.

Review the dry-run source, destination, event, and archive counts. Pass the
same complete worker-journal inventory when you rerun the command with
`--apply`. For a retention deployment, the import verifies the destination
rows and commits them with a receipt before removing superseded legacy
conversation rows and the verified archive files. If validation fails, the
database transaction rolls back and sources remain. After apply, check the
committed receipt, destination counts, and attribution. Retain the pre-upgrade
server backup and original archive backups for rollback. Do not start clients or
report cutover complete until the receipt and imported history have been
verified. A clean install has no legacy sources to import and starts with an
empty transcript. Do not run `--apply` until the backup, mappings, and dry-run
counts have been reviewed.

If Release B clients have already written events before legacy import is
complete, stop all writers and preserve both histories. Make a consistent
backup of the current Release B database with SQLite's backup API so committed
WAL content is included, then run the dry run against an offline copy. Check
pending commands and active conversation bindings at every destination, even
when that destination has no events yet. Stop if sources overlap existing
Release B history or the destination is ambiguous; retain both backups and
resolve the overlap before applying. Do not replace the current Release B
database with an older backup without preserving its newer events.

A localhost rehearsal verifies the profile, schema, and importer path. Before
a multi-host rollout, validate certificate enrollment and slot registration
from a second host, collect that host's archives and worker journal, verify
cross-host continuation, and recover any offline journal entries. For a retention deployment, resolve any unavailable journal before importing.

For rollback, stop all Release B writers and restore the matching pre-upgrade
gateway backup, previous binaries, and archive backups. Restore any client
journal backup before restarting its previous client. Keep undelivered worker
journal entries and offline client archives until the chosen cutover or rollback
has verified them.

### Upgrade from v0.12.0 or v0.12.1 to v0.12.2

Stop the gateway and clients. Take consistent SQLite backups of the current
gateway database and every worker journal with SQLite’s backup API so the
snapshots include committed WAL data. Upgrade the gateway and clients to
v0.12.2 together. The first startup advances the database schema from 48 to
49. To roll back, stop all writers and restore the matched pre-upgrade
gateway and journal snapshots before starting the older binaries. Preserve
a separate backup of any work recorded since the snapshots.

### Recover a pending Release A command result

Use this procedure when retaining legacy history or restoring Release A.

1. Stop the gateway and all clients. Keep immutable, consistent backups of the
   latest gateway database, the matching Release A gateway profile, the
   originating worker journal, and archives. Work on copies. Record only the
   pending result’s project, legacy conversation UUID, command UUID, outcome,
   outbox sequence, and execution origin. Do not log the command request.
2. In the gateway copies, join `amux_conversation_commands` to
   `amux_conversations` by conversation UUID. Check the project and exact
   command UUID and kind. Compare the conversation’s `owner_json` with the journal
   run’s `owner_json` by session, instance, provider, and OS. The command’s
   `target_instance_id` must also match the journal instance. Where the
   conversation records an enrolled principal, verify the original client
   still owns that principal. A cached
   worker command state alone cannot prove gateway acknowledgment.
3. If the gateway command is still `claimed` and the binding matches, run the
   matching Release A gateway on an isolated copy with no other writers or
   providers. From the original enrolled client, use the saved execution
   identity to replay only the recorded result to
   `POST /v1/projects/<project>/conversations/<legacy-uuid>/commands/<command-uuid>/result`
   with `{"state":"<recorded outcome>"}`. Do not replay the original
   prompt. Verify the successful response and
   committed row have that exact outcome and target instance. A repeat must
   return the same terminal result. If the gateway already holds the matching
   terminal result, verify it without replay. If a row is missing, fenced, or
   has a different terminal outcome, retain the pending journal and stop.
4. If Release B already has newer history, use a copy of its latest stopped
   database as the import candidate. Do not restore the Release A database
   over it. In one transaction, reconcile only the exact legacy command row
   from the verified receipt, conditional on the original project,
   conversation, command, owner, target instance, and observed `claimed`
   state still matching. Set only the verified terminal state and receipt
   timestamp. Keep the legacy command-change trigger enabled.
   Require exactly one updated row, or an already verified identical terminal
   row. Stop on conflicts and verify Release B tables are unchanged.
5. Acknowledge the matching result in the copied journal only after the import
   candidate holds the verified terminal state. Acknowledge in outbox order,
   advance that run’s outbox cursor to the result sequence, and leave its event
   cursor unchanged. Keep the original journal and gateway receipt separately.
   Run the published importer in dry-run mode with the recovered journal and
   the full inventory. The importer preserves queued or claimed legacy
   commands as transcript events; it does not import terminal command rows.

### Release A task worktrees

Follow the upgrade steps above and restart the gateway before the desktop and
headless clients. Release A uses the existing conversation records and requires
no transcript migration. Confirm that a worker opens a test task in a managed
worktree, that `git status -sb` shows its task branch tracking origin, and that
the task stays pending until its integrated result passes independent evaluation.

The default size limit is 500,000,000 bytes (500 MB). It counts the shared Git
directory and stored Git LFS data, including external LFS storage. Files in the
working checkout, such as ignored build output, are excluded. A device can set
the limit and an absolute worktree root in `~/.amux/device.yaml`.

```yaml
max_repository_bytes: 500000000
worktrees_directory: '/srv/amux/worktrees'
```

Omit `worktrees_directory` to use `<projects_directory>/.amux/worktrees` when
available, then `~/.amux/worktrees`. Each checkout is
`<root>/<project>/<task-uuid>`. The default task branch is `amux/<task-uuid>`.
Set a short absolute `worktrees_directory` if Git on Windows cannot create the
full path under the normal root.

When a host measures a repository above its configured limit, the gateway
records that size class for the project. Other hosts use the default branch
even if their local clones have less Git data. A new task waits until an
eligible worker can reserve a clean existing checkout of the default branch.
One worker writes in each shared checkout at a time. Tasks with an existing
task branch surface a checkout question and retain their branch and local
changes for resolution.

To roll back Release A, stop the gateway and all clients, restore the
pre-upgrade server and client-state backups, and reinstall the prior matching
builds. Keep every Git checkout and remote task branch created after the backup.
Those branches and worktrees may hold work from the rollout, while the restored
database reflects task and conversation state at backup time. Inspect both
before reopening affected tasks.


## Docker

Build the standalone server image from the repository root:

```sh
docker build -t amux-server:local .
```

The image uses Go 1.26.11 and a C compiler to build a statically linked `./cmd` with CGO enabled, then copies the binary into a `scratch` runtime. It runs as UID/GID 65532, keeps SQLite state under `/data`, and includes license notices at `/usr/share/licenses/amux/LICENSE`. The Go base image is version tagged; no immutable digest or security audit is claimed here.

Create a private environment file on the host (outside the build context) containing `GATEWAY_API_KEY=<strong-secret>`, then start a loopback-only instance on a Linux host:

```sh
docker run -d --name amux-server \
  --restart unless-stopped \
  --network host \
  --env-file /etc/amux/server.env \
  --volume amux-data:/data \
  amux-server:local
```

The container uses the server's loopback default, so host networking makes it available at `http://127.0.0.1:7913` for a local reverse proxy. Docker host networking is platform-specific.

For direct non-loopback access, save this configuration as `/etc/amux/amux-server.yml` on the host and mount it with the TLS files. Keep the API key in the host-side environment file.

```yaml
database: /data/amux.db
listen: 0.0.0.0:7913
tls-cert: /tls/server.crt
tls-key: /tls/server.key
```

```sh
docker run -d --name amux-server \
  --restart unless-stopped \
  --publish 7913:7913 \
  --env-file /etc/amux/server.env \
  --volume amux-data:/data \
  --volume /etc/amux/tls:/tls:ro \
  --volume /etc/amux/amux-server.yml:/etc/amux/amux-server.yml:ro \
  amux-server:local
```

The image runs as UID/GID 65532. Grant that UID read access to the mounted certificate and private key with ownership, a restricted group, or an ACL; keep the private key inaccessible to other users. Do not make it world-readable.

The command rejects a non-loopback listener without both TLS options, and startup fails if the configured API-key environment variable is empty or the TLS files cannot be loaded. Back up the `/data` volume as durable SQLite state.

## systemd

These commands install the repository-provided service on a Linux systemd host. Run them as an administrator; they are instructions only and are not run by the repository build.

Build and install the binary and service definition. Building the CLI requires Go and a C compiler on the build host:

```sh
make cli
sudo install -o root -g root -m 0755 bin/amux /usr/local/bin/amux
sudo useradd --system --home-dir /var/lib/amux --shell /usr/sbin/nologin amux
sudo install -d -o root -g root -m 0755 /etc/amux
sudo install -o root -g root -m 0644 deploy/amux-server.service /etc/systemd/system/amux-server.service
sudo install -o root -g root -m 0644 deploy/amux-server.yml /etc/amux/amux-server.yml
sudo install -o root -g root -m 0600 deploy/server.env.example /etc/amux/server.env
sudoedit /etc/amux/server.env
```

Set `GATEWAY_API_KEY` in `/etc/amux/server.env`; keep the file root-readable only. Then load and start the service:

```sh
sudo systemctl daemon-reload
sudo systemctl enable --now amux-server.service
sudo systemctl status amux-server.service
```

The service keeps its database in systemd's durable `/var/lib/amux` state directory, runs as the non-login `amux` account, restarts whenever it exits (including the clean exit of an [automatic update](../docs/Operations.md#automatic-server-restart)), and allows up to 25 seconds for SIGTERM shutdown. The default listener is loopback for a local TLS-terminating proxy.

To serve a non-loopback address directly, edit `/etc/amux/amux-server.yml` and set the listener and TLS files. For example:

```yaml
database: /var/lib/amux/amux.db
listen: 0.0.0.0:7913
tls-cert: /etc/amux/tls/server.crt
tls-key: /etc/amux/tls/server.key
```

Apply the settings with `sudo systemctl restart amux-server.service`.

Ensure the `amux` account can read both TLS files through ownership, a restricted group, or an ACL, while keeping the private key inaccessible to other users. Do not make it world-readable.

## Headless Linux clients

Use a dedicated service account with access to the Git checkouts and provider
executables. Enroll that account with an expiring peering key. Keep the
enrollment manifest and its private key readable only by the service account.

```sh
sudo install -d -m 0700 -o amux -g amux /var/lib/amux-client /var/lib/amux-client/.amux
```

Save the following configuration as `/var/lib/amux-client/.amux/config.yaml`,
owned by the `amux` account. Set the manifest path to the account's existing
enrollment.


```yaml
enrolled_profile: '/var/lib/amux-client/client-profile.json'
```

Save device settings alongside it as `/var/lib/amux-client/.amux/device.yaml`.

```yaml
worker_journal: '/var/lib/amux-client/workers.sqlite'
projects_directory: '/srv/repos'
projects:
  example: '/srv/repos/example'
providers: [codex]
```

If upgrading an existing service, keep its journal path and enter the existing
gateway project IDs and checkout paths. The client reuses matching saved pools
and their worker identities.

Install [amux-client.service](amux-client.service) under
`/etc/systemd/system`, run `systemctl daemon-reload`, then run
`systemctl enable --now amux-client`. Edit the YAML and use
`systemctl reload amux-client` to reload without restarting. Use
`journalctl -u amux-client` for the reload result.
The project’s Alerts tab shows which hosts last reported an unavailable checkout.
Keep one client per service account and machine for checkout reporting.

### Recurring work on headless hosts

To run recurring agent work, such as an hourly loop, save it as a
[scheduled task](../docs/Operations.md#scheduled-tasks) instead of starting
agents from the host's crontab. The server starts a new task at each cron
occurrence and the headless client's worker pool for that project picks it up
like any queued task. The pool must stay running under the service, and the
project must be listed in `device.yaml`.

```sh
amux schedule add --project example --name hourly-loop --cron "0 * * * *" \
  --timezone UTC --title "Hourly loop" --specification-file /srv/repos/example/loop.md
amux schedule runs --project example --name hourly-loop
```

Run these as the enrolled service account so the command reads that account's
`~/.amux/config.yaml`. Outcomes appear in `schedule runs` and in the server
log; each run's work is in its task and conversation transcript.

### Agent tools on desktop and headless hosts

Both entry points give Codex, Claude, and Antigravity the same project-scoped
stdio MCP server registered by the local Amux client. Task operations and `submit_work` use the Go gateway.
The current code navigation and knowledge-graph tools are exposed when
`agent-tools` is installed, and the memory tools when the `memory` executable
is installed. Put those executables beside `amux` or set `AMUX_BUNDLED_DIR`.
Install them on the machine running the agent so reads and searches see that
machine's checkout.

Keep MCP as the provider-facing interface. The gateway already has tables and
sync APIs for shared project memory, which makes it the natural home for native
memory search and writes. Keep transient checkout indexes and the worker
recovery journal on the execution host. Before replacing the bundled memory
commands, account for local-only memories, updates, tombstones, and the search
behavior agents rely on.

## YAML-configured headless client

Desktop, headless, and native MCP use `~/.amux/config.yaml` for gateway connectivity. After enrolling, create it with native,
absolute paths. Use single quotes around Windows paths so YAML preserves
backslashes.

```yaml
enrolled_profile: '/home/user/.amux/cluster/client-profile.json'
```

Keep device-specific settings in `~/.amux/device.yaml`.

```yaml
projects_directory: '/home/user/projects'
projects:
  amux: '/home/user/projects/amux'
providers: [codex, antigravity]
```

Point `enrolled_profile` at the manifest from your actual enrollment.
The client reads its gateway endpoint from the manifest unless you set
`gateway_endpoint`. For bearer authentication, set `gateway_endpoint` and
`api_key_env` in YAML.

Desktop and headless read the gateway's provider switches at startup. The
optional device `providers` list further limits eligible providers. Use an
empty list to disable all providers for that device.

On first startup, an existing `~/.amux/config.yml` is split into the two
new files if `config.yaml` is absent. The original file remains available
as a backup.

The client matches Git origins directly under `projects_directory` to
active gateway projects. If multiple checkouts share an origin, it uses the
first path in alphabetical order. Use `projects` to select a specific path
for a gateway project ID. Explicit entries in `project_urls` or `projects`
can register missing gateway projects. Discovery alone does not create them.
A project needs a local checkout before this client can run its tasks.

To stop a configured client from executing a project, list its gateway project
ID under `excluded_projects` in that client's `device.yaml`:

```yaml
excluded_projects:
  sre: true
```

The checkout stays bound and reported, but this client runs no workers or local
chats for that project. Restart the client or send it `SIGHUP` on Unix. Existing workers drain after the reload.
The desktop menu action writes the same key. Switching gateways preserves the
exclusion entries when the desktop rewrites the same profile.

Start the client with `amux headless`. It keeps its worker journal alongside
the YAML as `workers.db`. Set `worker_journal` to the absolute path of an
existing journal to reuse it across desktop and service starts.
After editing projects or providers, restart the client or send it `SIGHUP` on Unix. Invalid configurations leave the last accepted bindings
in effect. Removed or moved workers drain their current runs before a replacement
can take work. Changing the enrollment manifest path requires a client restart.

When the desktop hosts a gateway, it writes a `hosted_gateway` section for its
local enrollment and starts the client. The client starts the gateway as a
separate `amux server` process. Closing the desktop leaves the client and
gateway running. Reopening the desktop reuses the services.

Run each independent client with its own home directory and worker journal.
