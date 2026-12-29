<p align="center">
  <img src="desktop/amux.png" width="96" alt="amux">
</p>

<h1 align="center">amux</h1>

<p align="center">
  <b>One task queue. Every machine you own. A team of coding agents you can drop in on at any time.</b>
</p>

<p align="center">
  <a href="https://github.com/nitecon/amux/releases/latest"><img src="https://img.shields.io/github/v/release/nitecon/amux?label=latest%20release" alt="Latest release"></a>
  <a href="https://github.com/nitecon/amux/actions/workflows/go-packaging.yml"><img src="https://github.com/nitecon/amux/actions/workflows/go-packaging.yml/badge.svg" alt="Build"></a>
  <a href="LICENSE"><img src="https://img.shields.io/badge/license-Apache--2.0-blue" alt="Apache 2.0"></a>
</p>

amux is a distributed agent multiplexer. It runs Claude, Codex, and Antigravity
agents on your Linux, Windows, and macOS machines, feeds them from one shared
task queue, and streams every agent's conversation to your desktop. Open any
conversation on any machine, read what the agent is doing, and type to it.

## Why amux

- **Drop in on any agent.** Every task runs in a live conversation with streamed
  replies and collapsed, inspectable tool calls. Pick an agent on another
  machine from the Agents list and message it mid-task. Your prompt queues
  behind the running turn instead of interrupting it.
- **One queue, many machines.** Idle agents pick up queued tasks automatically.
  Rank your machines and cap the task agents each one runs under
  **Settings > Automation > Machines**; work goes to the preferred machine
  first and spills to the next when it is full.
  Pin a task to `linux`, `windows`, or `macos` and it runs on a machine of that
  OS, so platform-specific work is built and tested where it belongs.
- **Agents review each other.** Finished work with file changes can queue
  separate code and documentation reviews, preferring an independent reviewer
  on the other provider. A reviewer that finds a defect sends the task back to
  the agent that wrote it with one comment. Agents settle open points between themselves and
  reassign work they cannot finish. As a last resort, an agent
  asks with `task_ask` and the question appears in the desktop **Questions**
  view while the agent keeps the task.
- **Built to survive restarts.** Tasks, conversations, and permission requests
  are stored on the server. Close the desktop, lose the network, or reboot a
  worker: agents keep running and resume their exact provider session.
- **Native protocols, no terminal scraping.** amux talks to Claude, Codex, and
  Antigravity over their own structured interfaces, so permission prompts,
  cancellation, and session resume all work.
- **Headless or desktop.** A console-only server can run the same worker pools
  as the desktop app. The server needs no display, keychain, or login.
- **Secure by default.** Machines enroll with a peering key that expires in ten
  minutes, then connect over mutual TLS with certificates that renew
  themselves.
- **Agents arrive equipped.** Each agent gets an MCP server with task tools,
  code and knowledge-graph search, and durable memory. Nothing extra to install.

## Get started

> **Existing deployments require an upgrade.** Upgrade the gateway and every
> connected desktop or headless client to the same release before resuming work.
> Back up the server profile or SQLite database first. Standalone servers need
> a YAML configuration and must start with `amux server --config PATH`.
> Follow the [deployment upgrade steps](deploy/README.md#upgrade-an-existing-deployment)
> before restarting an old installation.
> Release B uses a new transcript format. This fleet chose to leave pre-v0.12
> conversations out of the upgrade. Keep tasks, identities, current
> transcripts, and worker journals, including SQLite files with mixed history.

You need Git and at least one signed-in agent CLI
([Claude Code](https://claude.com/claude-code),
[Codex](https://developers.openai.com/codex), or
[Antigravity](https://antigravity.google)) on each machine that runs agents.

Run the same command to install, reinstall, or upgrade. It fetches the
[latest release](https://github.com/nitecon/amux/releases/latest), checks it
against the published checksums, and replaces any existing install in place,
restoring the previous one if anything fails.

Before replacing an existing installation, stop the desktop. On Linux the
script stops and restarts the `amux-server` and `amux-client` systemd units
itself. Use your container deployment procedure to upgrade a container host.

**Linux (x86-64)**: installs to `/opt/amux`, owned by you so amux can update
itself, links `amux` into `/usr/local/bin`, and adds amux to the application
menu. It asks for
sudo to create the directory and link, points existing amux systemd units at
`/usr/local/bin/amux`, and removes an older `~/amux` install.

```sh
curl -fsSL https://raw.githubusercontent.com/nitecon/amux/main/install.sh | sh
```

**macOS (Apple Silicon)**: installs `~/Applications/amux.app`, which Spotlight
and Launchpad find.

```sh
curl -fsSL https://raw.githubusercontent.com/nitecon/amux/main/install-macos.sh | sh
```

**Windows (x86-64, PowerShell)**: installs to `%LOCALAPPDATA%\Programs\amux`, adds it to your user `PATH`, and adds an amux shortcut to the Start menu.

```powershell
irm https://raw.githubusercontent.com/nitecon/amux/main/install.ps1 | iex
```

Prefer to click? Download the archive for your OS from the
[latest release](https://github.com/nitecon/amux/releases/latest) and extract
it. Each bundle holds the desktop app, the `amux` CLI, and the agent tools.
Keep the files together.

To remove an installed release, run `amux uninstall` (`sudo amux uninstall` on
Linux). Your settings and data are kept.

### Your first task

1. **Choose a mode.** On first launch pick **Server** to host everything on
   this machine. That is all a single machine needs.
2. **Add a project.** Click **+** beside **Projects** to open **Add project**.
   Choose **Add Existing Checkout**, or enter a **Git repository URL** and
   choose **Clone at Location**. To enable **Clone in Projects Directory**,
   set the projects directory in **Settings → Workspace**. By default,
   **Settings → Workspace → Auto pull** is enabled: the local client checks
   configured and discovered main repository checkouts at startup and every 15
   minutes, fast-forwarding clean checkouts that are on `origin`'s default
   branch while skipping dirty, busy, non-default, ahead/diverged checkouts and
   any Git worktrees. Clear **Auto pull** there to opt out on this machine.
3. **Queue work.** Choose **New task**, write a title and specification, and
   create it. An idle worker pool slot starts a dedicated task agent with a
   fresh provider session. Your persistent Chat agent stays available.
4. **Drop in.** Open the task's conversation to watch, answer permission
   requests, or send the agent a message.

Want more agents on a project? Open the **Native worker pool** panel, pick a
provider, and choose **Start pool**. A pool runs as many task agents as the
gateway assigns it.

### Add another machine

On the host, open **Settings → Gateway**, enable remote hosting, and choose
**Generate peering key**. On the other machine, install amux, pick **Client**
on first launch, and enter the host's address and the key. Open the same
repository there. Both machines now share one queue, and you
can open either machine's agents from either desktop.

### Run a headless worker

On a machine with a configured client profile, run `amux headless`. Desktop,
headless, and stdio MCP use `~/.amux/config.yaml` for gateway connectivity.
Keep checkout and worker settings in `~/.amux/device.yaml`. The client
registers the stdio MCP server for each managed agent, scoped to its session.

Workers on repository-backed tasks use a managed checkout for each task.
Repositories over the configured Git data limit share the existing
default-branch checkout. See the [Release A rollout and checkout
settings](deploy/README.md#release-a-task-worktrees).

To run the server itself without a desktop, see the
[deployment guide](deploy/README.md) for systemd, Docker, and TLS setup.

## Everyday operations

| I want to… | How |
| --- | --- |
| Update amux | **Settings → Updates**. See [updates](docs/updates.md). |
| Enroll another machine | **Generate peering key** in Settings. |
| Stop approving the same command | Choose **Always allow…** on a permission card. See [tool approval rules](docs/Operations.md#tool-approval-rules). |
| Set the task branch prefix and tool approvals | Under **Work submission settings**. |
| Turn automatic reviews on or off | **Server plugin settings** in the desktop app. |
| Run a saved task on a cron schedule | `amux schedule add`. See [scheduled tasks](docs/Operations.md#scheduled-tasks). |
| Create, list, answer, park, or close tasks from a shell | `amux tasks`. See [tasks from the command line](docs/gateway-cli.md#tasks-from-the-command-line). |
| Host a server for a team | [Deployment guide](deploy/README.md): systemd, Docker, and mTLS enrollment. |

## How it fits together

```text
            ┌──────────────────────────────┐
            │         amux server          │
            │ tasks · conversations · mTLS │
            └──────────────┬───────────────┘
        ┌──────────────────┼───────────────────┐
┌───────┴────────┐ ┌───────┴────────┐ ┌────────┴───────┐
│ Linux desktop  │ │ Windows desktop│ │ headless client│
│ Claude · Codex │ │ Claude · Codex │ │  Codex pool    │
└────────────────┘ └────────────────┘ └────────────────┘
```

The **server** owns the task queue, conversations, and enrollment. A
**client**, either the desktop app or the headless CLI, runs agents in local
checkouts and streams their conversations back. The desktop app can host the
server for you, and the server keeps running after you close the window. A
desktop that is only a client stops its local client when you close it.

## More documentation

- [Operations](docs/Operations.md): CLI reference, worker pools, messaging, and desktop options
- [Deployment](deploy/README.md): standalone server, Docker, systemd, and headless clients
- [Updates](docs/updates.md): updating and release packages
- [Build from source](docs/SourceBuilds.md)
- [Contributing](docs/Contributing.md) and the [coding guidelines](docs/CodingGuidelines.md)
- [Release notes](https://github.com/nitecon/amux/releases)

## License

[Apache 2.0](LICENSE)
