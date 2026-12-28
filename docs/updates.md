# App updates

Use the complete portable bundle from [GitHub Releases](https://github.com/nitecon/amux/releases/latest).
Keep the bundled files together. On Apple Silicon, move the whole `amux.app`
and keep its parent directory writable.

## First upgrade to a helper-free release

If your installed release includes the separate `agent-tools` and `memory`
executables, close the desktop and stop its local client. Download and verify
the complete new bundle from GitHub Releases, then extract it into a fresh
directory or replace the macOS app bundle. Launch Amux from the new installation.
Keep your existing client configuration and gateway data in their current
locations. The updater in the older release requires both helper executables,
so this first upgrade is manual. Later helper-free releases support automatic
updates.

If you are upgrading an existing gateway and its clients, follow the
[deployment upgrade steps](../deploy/README.md#upgrade-an-existing-deployment)
before opening the old database with the new server. A portable bundle update
covers the installation you launch it from. Upgrade separately managed services
and containers through their deployment procedures.

## Automatic updates

Every client checks GitHub for a new release when it starts and every 15
minutes after that, and installs it without asking. This is on by default. To
turn it off on a machine, set `auto_update: false` in `~/.amux/config.yaml`.
A build from source, which has no `update.json` beside it, never updates
itself.

- **Linux and macOS:** the client (`amux headless`, which the desktop also
  starts) installs the release in place. Each running amux process then sees
  the new binary and restarts on it: the client restarts itself, the desktop
  closes and reopens, and the server exits so its service manager starts it
  again. Running agents stop and resume through the restarted client.
- **Windows:** a running executable cannot be replaced, so the desktop does it:
  it stops the local client, closes, and the update helper installs the release
  and reopens amux. A Windows machine that runs only `amux headless` does not
  update itself.

The user running the client must be able to write to the installation
directory; if not, the client logs the reason and tries again at the next check.

## Update and restart

In the desktop app, save any work in running sessions, open **Settings → Updates**,
and choose **Update now**. Amux downloads and verifies the package for your
platform, installs it, and restarts automatically.

The installation directory must be writable by your user and hold the bundle's
own files. If it is not, for example a root-owned copy in `/usr/local/bin` or
an executable replaced by a link, amux reports the reason and keeps running
without changing anything. If your user cannot write to the directory, give your
user write access on Windows or make your user its owner with `chown` on Linux
and macOS. You can also move amux to a directory you own, then update again.

Every package ships a manifest, `update.json`, that lists each file the release
installs with its SHA-256 hash. The updater and the install scripts verify the
package against it, install exactly those files, and keep the manifest in the
installation directory. On the next update, files the installed manifest lists
and the new one does not are removed, so nothing from an earlier release is left
behind. An installation without a manifest predates them: the update removes
its `amux-desktop`, `agent-tools`, and `agent-memory` executables, `BUILD.json`,
and `SHA256SUMS`. Files amux never listed are left alone. On macOS the manifest
is sealed inside `amux.app`, and the app is replaced or removed as a whole.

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
[install script](../README.md#get-started). On Linux it installs the latest
release into `/opt/amux` owned by your user, links `amux`
into `/usr/local/bin`, points the `amux-server` and `amux-client` systemd units
at `/usr/local/bin/amux`, restarts the units that were running, and removes an
older `~/amux` install and its `~/.local/bin/amux` link.

Use `amux update` from a portable installation after closing the desktop and
any local client process. The update subprocess installs the verified bundle
after the command exits.

A running `amux server` notices within a few seconds that its binary was
replaced, shuts down, and exits with an error. The `amux-server` systemd unit
then restarts it on the installed version, so every update path leaves the
gateway on the new release. A server started by hand needs to be started
again. This starts with the release after v0.15.1; restart an older server
once after updating it.

Source builds with the CLI and desktop together in a writable directory can
also update to the stable release. A loose macOS source build installs and opens
the signed `amux.app` beside the source binaries.

Use your package manager to upgrade installations it manages. To switch from
a CI candidate to the stable channel, download and install the complete public
bundle. For a same-host gateway migration, follow the
[gateway cutover procedure](../deploy/README.md).

## Uninstall

`amux uninstall` removes the files `update.json` lists, the manifest, and the
installation directory when nothing else is left in it. It also removes what
the installer added elsewhere: on Linux the `/usr/local/bin/amux` link and the
application menu entry, so run it with `sudo`; on Windows the Start menu
shortcut and the `PATH` entry; on macOS the whole `amux.app`. Settings, data,
and files amux never listed are kept. Stop the desktop and any amux services
first. On Windows the running executable cannot delete itself, so it is moved
to your temporary directory.

## Release packages

Each stable tag publishes these assets together after all three platform jobs pass:

| Platform | Asset |
| --- | --- |
| Linux x86-64 | `amux-linux-x86_64-vMAJOR.MINOR.PATCH.tar.gz` |
| Windows x86-64 | `amux-windows-x86_64-vMAJOR.MINOR.PATCH.zip` |
| macOS Apple Silicon | `amux-macos-aarch64-vMAJOR.MINOR.PATCH.zip` |
| All platforms | `SHA256SUMS` |

Linux and Windows bundles contain the CLI, desktop, model
catalog and build metadata at the archive root. On macOS they are inside
`amux.app`, which is sealed with an ad-hoc code signature. The updater verifies
the download and package integrity before replacing the installation.

To release, push a new `vMAJOR.MINOR.PATCH` tag on a validated commit on
`main`. The [packaging workflow](../.github/workflows/go-packaging.yml) uses
the tag as the package version and generates GitHub release notes from the
commits since the previous published version tag reachable from that commit.
A tag run builds, packages and smoke tests the bundles without running the
test suite, so tag only a commit whose run on `main` is green.
