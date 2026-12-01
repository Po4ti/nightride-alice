[CmdletBinding()]
param(
    [Parameter(Mandatory)]
    [ValidatePattern('\A[A-Za-z0-9][A-Za-z0-9.-]*\z')]
    [string] $StationHost,

    [ValidateRange(1, 65535)]
    [int] $SshPort = 2222,

    [switch] $Apply,
    [switch] $AutostartOnly,

    [string] $Binary = (Join-Path (Split-Path -Parent $PSScriptRoot) '.build/nightride-voice-linux-arm64')
)

$ErrorActionPreference = 'Stop'
$device = "root@$StationHost"
$destination = '/data/nightride-voice'

if (!$Apply) {
    Write-Output "Dry run. Would deploy to ${device}:$destination over SSH port $SshPort."
    if ($AutostartOnly) {
        Write-Output 'Would register the installed Nightride service for startup at boot.'
        return
    }
    Write-Output "Linux ARM64 binary: $Binary"
    Write-Output 'Payload: nightride-voice, nightride-radio.sh, nightride-service.sh.'
    Write-Output 'An existing installation will be preserved. A new installation will start now and at boot.'
    Write-Output 'Would temporarily turn off the firmware clock during radio playback and restore its previous setting on stop.'
    return
}

if (!$AutostartOnly) {
    $binaryBytes = [IO.File]::ReadAllBytes((Resolve-Path -LiteralPath $Binary).Path)
    if ($binaryBytes.Length -lt 64 -or
        [BitConverter]::ToString($binaryBytes, 0, 6) -ne '7F-45-4C-46-02-01' -or
        [BitConverter]::ToUInt16($binaryBytes, 18) -ne 183) {
        throw 'Expected a little-endian Linux ARM64 ELF binary.'
    }
}

$bashInstaller = @'
set -eu
umask 077
dest=/data/nightride-voice
for tool in base64 chmod flock mktemp mv nohup; do
    command -v "$tool" >/dev/null
done
[ "$(uname -m)" = aarch64 ]
[ -x /system/vendor/quasar/maind ]
[ -r /proc/asound/card0/pcm0p/sub0/status ]
if [ -e "$dest" ] || [ -L "$dest" ]; then
    printf 'Installation already exists: %s\n' "$dest" >&2
    exit 1
fi
stage=$(mktemp -d /data/.nightride-voice.XXXXXX)
created=0
trap 'rm -f "$stage/nightride-voice" "$stage/nightride-radio.sh" "$stage/nightride-service.sh"; rmdir "$stage"; if [ "$created" = 1 ]; then rm -f "$dest/nightride-voice" "$dest/nightride-radio.sh" "$dest/nightride-service.sh"; rmdir "$dest"; fi' EXIT
'@

$bashFinish = @'
chmod 700 "$stage/nightride-voice" "$stage/nightride-radio.sh" "$stage/nightride-service.sh"
sh -n "$stage/nightride-radio.sh"
sh -n "$stage/nightride-service.sh"
mkdir "$dest"
created=1
mv "$stage/nightride-voice" "$stage/nightride-radio.sh" "$stage/nightride-service.sh" "$dest/"
rmdir "$stage"
trap - EXIT
sh "$dest/nightride-service.sh" start
nightride_autostart enable
'@

$deviceScripts = Join-Path $PSScriptRoot 'device'
$autostart = [IO.File]::ReadAllText((Join-Path $deviceScripts 'nightride-autostart.sh')).Replace("`r", '')
$fileNames = @('nightride-radio.sh', 'nightride-service.sh')
$ssh = Get-Command ssh -CommandType Application | Select-Object -First 1
$info = [Diagnostics.ProcessStartInfo]::new($ssh.Source)
foreach ($argument in @('-o', 'BatchMode=yes', '-o', 'ConnectTimeout=5', '-p', "$SshPort", $device, 'sh', '-s')) {
    $info.ArgumentList.Add($argument)
}
$info.UseShellExecute = $false
$info.RedirectStandardInput = $true
$process = [Diagnostics.Process]::Start($info)

function Write-Payload {
    param([IO.StreamWriter] $Writer, [string] $Name, [byte[]] $Bytes)

    $Writer.WriteLine(('base64 -d >"$stage/{0}" <<''NIGHTRIDE_PAYLOAD''' -f $Name))
    $encoded = [Convert]::ToBase64String($Bytes)
    for ($offset = 0; $offset -lt $encoded.Length; $offset += 4096) {
        $Writer.WriteLine($encoded.Substring($offset, [Math]::Min(4096, $encoded.Length - $offset)))
    }
    $Writer.WriteLine('NIGHTRIDE_PAYLOAD')
}

try {
    $writer = [IO.StreamWriter]::new($process.StandardInput.BaseStream, [Text.UTF8Encoding]::new($false))
    $writer.NewLine = "`n"
    try {
        $writer.WriteLine($autostart)
        if ($AutostartOnly) {
            $writer.WriteLine('nightride_autostart enable')
        } else {
            $writer.WriteLine($bashInstaller.Replace("`r", ''))
            Write-Payload -Writer $writer -Name 'nightride-voice' -Bytes $binaryBytes
            foreach ($name in $fileNames) {
                $script = [IO.File]::ReadAllText((Join-Path $deviceScripts $name)).Replace("`r", '')
                Write-Payload -Writer $writer -Name $name -Bytes ([Text.Encoding]::UTF8.GetBytes($script))
            }
            $writer.WriteLine($bashFinish.Replace("`r", ''))
        }
    } finally {
        $writer.Dispose()
    }
    $process.WaitForExit()
    if ($process.ExitCode -ne 0) {
        throw "Station installer exited with code $($process.ExitCode)."
    }
} finally {
    $process.Dispose()
}
