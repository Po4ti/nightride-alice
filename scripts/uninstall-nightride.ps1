[CmdletBinding()]
param(
    [Parameter(Mandatory)]
    [ValidatePattern('\A[A-Za-z0-9][A-Za-z0-9.-]*\z')]
    [string] $StationHost,

    [ValidateRange(1, 65535)]
    [int] $SshPort = 2222,

    [switch] $Apply,
    [switch] $KeepBackup,
    [switch] $PreviousVersionOnly
)

$ErrorActionPreference = 'Stop'
$device = "root@$StationHost"
$destination = '/data/nightride-voice'
$backup = "$destination.disabled"

if ($KeepBackup -and $PreviousVersionOnly) {
    throw 'Choose either -KeepBackup or -PreviousVersionOnly.'
}

if (!$Apply) {
    Write-Output "Dry run. Would connect to $device on SSH port $SshPort."
    if ($PreviousVersionOnly) {
        Write-Output "Would delete only the previous installation at $backup."
    } elseif ($KeepBackup) {
        Write-Output "Would stop the Nightride voice service and move $destination to $backup."
    } else {
        Write-Output "Would stop the Nightride voice service and delete $destination, $backup, and $destination.backup-before-* installations."
    }
    if (!$PreviousVersionOnly) { Write-Output 'Would remove the Nightride startup script from the station.' }
    return
}

$shellScript = @'
set -eu
dest=/data/nightride-voice
backup=$dest.disabled
mode=$1

exists() { [ -e "$1" ] || [ -L "$1" ]; }

check_installation() {
    dir=$1
    if [ ! -d "$dir" ] || [ -L "$dir" ] ||
       [ ! -f "$dir/nightride-service.sh" ] || [ -L "$dir/nightride-service.sh" ] ||
       [ ! -x "$dir/nightride-voice" ] || [ ! -f "$dir/nightride-voice" ] || [ -L "$dir/nightride-voice" ]; then
        printf 'Expected a Nightride voice installation at %s\n' "$dir" >&2
        return 1
    fi
}

case "$mode" in
    backup)
        if ! exists "$dest"; then
            nightride_autostart disable
            if [ -d "$backup" ] && [ ! -L "$backup" ]; then
                printf 'Nightride voice mod is already disabled. Backup: %s\n' "$backup"
            else
                printf '%s\n' 'Nightride voice mod is not installed.'
            fi
            exit 0
        fi

        if exists "$backup"; then
            printf 'Backup path already exists: %s\n' "$backup" >&2
            exit 1
        fi
        check_installation "$dest"
        sh "$dest/nightride-service.sh" stop
        nightride_autostart disable
        mv "$dest" "$backup"
        printf 'Nightride voice mod removed from active location. Backup: %s\n' "$backup"
        ;;
    purge|previous)
        if [ "$mode" = previous ]; then
            set -- "$backup"
        else
            set -- "$dest" "$backup" "$dest".backup-before-*
        fi
        found=0
        for dir do
            exists "$dir" || continue
            check_installation "$dir"
            found=1
            for entry in "$dir"/* "$dir"/.[!.]* "$dir"/..?*; do
                exists "$entry" || continue
                # The retired clock marker is accepted for removal of older installs.
                case "${entry##*/}" in
                    nightride-voice|nightride-radio.sh|nightride-service.sh|managed-clock|service.pid|service.lock|service.log|service.recovery.lock|clock-restore.pending)
                        if [ -f "$entry" ] && [ ! -L "$entry" ]; then continue; fi
                        ;;
                esac
                printf 'Unexpected entry, deletion skipped: %s\n' "$entry" >&2
                exit 1
            done
        done

        for dir do
            exists "$dir" || continue
            sh "$dir/nightride-service.sh" stop
        done
        if [ "$mode" = purge ]; then nightride_autostart disable; fi
        if [ "$found" -eq 0 ]; then
            printf '%s\n' 'No Nightride files to delete.'
            exit 0
        fi
        for dir do
            exists "$dir" || continue
            rm -f -- "$dir/nightride-voice" "$dir/nightride-radio.sh" "$dir/nightride-service.sh" \
                "$dir/managed-clock" "$dir/service.pid" "$dir/service.lock" "$dir/service.log" \
                "$dir/service.recovery.lock" "$dir/clock-restore.pending"
            rmdir -- "$dir"
            printf 'Deleted Nightride files at %s\n' "$dir"
        done
        ;;
    *) exit 2 ;;
esac
'@

$mode = if ($PreviousVersionOnly) { 'previous' } elseif ($KeepBackup) { 'backup' } else { 'purge' }
$autostart = [IO.File]::ReadAllText((Join-Path $PSScriptRoot 'device/nightride-autostart.sh'))
$payload = [Convert]::ToBase64String([Text.Encoding]::UTF8.GetBytes(("$autostart`n$shellScript").Replace("`r", '')))
$remoteCommand = "printf %s $payload | base64 -d | sh -s -- $mode"
& ssh -o BatchMode=yes -o ConnectTimeout=5 -p $SshPort $device $remoteCommand
if ($LASTEXITCODE -ne 0) {
    throw "Station uninstaller exited with code $LASTEXITCODE."
}
