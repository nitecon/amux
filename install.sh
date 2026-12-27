#!/bin/sh
# Install or upgrade amux on Linux (x86-64) from the latest GitHub release.
#   curl -fsSL https://raw.githubusercontent.com/nitecon/amux/main/install.sh | sh
# Installs into /opt/amux, owned by the installing user so amux can update
# itself, links the command into /usr/local/bin, adds an application menu
# entry, and restarts amux services.
set -eu

repo=nitecon/amux
dir=/opt/amux
bin=/usr/local/bin
apps=/usr/local/share/applications
units="amux-server.service amux-client.service"

[ "$(uname -s)" = Linux ] || { echo "install.sh supports Linux only; use install-macos.sh or install.ps1" >&2; exit 1; }
[ "$(uname -m)" = x86_64 ] || { echo "amux releases support Linux x86-64 only" >&2; exit 1; }

sudo=""
[ "$(id -u)" -eq 0 ] || sudo=sudo

guide="https://github.com/$repo/blob/main/deploy/README.md#upgrade-an-existing-deployment"
echo "Upgrading? Stop the desktop and back up server state first. See $guide" >&2

tag=$(curl -fsSL -o /dev/null -w '%{url_effective}' "https://github.com/$repo/releases/latest" | sed 's|.*/||')
base="https://github.com/$repo/releases/download/$tag"
archive="amux-linux-x86_64-$tag.tar.gz"
echo "Installing amux $tag into $dir"

$sudo mkdir -p "$dir"
$sudo chown "$(id -un):$(id -gn)" "$dir"
tmp=$(mktemp -d "$dir/.amux-install-XXXXXX")
trap 'rm -rf "$tmp"' EXIT

curl -fsSL -o "$tmp/$archive" "$base/$archive"
curl -fsSL -o "$tmp/SHA256SUMS" "$base/SHA256SUMS"
(cd "$tmp" && grep " $archive\$" SHA256SUMS | sha256sum -c -)

# The bundle's update.json lists every file the release installs. Print the
# paths, or with "sums" the hash and path of each file for sha256sum.
manifest() {
  sed -n -e 's/^ *"path": "\(.*\)",*$/\1/p' -e 's/^ *"sha256": "\(.*\)",*$/\1/p' "$1" |
    if [ "${2-}" = sums ]; then paste - - | awk '{print $2 "  " $1}'; else awk 'NR % 2' | tr '\n' ' '; fi
}

# Stage and verify the whole bundle before touching the existing install.
mkdir "$tmp/bundle" "$tmp/old"
tar -xzf "$tmp/$archive" -C "$tmp/bundle"
[ -f "$tmp/bundle/update.json" ] || { echo "release archive has no update.json" >&2; exit 1; }
(cd "$tmp/bundle" && manifest update.json sums | sha256sum -c --quiet -)
files="$(manifest "$tmp/bundle/update.json")update.json"

# The installed update.json lists what the previous release put here. An install
# without one predates manifests and holds the legacy files.
previous="amux-desktop agent-tools agent-memory BUILD.json SHA256SUMS"
[ ! -f "$dir/update.json" ] || previous=$(manifest "$dir/update.json")

# Stop the services that run amux so they restart on the new binary.
active=""
for unit in $units; do
  if systemctl is-active --quiet "$unit" 2>/dev/null; then
    $sudo systemctl stop "$unit"
    active="$active $unit"
  fi
done

# Rename each manifest file into place, moving any existing copy aside first,
# then move aside what the previous release installed and this one does not.
# Other files in $dir are untouched.
installed=""
replace() {
  for name in $files; do
    if [ -e "$dir/$name" ]; then mv -f "$dir/$name" "$tmp/old/" || return 1; fi
    mv -f "$tmp/bundle/$name" "$dir/" || return 1
    installed="$installed $name"
  done
  for name in $previous; do
    case " $files " in *" $name "*) continue ;; esac
    if [ -e "$dir/$name" ]; then mv -f "$dir/$name" "$tmp/old/" || return 1; fi
  done
}
rollback() {
  for name in $installed; do rm -f "$dir/$name" || return 1; done
  for file in "$tmp/old"/*; do
    [ -e "$file" ] || continue
    mv -f "$file" "$dir/" || return 1
  done
}

if ! replace; then
  if rollback; then
    echo "Install failed; the previous amux install was restored." >&2
  else
    trap - EXIT
    echo "Install failed and rollback did not finish; previous files are in $tmp/old" >&2
  fi
  for unit in $active; do $sudo systemctl start "$unit" || true; done
  exit 1
fi

$sudo ln -sfn "$dir/amux" "$bin/amux"
# Add amux to the application menu.
$sudo mkdir -p "$apps"
$sudo tee "$apps/amux.desktop" >/dev/null <<EOF
[Desktop Entry]
Type=Application
Name=amux
Comment=Run and supervise coding agents
Exec=$bin/amux
Icon=$dir/amux.png
Terminal=false
Categories=Development;
EOF
# Drop a link an earlier release made to an executable that is gone.
if [ -L "$bin/amux-desktop" ] && [ ! -e "$bin/amux-desktop" ]; then $sudo rm -f "$bin/amux-desktop"; fi

# Remove the earlier per-user layout so nothing launches a stale copy.
rm -f "$HOME/.local/bin/amux"
if [ -d "$HOME/amux" ]; then
  for name in $installed; do rm -f "$HOME/amux/$name"; done
  rmdir "$HOME/amux" 2>/dev/null || true
fi

# Point existing amux units at the linked command, then restart them.
reload=""
for unit in $units; do
  path=/etc/systemd/system/$unit
  [ -f "$path" ] || continue
  $sudo sed -i -E \
    -e "s#^ExecStart=[^ ]*/amux( |\$)#ExecStart=$bin/amux\\1#" \
    -e "s#$HOME/\\.local/bin:##g" "$path"
  reload=1
done
if [ -n "$reload" ]; then $sudo systemctl daemon-reload; fi
for unit in $active; do $sudo systemctl start "$unit"; done

echo "amux $tag installed. Start the desktop with: amux"
[ -z "$active" ] || echo "Restarted:$active"
