# Install or upgrade amux on Windows (x86-64) from the latest GitHub release.
#   irm https://raw.githubusercontent.com/nitecon/amux/main/install.ps1 | iex
$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'

$repo = 'nitecon/amux'
$dir  = Join-Path $env:LOCALAPPDATA 'Programs\amux'
$earlier = Join-Path $env:LOCALAPPDATA 'amux'
$guide = "https://github.com/$repo/blob/main/deploy/README.md#upgrade-an-existing-deployment"

Write-Warning "Upgrading? Stop the desktop, gateway, and headless clients and back up server state first. See $guide"

if (Get-Process -Name amux -ErrorAction SilentlyContinue) {
    throw 'Stop the amux desktop, gateway, and headless client processes before installing or upgrading.'
}

$tag     = (Invoke-RestMethod "https://api.github.com/repos/$repo/releases/latest").tag_name
$base    = "https://github.com/$repo/releases/download/$tag"
$archive = "amux-windows-x86_64-$tag.zip"
Write-Host "Installing amux $tag into $dir"

# Stage next to the install so moves stay on one volume.
$tmp = Join-Path $env:LOCALAPPDATA ".amux-install-$([Guid]::NewGuid())"
$bundle = Join-Path $tmp 'bundle'
$old = Join-Path $tmp 'old'
New-Item -ItemType Directory -Path $bundle, $old | Out-Null
$keepTmp = $false
try {
    $zip = Join-Path $tmp $archive
    Invoke-WebRequest "$base/$archive" -OutFile $zip -UseBasicParsing
    $sums = Join-Path $tmp 'SHA256SUMS'
    Invoke-WebRequest "$base/SHA256SUMS" -OutFile $sums -UseBasicParsing
    $line = Get-Content $sums | Where-Object { $_ -match " $([regex]::Escape($archive))$" } | Select-Object -First 1
    if (-not $line) { throw "No checksum published for $archive" }
    if (($line -split '\s+')[0] -ne (Get-FileHash $zip -Algorithm SHA256).Hash) {
        throw "Checksum mismatch for $archive"
    }

    # Stage and verify the whole bundle before touching the existing install.
    # Its update.json lists every file the release installs.
    Expand-Archive $zip -DestinationPath $bundle
    $manifest = Get-Content (Join-Path $bundle 'update.json') -Raw | ConvertFrom-Json
    foreach ($file in $manifest.files) {
        if ($file.sha256 -ne (Get-FileHash (Join-Path $bundle $file.path) -Algorithm SHA256).Hash) {
            throw "Bundle file $($file.path) failed checksum verification"
        }
    }
    $files = @($manifest.files.path) + 'update.json'

    # The installed update.json lists what the previous release put here. An
    # install without one predates manifests and holds the legacy files.
    $legacy = 'amux-desktop.exe', 'agent-tools.exe', 'agent-memory.exe', 'BUILD.json', 'SHA256SUMS'
    $previous = $legacy
    $installedManifest = Join-Path $dir 'update.json'
    if (Test-Path $installedManifest) {
        $previous = @((Get-Content $installedManifest -Raw | ConvertFrom-Json).files.path)
    }

    # Move each manifest file into place, moving any existing copy aside first,
    # then move aside what the previous release installed and this one does not.
    # Other files in the install directory are untouched.
    New-Item -ItemType Directory -Path $dir -Force | Out-Null
    $installed = @()
    try {
        foreach ($name in $files) {
            $target = Join-Path $dir $name
            if (Test-Path $target) { Move-Item $target $old }
            Move-Item (Join-Path $bundle $name) $dir
            $installed += $target
        }
        foreach ($name in $previous) {
            $target = Join-Path $dir $name
            if (($files -notcontains $name) -and (Test-Path $target)) { Move-Item $target $old }
        }
    } catch {
        try {
            foreach ($target in $installed) { Remove-Item $target -Force }
            Get-ChildItem $old | Move-Item -Destination $dir
        } catch {
            $keepTmp = $true
            throw "Install failed and rollback did not finish; previous files are in $old"
        }
        throw "Install failed; the previous amux install was restored. $_"
    }

    # Remove the earlier install from the directory that also holds the update
    # cache, so nothing launches a stale copy.
    $stale = $files + $legacy
    $earlierManifest = Join-Path $earlier 'update.json'
    if (Test-Path $earlierManifest) {
        $stale += @((Get-Content $earlierManifest -Raw | ConvertFrom-Json).files.path)
    }
    foreach ($name in $stale) {
        Remove-Item (Join-Path $earlier $name) -Force -ErrorAction SilentlyContinue
    }
} finally {
    if (-not $keepTmp) { Remove-Item $tmp -Recurse -Force -ErrorAction SilentlyContinue }
}

# Put the install directory on the user's PATH, and on this session's.
$userPath = [Environment]::GetEnvironmentVariable('Path', 'User')
$entries = @($userPath -split ';' | Where-Object { $_ })
if ($entries -notcontains $dir) {
    [Environment]::SetEnvironmentVariable('Path', (($entries + $dir) -join ';'), 'User')
}
if (($env:Path -split ';') -notcontains $dir) { $env:Path = "$env:Path;$dir" }

# Add a Start menu shortcut so amux can be started without a terminal.
$link = Join-Path ([Environment]::GetFolderPath('Programs')) 'amux.lnk'
$shortcut = (New-Object -ComObject WScript.Shell).CreateShortcut($link)
$shortcut.TargetPath = Join-Path $dir 'amux.exe'
$shortcut.WorkingDirectory = $env:USERPROFILE
$shortcut.Save()

Write-Host "amux $tag installed. Start it from the Start menu or with: amux"
Write-Host "For a standalone server, update the service binary and start it with amux server --config PATH. See $guide"
