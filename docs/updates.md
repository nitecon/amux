# App updates

Use the complete portable bundle from [GitHub Releases](https://github.com/nitecon/amux/releases/latest).
Keep the bundled files together. On Apple Silicon, move the whole `amux.app`
and keep its parent directory writable.

If you are upgrading an existing gateway and its clients, follow the
[deployment upgrade steps](../deploy/README.md#upgrade-an-existing-deployment)
before opening the old database with the new server. A portable bundle update
covers the installation you launch it from. Upgrade separately managed services
and containers through their deployment procedures.

## Update and restart

In the desktop app, save any work in running sessions, open **Settings → Updates**,
and choose **Update now**. Amux downloads and verifies the package for your
platform, installs it, and restarts automatically.

The installation directory must be writable by your user and hold the bundle's
own files. If it is not, for example a root-owned copy in `/usr/local/bin` or
bundled tools replaced by links, amux reports the reason and keeps running
without changing anything. If your user cannot write to the directory, give your
user write access on Windows or make your user its owner with `chown` on Linux
and macOS. You can also move amux to a directory you own, then update again.

If the installation fails after the desktop has closed, amux reopens the
previous version and shows the reason. If amux cannot reopen, the reason is
shown the next time you open the desktop. The helper writes the report to
`install.log` beside the downloaded package in the amux update cache. The
desktop keeps it as `install.reported.log` once it shows the failure.

The upfront checks and desktop failure notice start with the release after
v0.9.1. In the Go desktop releases v0.9.0 and v0.9.1, amux says it is
restarting, then closes so the update helper can install the package. If
installation fails, amux stays closed and the old version is still installed
when you open it again. The helper records the reason in `install.log` beside
the downloaded package in the amux update cache.

Before updating from v0.9.0 or v0.9.1, check that your user can write to the
installation directory. Give your user write access on Windows, use `chown`
to make your user the owner on Linux and macOS, or move amux to a directory
you own. You can also close amux and rerun the
[install script](../README.md#get-started), which installs the latest release
in your home directory. The install script does not remove the old
copy: a `/usr/local/bin/amux` stays on your `PATH`, and a systemd service
started from it (see the [deployment guide](../deploy/README.md)) keeps running
the old version. After moving to the home-directory installation, stop that
service so nothing connects to the old server. Then remove the old copy, or put
`~/amux` first on your `PATH`, so you launch the new installation.

If you are still running the previous desktop, use its update bell, choose
**Update now**, then choose **Restart amux**. The first release built from the
rebuild uses the same public release channel and package layout.

Use `amux update` from a portable installation after closing the desktop and
any local client process. The update subprocess installs the verified bundle
after the command exits.

Source builds with the CLI and desktop together in a writable directory can
also update to the stable release. A loose macOS source build installs and opens
the signed `amux.app` beside the source binaries.

Use your package manager to upgrade installations it manages. To switch from
a CI candidate to the stable channel, download and install the complete public
bundle. For a same-host gateway migration, follow the
[gateway cutover procedure](../deploy/README.md).

## Automatic updates

An operator can let the whole fleet move to the newest release unattended. It
is off by default and is turned on in one place, the server settings:

```yaml
auto-update: true
```

Restart the server to apply the setting. Enrolled clients read it from the
gateway through the same authenticated request that loads their other fleet
settings, at startup and again before each update check. A device can opt out
with `auto_update: false` in `$HOME/.amux/device.yaml`; a device cannot turn
auto update on when the server has it off.

Automatic updates start with the first release that contains them. Earlier
installations, including v0.13.5 and v0.13.6, must be moved to that release
once with **Update now**, `amux update`, or the install script.

### What a client does

A running client (`amux headless`, including the local client that the desktop
starts) checks GitHub for a newer stable release one minute after it starts and
then every hour. When there is one, it downloads and verifies the package and
installs it into its own installation directory with the same checks as
`amux update`. The client keeps working on the old version while this happens.

It then restarts itself on the new version, but only between provider turns:
while any worker has a prompt claimed or running, the client waits and looks
again every few seconds. New prompts that arrive during the restart stay queued
and are picked up by the restarted client, which resumes the same tasks and
provider sessions through the normal recovery path. On Linux and macOS the
client replaces its own process and keeps its process ID, so a service manager
sees one uninterrupted service. On Windows it starts a new process with the
same arguments and output and the old one exits with status 0.

The desktop window follows its local client. Once the client runs the new
version, the desktop shows a system notification ("Amux was updated to v… and
is restarting") and reopens itself.

Only a release installation updates itself: `BUILD.json` beside the executable
must describe exactly the running binary. Source builds and CI candidates are
never changed, and a client never moves to an older or equal version.

If the check, the download, the verification or the installation fails, the
client keeps running its current version, records the failure (see below) and
tries again at the next hourly check. A release that fails verification is
downloaded again on each of those checks until a newer release is published.

### What the server does

With `auto-update: true` the server runs an `update` controller on its
reconciliation clock. The server is out of date when the executable on disk is
no longer the one the process started from. When that happens it records the
restart, shuts down cleanly and exits with status 0. Its supervisor must start
it again; see [Operations](Operations.md#automatic-server-restart) for the
systemd setting.

The new executable gets on disk in one of two ways:

- A server that runs from a portable release directory which its own account
  can write installs the newest stable release itself, on the same schedule
  and with the same verification as a client.
- Any other server, such as the root-owned `/usr/local/bin/amux` of the
  provided systemd unit, never downloads anything. It restarts at its next
  hourly check after an operator or a deployment tool replaces its executable.

The server leaves at most once for each new executable. If the supervisor
starts the old executable again, the server records a failure and keeps running
until an operator restarts it on the installed version.

### Seeing what happened

Each process reports to its gateway when it starts on a version (`running`),
starts installing a release (`attempt`), finishes (`installed`) or fails
(`failed`, with the reason), leaves for the new executable (`restarting`) and
comes back on it (`restarted`, with the old and new version). A report is
saved before the gateway acknowledges it, and a repeated report is saved once.

```bash
amux update status
```

prints the gateway's `auto-update` setting, the latest report of every
installation (`installations`, which shows the version each one runs) and the
recent reports (`events`). The same data is served by `GET /v1/updates`.
Recent reports follow the gateway's event retention and are removed after
about a day; the latest report of each installation is kept. Only installations
with automatic updates on report here.

## Release packages

Each stable tag publishes these assets together after all three platform jobs pass:

| Platform | Asset |
| --- | --- |
| Linux x86-64 | `amux-linux-x86_64-vMAJOR.MINOR.PATCH.tar.gz` |
| Windows x86-64 | `amux-windows-x86_64-vMAJOR.MINOR.PATCH.zip` |
| macOS Apple Silicon | `amux-macos-aarch64-vMAJOR.MINOR.PATCH.zip` |
| All platforms | `SHA256SUMS` |

Release v0.12.0 also publishes a separate checksummed transcript importer for
each platform. The assets are `amux-migrate-v0.12.0-linux-x86_64`,
`amux-migrate-v0.12.0-windows-x86_64.exe`, and
`amux-migrate-v0.12.0-macos-aarch64`. Use the binary for the host holding
the gateway database. See the [cutover procedure](../deploy/README.md#release-b-transcript-cutover).

Linux and Windows bundles contain the CLI, desktop, bundled tools, model
catalog and build metadata at the archive root. On macOS they are inside
`amux.app`, which is sealed with an ad-hoc code signature. The updater verifies
the download and package integrity before replacing the installation.

To release, push a new `vMAJOR.MINOR.PATCH` tag on a validated commit on
`main`. The [packaging workflow](../.github/workflows/go-packaging.yml) uses
the tag as the package version and generates GitHub release notes from the
commits since the previous published version tag reachable from that commit.
