# Installs or updates Usual Suspects on this PC: the window, the Windows collector (daybook) and the network collector (constable).
#   - copies the files next to this script (usualsuspects.exe, usualsuspects.ico, daybook.exe, constable.exe, whodunit.exe) to
#     C:\Program Files\usualsuspects, after checking each against SHA256SUMS next to it; a mismatch or a missing file stops
#     the install before anything changes
#   - creates and locks C:\ProgramData\usualsuspects (SYSTEM and Administrators full, Users read, nothing inherited), then the
#     folders under it: daybook (history), daybook-stream (the socket the window reads), constable (network state). No user can
#     rename any of them or swap one for a link, so nothing a user controls is written through by SYSTEM
#   - registers two tasks that run as SYSTEM: \usualsuspects\daybook (at boot, and every minute as a supervisor) and
#     \usualsuspects\constable (at boot), starts both and waits to see them produce data
# Run in an ELEVATED PowerShell 7 ("Run as administrator"), signed in to Windows as the account that will use Usual Suspects:
#   & '<folder>\install.ps1'                              install or update
#   & '<folder>\install.ps1' -JobsFile 'C:\path\job-list.psd1'   also tell daybook where the scheduled-job list is (writes jobs_file
#                                                         into C:\ProgramData\usualsuspects\daybook\daybook.conf)
#   & '<folder>\install.ps1' -WhatIf                      list every step without changing anything (no elevation needed)
# Uninstall with uninstall.ps1 in the same folder.
param([switch]$WhatIf, [string]$JobsFile)
if (-not ($PSVersionTable.PSVersion.Major -ge 7)) {
    Write-Host "Usual Suspects needs PowerShell 7; this is Windows PowerShell $($PSVersionTable.PSVersion)."
    Write-Host 'Install it with:  winget install Microsoft.PowerShell'
    Write-Host 'or, without winget (Windows LTSC, Server): the x64 MSI of a 7.6 release (PowerShell-7.6.<n>-win-x64.msi; 7.7 publishes no MSI) from https://github.com/PowerShell/PowerShell/releases'
    Write-Host "Then rerun, in an ELEVATED PowerShell 7 (Run as administrator; start it with pwsh):  & '$PSCommandPath'"
    exit 1
}
$ErrorActionPreference = 'Stop'

# One layout, written the same in daybook, constable, the window and both scripts (deploy_test.go keeps them equal).
$programDir = 'C:\Program Files\usualsuspects'
$dataRoot   = 'C:\ProgramData\usualsuspects'
$daybookData = 'C:\ProgramData\usualsuspects\daybook'
$daybookSock = 'C:\ProgramData\usualsuspects\daybook-stream'
$daybookSockFile = 'C:\ProgramData\usualsuspects\daybook-stream\stream.sock'
$constableData = 'C:\ProgramData\usualsuspects\constable'
$taskPath   = '\usualsuspects\'
$daybookTask = 'daybook'
$constableTask = 'constable'
$icacls     = "$env:SystemRoot\System32\icacls.exe"
$rootLinkCheck = "First confirm $dataRoot is not a link (LinkType must be empty), in an ELEVATED PowerShell 7 (Run as administrator):  Get-Item -Force '$dataRoot' | Select-Object FullName, Attributes, LinkType"
$jobsArg = if ($JobsFile) { " -JobsFile '" + ($JobsFile -replace "'", "''") + "'" } else { '' }
$rerun = "& '$PSCommandPath'$jobsArg"
$here  = Split-Path -Parent $PSCommandPath
$files = @('usualsuspects.exe', 'usualsuspects.ico', 'daybook.exe', 'constable.exe', 'whodunit.exe')
$script:DisabledByUs = @()

$common = Join-Path $here 'usualsuspects-common.ps1'
if (-not [IO.File]::Exists($common)) { throw "No $common next to install.ps1 (the folder hardening both scripts share); nothing was changed. Use a complete Usual Suspects release folder." }
. $common

# Each file listed is hashed and compared with SHA256SUMS ("<hash>  <name>" lines). Returns the wanted hashes and every problem.
function Test-Source {
    $sums = Join-Path $here 'SHA256SUMS'
    $want = @{}
    $bad = @()
    if (-not [IO.File]::Exists($sums)) { return [pscustomobject]@{ Want = $want; Bad = @("there is no SHA256SUMS in $here") } }
    foreach ($l in [IO.File]::ReadAllLines($sums)) {
        if ($l -match '^([0-9A-Fa-f]{64})\s+\*?(.+?)\s*$') { $want[$Matches[2]] = $Matches[1].ToUpperInvariant() }
    }
    foreach ($f in $files) {
        $p = Join-Path $here $f
        if (-not $want.ContainsKey($f)) { $bad += "$f is not listed in $sums"; continue }
        if (-not [IO.File]::Exists($p)) { $bad += "$p is missing"; continue }
        $h = (Get-FileHash -LiteralPath $p -Algorithm SHA256).Hash
        if ($h -ne $want[$f]) { $bad += "$p has SHA256 $h, but SHA256SUMS says $($want[$f])" }
    }
    [pscustomobject]@{ Want = $want; Bad = $bad }
}

function Get-WindowProcess { @(Get-Process usualsuspects -ErrorAction SilentlyContinue) }

function Get-UsualSuspectsProcess { @(Get-Process daybook, constable -ErrorAction SilentlyContinue | Where-Object { $_.Path -like "$programDir\*" }) }

# For the update run (Repair-DaybookOwnerAce): the tree scan, the refusal text that moves the history folder aside and never
# deletes it, the check that accepts the owner's own entry on that folder, and the reset that removes the entry.
# Why the tree under a folder can't be reset as it is, or $null: a link anywhere (never followed), an entry owned by anyone but
# SYSTEM or Administrators, a file with more than one hard link, and with -Acl an entry granting access to anyone else or not
# carrying exactly what it inherits (Get-ChildAclProblem). Walks by hand so a link is seen, not entered.
function Get-TreeProblem([string]$root, [switch]$Acl) {
    # A file with more than one hard link is refused: icacls would change the ACL of every name of it. The count is read from a
    # handle opened on the entry itself (FILE_FLAG_OPEN_REPARSE_POINT), never on what a link points to.
    if (-not ('DaybookLinks.Native' -as [type])) {
        Add-Type -Namespace DaybookLinks -Name Native -MemberDefinition @'
    [DllImport("kernel32.dll", SetLastError = true, CharSet = CharSet.Unicode)]
    static extern Microsoft.Win32.SafeHandles.SafeFileHandle CreateFileW(string name, uint access, uint share, IntPtr sa, uint disposition, uint flags, IntPtr template);
    [StructLayout(LayoutKind.Sequential)] struct BHFI { public uint attr, c0, c1, a0, a1, w0, w1, vol, hi, lo, links, idxHi, idxLo; }
    [DllImport("kernel32.dll", SetLastError = true)]
    static extern bool GetFileInformationByHandle(Microsoft.Win32.SafeHandles.SafeFileHandle h, out BHFI info);
    public static int Count(string path) {
        using (var h = CreateFileW(path, 0x80, 7, IntPtr.Zero, 3, 0x00200000, IntPtr.Zero)) {
            if (h.IsInvalid) return -1;
            BHFI i;
            if (!GetFileInformationByHandle(h, out i)) return -1;
            return (int)i.links;
        }
    }
'@
    }
    $ok = @('S-1-5-18', 'S-1-5-32-544')
    $todo = [Collections.Generic.Stack[string]]::new()
    $todo.Push($root)
    while ($todo.Count) {
        $d = $todo.Pop()
        # A live collector writes and renames files here (daybook: .health-*.tmp every 10 s), so an entry may be gone between the
        # listing and the read: such an entry is skipped, never a reason to refuse (Test-Present false: it no longer exists).
        # One that failed to read but exists may have just been replaced (health.json is), so it is read up to 5 times.
        try { $entries = @([IO.DirectoryInfo]::new($d).EnumerateFileSystemInfos()) }
        catch { if (-not (Test-Present $d)) { continue }; return "$d could not be listed: $($_.Exception.Message)" }
        foreach ($e in $entries) {
            if ($e.Attributes -band [IO.FileAttributes]::ReparsePoint) { return "$($e.FullName) is a link (reparse point)" }
            if ($e -is [IO.FileInfo]) {
                $gone = $false
                for ($try = 1; ($n = [DaybookLinks.Native]::Count($e.FullName)) -lt 1 -and $try -lt 5; $try++) {
                    if ($gone = -not (Test-Present $e.FullName)) { break }
                    Start-Sleep -Milliseconds 20
                }
                if ($gone) { continue }
                if ($n -ne 1) {
                    if (-not (Test-Present $e.FullName)) { continue }
                    return "$($e.FullName) is a file with $n hard links (-1: it could not be opened to count them)"
                }
            }
            $a = $null
            for ($try = 1; -not $a; $try++) {
                try {
                    $a = Get-Acl -LiteralPath $e.FullName -ErrorAction Stop
                    if (-not $a) { throw 'no access list was returned' }
                }
                catch {
                    if (-not (Test-Present $e.FullName)) { break }
                    if ($try -ge 5) { return "$($e.FullName) could not be read: $($_.Exception.Message)" }
                    Start-Sleep -Milliseconds 20
                }
            }
            if (-not $a) { continue }
            $own = $a.GetOwner([Security.Principal.SecurityIdentifier]).Value
            if ($own -notin $ok) { return "$($e.FullName) is owned by $own, not SYSTEM or Administrators" }
            if ($Acl) {
                $bad = Get-ChildAclProblem $a
                if ($bad) { return "$($e.FullName) $bad" }
                $other = @($a.GetAccessRules($true, $true, [Security.Principal.SecurityIdentifier]) | ForEach-Object { $_.IdentityReference.Value } | Where-Object { $_ -notin $ok } | Sort-Object -Unique)
                if ($other) { return "$($e.FullName) grants access to $($other -join ', ')" }
            }
            if ($e -is [IO.DirectoryInfo]) { $todo.Push($e.FullName) }
        }
    }
    $null
}

# What Get-TreeProblem -Acl requires of every entry under the folder after Reset-ChildAcl: it inherits the folder's access list and
# has nothing of its own. Its own function so the check can be tested on entries an unelevated test owns.
function Get-ChildAclProblem($a) {
    $rules = @($a.GetAccessRules($true, $true, [Security.Principal.SecurityIdentifier]))
    if (-not $rules) { return 'has an empty access list' }
    if ($a.AreAccessRulesProtected) { return 'does not inherit its access list' }
    if (@($rules | Where-Object { -not $_.IsInherited })) { return 'has entries of its own (not inherited)' }
    $null
}

# A refusal for the history folder. Unlike Get-FolderRefusal it never prints a delete of the folder: the fix is to move it aside.
function Get-HistoryRefusal([string]$p, [string]$why, [string]$rerun) {
    if ($why -in 'link-dir', 'link-file', 'file') { return (Get-FolderRefusal $p $why $rerun) }
    $elev = 'in an ELEVATED PowerShell 7 (Run as administrator)'
    if ($why -like 'above:*') {
        $why = $why.Substring(7)
        $fix = "Find the link ${elev}:  Get-Item -LiteralPath '$p' -Force | Format-List FullName, LinkType, Target. Do not delete anything through it"
    } else {
        $aside = (Split-Path -Leaf $p) + '.aside-' + (Get-Date -Format 'yyyyMMdd-HHmmss')
        $fix = "To keep it and go on, move it aside (a rename; nothing is deleted) ${elev}:  Rename-Item -LiteralPath '$p' -NewName '$aside'" +
            "`nA folder moved aside is NOT used: Usual Suspects would start with an empty history. To bring it back later, stop the tasks $taskPath$daybookTask and $taskPath$constableTask, " +
            "move $daybookData aside if it exists, rename '$aside' back to '$p', and rerun"
    }
    "Refusing: $p can't be trusted: $why. Nothing in it was changed or deleted.`n$fix`nthen rerun:  $rerun"
}

# Checks the history folder of an installed copy. Returns the problem text or $null, and whether the access list needs the reset.
# Accepted without a problem: SYSTEM and Administrators only, nothing inherited; and the signed-in owner's own account as the one
# extra entry (Explorer's "Continue" adds it, and a reset that stopped half way leaves one), but only when a scan finds no link
# anywhere under it and every file and folder is owned by SYSTEM or Administrators.
function Test-HistoryFolder([string]$owner, [string]$rerun) {
    $reset = $false
    $h = Open-PinnedFolder $daybookData $rerun
    try {
        $why = Get-FolderProblem $h $daybookData @('S-1-5-18', 'S-1-5-32-544')
        if ($why -and $owner -and $why -eq "it grants access to $owner") {
            $tree = Get-TreeProblem $daybookData
            if ($tree) { $why = "$why, and the scan found that $tree" } else { $why = $null; $reset = $true }
        }
    } finally { $h.Dispose() }
    [pscustomobject]@{ Why = $why; Reset = $reset }
}

# The children step of Reset-OwnerAce: every file and folder under $path gets back the access list it inherits from $path, with
# no entry of its own (a child-level owner entry included) and inheritance on. Never /inheritance:r with /T here: a file whose
# entries are all inherited is left with an empty access list, and (OI)(CI) grants do not land on files (seen in a VM test).
# No /C: icacls exits 0 with /C even when an entry failed. An empty folder matches nothing and exits 0.
function Reset-ChildAcl([string]$path, [string]$rerun) {
    $a = @('/reset', '/T', '/L')
    & $icacls "$path\*" @a | Out-Null
    if ($LASTEXITCODE) { throw "icacls $($a -join ' ') on $path\* failed (exit $LASTEXITCODE). Rerun in an ELEVATED PowerShell 7 (Run as administrator):  $rerun" }
}

# Takes the owner's own entry off a folder and everything in it. First the folder itself, without /T: the owner can no longer
# add entries to it. The owner's entry is swapped for (S), synchronize on this folder only, which lets nobody read or write: it
# marks the reset as unfinished, so a rerun after a stop at any later step finds it (Test-HistoryFolder) and starts over. The
# swap is one call, so there is no moment without an entry; /remove:g is in it because /grant:r keeps an entry with other
# inheritance flags. Only then is the tree scanned (links, hard links, foreign owners), and only a clean scan is followed by the
# recursive steps: owner Administrators, then every child back to inheriting the folder's entries (Reset-ChildAcl). /L makes
# icacls act on a link itself, never on what it points to. The re-scan checks that end state, and only then does the (S) entry
# go. The caller pins the folder and has stopped whatever writes in it.
function Reset-OwnerAce([string]$path, [string]$owner, [string]$rerun) {
    foreach ($a in @(@('/setowner', '*S-1-5-32-544'),
            @('/inheritance:r', '/remove:g', "*$owner", '/grant:r', '*S-1-5-18:(OI)(CI)F', '*S-1-5-32-544:(OI)(CI)F', "*${owner}:(S)"))) {
        & $icacls $path @a | Out-Null
        if ($LASTEXITCODE) { throw "icacls $($a -join ' ') on $path failed (exit $LASTEXITCODE). Rerun in an ELEVATED PowerShell 7 (Run as administrator):  $rerun" }
    }
    $pre = Get-TreeProblem $path
    if ($pre) { throw (Get-HistoryRefusal $path "the scan found that $pre" $rerun) }
    $a = @('/setowner', '*S-1-5-32-544', '/T', '/L')
    & $icacls $path @a | Out-Null
    if ($LASTEXITCODE) { throw "icacls $($a -join ' ') on $path failed (exit $LASTEXITCODE). Rerun in an ELEVATED PowerShell 7 (Run as administrator):  $rerun" }
    Reset-ChildAcl $path $rerun
    $tree = Get-TreeProblem $path -Acl
    if ($tree) { throw "After the access list reset, $tree. Rerun in an ELEVATED PowerShell 7 (Run as administrator):  $rerun" }
    & $icacls $path /remove:g "*$owner" | Out-Null   # last: until here a rerun must find it
    if ($LASTEXITCODE) { throw "icacls /remove:g *$owner on $path failed (exit $LASTEXITCODE). Rerun in an ELEVATED PowerShell 7 (Run as administrator):  $rerun" }
    "  reset the access list of $path and everything in it: owner Administrators, SYSTEM and Administrators only"
}

# An update run: the history folder may have gained the owner's own entry again (Explorer's "Continue" does that), which the folder
# check below would refuse as an unknown grant. It is accepted by Test-HistoryFolder (that entry alone, a clean scan) and reset
# by Reset-OwnerAce, with the collectors stopped first because they hold files in it. Any other problem refuses with the
# move-aside text, never with a delete of the history.
function Repair-DaybookOwnerAce([string]$owner, [string]$rerun) {
    if (-not (Test-Present $daybookData)) { return }
    $c = Test-HistoryFolder $owner $rerun
    if ($c.Why) { throw (Get-HistoryRefusal $daybookData $c.Why $rerun) }
    if (-not $c.Reset) { return }
    Stop-Collectors $rerun
    $h = Open-PinnedFolder $daybookData $rerun
    try {
        Reset-OwnerAce $daybookData $owner $rerun
        $why = Get-FolderProblem $h $daybookData @('S-1-5-18', 'S-1-5-32-544')
    } finally { $h.Dispose() }
    if ($why) { throw (Get-HistoryRefusal $daybookData $why $rerun) }
}

# Created locked in one call, like the data root: a folder made first and locked later is open to Users in between.
function Set-ConstableFolder([string]$rerun) {
    if (-not (Test-Present $constableData)) {
        $sec = [Security.AccessControl.DirectorySecurity]::new()
        $sec.SetOwner([Security.Principal.SecurityIdentifier]::new('S-1-5-32-544'))
        $sec.SetAccessRuleProtection($true, $false)
        foreach ($r in @(@('S-1-5-18', 'FullControl'), @('S-1-5-32-544', 'FullControl'), @('S-1-5-32-545', 'ReadAndExecute'))) {
            $sec.AddAccessRule([Security.AccessControl.FileSystemAccessRule]::new([Security.Principal.SecurityIdentifier]::new($r[0]), $r[1], 'ContainerInherit, ObjectInherit', 'None', 'Allow'))
        }
        [IO.FileSystemAclExtensions]::Create([IO.DirectoryInfo]::new($constableData), $sec)
    }
    $h = Open-PinnedFolder $constableData $rerun
    try {
        $why = Get-FolderProblem $h $constableData @('S-1-5-18', 'S-1-5-32-544', 'S-1-5-32-545') -AllowInherit
        if ($why) { throw (Get-FolderRefusal $constableData $why $rerun 'it holds only constable state, which constable writes again') }
        & $icacls $constableData /inheritance:r /grant:r '*S-1-5-18:(OI)(CI)F' '*S-1-5-32-544:(OI)(CI)F' '*S-1-5-32-545:(OI)(CI)RX' | Out-Null
        if ($LASTEXITCODE) { throw "icacls on $constableData failed (exit $LASTEXITCODE). Rerun in an ELEVATED PowerShell 7 (Run as administrator):  $rerun" }
    } finally { $h.Dispose() }
    "state folder ${constableData}: SYSTEM and Administrators full, Users read"
}

# The program folder is admin-only to write (nothing user-writable runs as SYSTEM) and readable by everyone, because the window runs from it.
function Set-ProgramDir([string]$rerun) {
    if (-not (Test-Present $programDir)) {
        $sec = [Security.AccessControl.DirectorySecurity]::new()
        $sec.SetOwner([Security.Principal.SecurityIdentifier]::new('S-1-5-32-544'))
        $sec.SetAccessRuleProtection($true, $false)
        foreach ($r in @(@('S-1-5-18', 'FullControl'), @('S-1-5-32-544', 'FullControl'), @('S-1-5-32-545', 'ReadAndExecute'))) {
            $sec.AddAccessRule([Security.AccessControl.FileSystemAccessRule]::new([Security.Principal.SecurityIdentifier]::new($r[0]), $r[1], 'ContainerInherit, ObjectInherit', 'None', 'Allow'))
        }
        [IO.FileSystemAclExtensions]::Create([IO.DirectoryInfo]::new($programDir), $sec)
    }
    $h = Open-PinnedFolder $programDir $rerun
    try {
        $why = Get-FolderProblem $h $programDir @('S-1-5-18', 'S-1-5-32-544', 'S-1-5-32-545') -AllowInherit
        if ($why) { throw (Get-FolderRefusal $programDir $why $rerun 'it holds only the installed programs, which the installer copies again') }
        & $icacls $programDir /inheritance:r /grant:r '*S-1-5-18:(OI)(CI)F' '*S-1-5-32-544:(OI)(CI)F' '*S-1-5-32-545:(OI)(CI)RX' | Out-Null
        if ($LASTEXITCODE) { throw "icacls on $programDir failed (exit $LASTEXITCODE). Rerun in an ELEVATED PowerShell 7 (Run as administrator):  $rerun" }
    } finally { $h.Dispose() }
    "program folder ${programDir}: SYSTEM and Administrators full, Users read and run"
}

# On an update the running collectors are stopped so their exes can be replaced; their tasks are disabled first, because the
# repeat trigger would relaunch daybook in between. Register-Tasks enables them again; when a run fails or is interrupted
# before that, the main finally does. After a reset of the history folder this runs a second time, so it only adds to the list.
function Stop-Collectors([string]$rerun) {
    foreach ($n in $daybookTask, $constableTask) {
        if (Get-ScheduledTask -TaskPath $taskPath -TaskName $n -ErrorAction SilentlyContinue) {
            Disable-ScheduledTask -TaskPath $taskPath -TaskName $n -ErrorAction Stop | Out-Null
            $script:DisabledByUs += $n
            Stop-ScheduledTask -TaskPath $taskPath -TaskName $n -ErrorAction SilentlyContinue
        }
    }
    foreach ($p in Get-UsualSuspectsProcess) { Stop-Process -Id $p.Id -Force -ErrorAction SilentlyContinue; "stopped $($p.Name) PID $($p.Id)" }
    $end = [DateTime]::UtcNow.AddSeconds(15)
    while ((Get-UsualSuspectsProcess) -and [DateTime]::UtcNow -lt $end) { Start-Sleep -Milliseconds 250 }
    $left = Get-UsualSuspectsProcess
    if ($left) { throw "$($left[0].Name) PID $($left.Id -join ', ') under $programDir did not exit within 15 s. Rerun in an ELEVATED PowerShell 7 (Run as administrator):  $rerun" }
    Start-Sleep 1
}

function Install-Files($want, [string]$rerun) {
    foreach ($f in $files) {
        $dst = Join-Path $programDir $f
        Copy-Item -LiteralPath (Join-Path $here $f) -Destination $dst -Force
        $h = (Get-FileHash -LiteralPath $dst -Algorithm SHA256).Hash
        if ($h -ne $want[$f]) {
            [IO.File]::Delete($dst)   # leave no unverified file for SYSTEM to run
            throw "copy check failed for ${dst}: copy $h, SHA256SUMS $($want[$f]); the copy was deleted. Rerun in an ELEVATED PowerShell 7 (Run as administrator):  $rerun"
        }
        "installed $dst (SHA256 $h)"
    }
}

# Both tasks run as SYSTEM at the highest level, with no time limit, one instance, restart on failure (5 x 1 min), on battery
# too. daybook also repeats every minute without end: restart-on-failure covers a failed start, not an exit, so the repeat is
# its supervisor (a live instance makes the repeat a no-op).
function Register-Tasks {
    $principal = New-ScheduledTaskPrincipal -UserId 'S-1-5-18' -LogonType ServiceAccount -RunLevel Highest
    $settings = New-ScheduledTaskSettingsSet -MultipleInstances IgnoreNew -ExecutionTimeLimit ([Xml.XmlConvert]::ToTimeSpan('PT0S')) -StartWhenAvailable -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries -RestartCount 5 -RestartInterval (New-TimeSpan -Minutes 1)
    $repeat = New-ScheduledTaskTrigger -Once -At ([datetime]'2026-11-03T00:00') -RepetitionInterval (New-TimeSpan -Minutes 1)
    $repeat.Repetition.Duration = ''   # repeat without end
    $defs = @(
        @{ Name = $daybookTask; Action = (New-ScheduledTaskAction -Execute "$programDir\daybook.exe" -Argument 'run'); Triggers = @((New-ScheduledTaskTrigger -AtStartup), $repeat); Text = 'Usual Suspects daybook (this computer''s collector)' }
        @{ Name = $constableTask; Action = (New-ScheduledTaskAction -Execute "$programDir\constable.exe" -Argument "-state $constableData"); Triggers = @((New-ScheduledTaskTrigger -AtStartup)); Text = 'Usual Suspects constable (the network collector)' }
    )
    foreach ($d in $defs) {
        $task = New-ScheduledTask -Action $d.Action -Principal $principal -Settings $settings -Trigger $d.Triggers -Description "$($d.Text); installed by install.ps1"
        Register-ScheduledTask -TaskPath $taskPath -TaskName $d.Name -InputObject $task -Force | Out-Null
        if (-not (Get-ScheduledTask -TaskPath $taskPath -TaskName $d.Name -ErrorAction SilentlyContinue)) { throw "Registration of $taskPath$($d.Name) could not be verified." }
        "registered $taskPath$($d.Name)"
    }
    $script:DisabledByUs = @()   # both are registered again, enabled
    $script:StartedAt = [DateTimeOffset]::UtcNow.ToUnixTimeSeconds()   # step 5 accepts only data written from here on
    foreach ($d in $defs) { Start-ScheduledTask -TaskPath $taskPath -TaskName $d.Name; "started $taskPath$($d.Name)" }
}

# The file's "t" (unix seconds), or $null when the file is missing or half-written.
function Get-JsonTime([string]$file) {
    try {
        $j = Get-Content -LiteralPath $file -Raw -ErrorAction Stop | ConvertFrom-Json
        if ($null -eq $j.t) { return $null }
        [double]$j.t
    } catch { $null }
}

# Step 5: after the tasks started (unix second $since), each collector must write its own data file again, within 3 minutes after
# the 8 s it needs to start: on a computer busy with updates and a virus scan it can take that long. A file written before $since
# (left from the last install) proves nothing, so it never counts.
function Assert-CollectorsProduce([string]$rerun, [long]$since, [int]$settle = 8, [int]$wait = 180) {
    Start-Sleep $settle
    $end = [DateTime]::UtcNow.AddSeconds($wait)
    do {
        $daybookAt = Get-JsonTime "$daybookData\health.json"
        $constableAt = Get-JsonTime "$constableData\constable.json"
        $okDaybook = ($null -ne $daybookAt) -and $daybookAt -ge $since
        $okConstable = ($null -ne $constableAt) -and $constableAt -ge $since
        if ($okDaybook -and $okConstable) { break }
        Start-Sleep 2
    } while ([DateTime]::UtcNow -lt $end)
    "daybook: " + $(if ($okDaybook) { "health.json written $([int]($daybookAt - $since)) s after the start, ok" } else { "no health.json written since the start in $daybookData" })
    "constable:  " + $(if ($okConstable) { "constable.json written $([int]($constableAt - $since)) s after the start, ok" } else { "no constable.json written since the start in $constableData" })
    if (-not ($okDaybook -and $okConstable)) {
        Get-Content -LiteralPath "$daybookData\daybook.log" -Tail 3 -ErrorAction SilentlyContinue
        Get-Content -LiteralPath "$constableData\constable.log" -Tail 3 -ErrorAction SilentlyContinue
        throw "A collector produced no new data within 3 minutes; the tasks stay registered. Look at the logs above and at the tasks in an ELEVATED PowerShell 7 (Run as administrator):  Get-ScheduledTask -TaskPath '$taskPath' | Get-ScheduledTaskInfo | Format-List TaskName, LastRunTime, LastTaskResult   then rerun:  $rerun"
    }
}

# -JobsFile: sets jobs_file in daybook.conf. An existing jobs_file line is replaced (a commented one is not a key), else a line
# is appended, and the file is created when absent. daybook refuses a conf that sets a key twice, so the result is checked for
# one before anything is written.
function Get-JobsFileLines([string]$conf, [string]$path) {
    if (-not [IO.Path]::IsPathRooted($path) -or $path -match '[\r\n]') { throw "-JobsFile must be a full path on one line, such as C:\jobs\job-list.psd1; nothing was changed." }
    $lines = [Collections.Generic.List[string]]::new()
    if ([IO.File]::Exists($conf)) { foreach ($l in [IO.File]::ReadAllLines($conf)) { $lines.Add($l) } }
    $new = "jobs_file=$path"
    $done = $false
    for ($i = 0; $i -lt $lines.Count; $i++) {
        if ($lines[$i] -match '^\s*jobs_file\s*=') { $lines[$i] = $new; $done = $true }
    }
    if (-not $done) { $lines.Add($new) }
    $keys = @($lines | Where-Object { $_.Trim() -and -not $_.TrimStart().StartsWith('#') } | ForEach-Object { ($_ -split '=', 2)[0].Trim() })
    $dup = @($keys | Group-Object | Where-Object { $_.Count -gt 1 } | ForEach-Object { $_.Name })
    if ($dup) { throw "$conf has $($dup -join ', ') set twice, which daybook refuses; nothing was changed. Remove the extra line and rerun." }
    , $lines
}

function Set-JobsFile([string]$conf, [string]$path) {
    $lines = Get-JobsFileLines $conf $path
    [IO.File]::WriteAllLines($conf, $lines, [Text.UTF8Encoding]::new($false))
    "jobs_file = $path in $conf"
}

function Show-InstallPlan {
    '[WhatIf] Usual Suspects install: nothing is changed, and this listing needs no elevation.'
    $o = Get-OwnerSid
    '[WhatIf] [1/6] checks: ' + $(if (Test-Elevated) { 'this shell is elevated' } else { 'this shell is not elevated; the real run needs an ELEVATED PowerShell 7 (Run as administrator)' })
    "[WhatIf]   owner: $($o.User) $($o.Sid); this shell runs as $($o.Me)" + $(if ($o.Refuse) { ". The real run would REFUSE: $($o.Refuse)" } else { ': same account, ok' })
    $chk = Test-Source
    if ($chk.Bad) { foreach ($b in $chk.Bad) { Write-Warning "the real run would STOP before changing anything: $b" } }
    else { "[WhatIf]   all $($files.Count) files in $here match SHA256SUMS" }
    $win = Get-WindowProcess
    '[WhatIf] [2/6] window: ' + $(if ($win) { "usualsuspects.exe is running (PID $($win.Id -join ', ')); the real run would STOP: close Usual Suspects and rerun" } else { 'no usualsuspects.exe runs' })
    $owner = if ($o.Sid) { $o.Sid } else { '<owner SID>' }
    '[WhatIf] [3/6] install:'
    if (Test-Present $dataRoot) {
        $h = Open-PinnedFolder $dataRoot "$rerun -WhatIf"
        try { $why = Get-FolderProblem $h $dataRoot $null -AllowInherit } finally { $h.Dispose() }
        "[WhatIf]   $dataRoot exists: " + $(if ($why) { "the real run would REFUSE: $why" } else { 'checks pass' })
    } else { "[WhatIf]   $dataRoot (new: created owned by Administrators)" }
    if (Test-Present $daybookData) {
        try {
            $c = Test-HistoryFolder $o.Sid "$rerun -WhatIf"
            "[WhatIf]   $daybookData (history) exists: " + $(if ($c.Why) { "the real run would REFUSE and print how to move it aside (never a delete): $($c.Why)" }
                elseif ($c.Reset) { 'it carries the owner entry (Explorer''s Continue, or a reset that stopped half way): the real run stops the collectors, then resets its access list (icacls /setowner, then /inheritance:r /remove:g owner /grant:r SYSTEM and Administrators, and owner (S), which only marks the reset as unfinished; on the folder only) and, after a clean scan, every child''s (icacls /setowner Administrators /T /L, then icacls <folder>\* /reset /T /L: each inherits the folder''s entries), then re-scans, and only then takes that last entry off the folder (/remove:g owner)' }
                else { 'checks pass' })
        } catch { "[WhatIf]   $daybookData (history) could not be checked from this shell ($($_.Exception.Message)); the real run checks it" }
    }
    "[WhatIf]   lock it (pinned, before any folder under it): & '$icacls' '$dataRoot' '/inheritance:r' '/grant:r' '*S-1-5-18:(OI)(CI)F' '*S-1-5-32-544:(OI)(CI)F' '*S-1-5-32-545:(OI)(CI)RX'"
    foreach ($f in Get-FolderPlan $owner) {
        "[WhatIf]   folder $($f.Path) ($(if (Test-Present $f.Path) { 'exists: used only if it is a real folder, owned by SYSTEM or Administrators, not inheriting and granting nobody else; never repaired' } else { 'new' })): $($f.Note)"
        foreach ($a in $f.Steps) { "[WhatIf]     & '$icacls' '$($f.Path)' $(($a | ForEach-Object { "'$_'" }) -join ' ')" }
    }
    "[WhatIf]   folder ${constableData}: SYSTEM and Administrators full, Users read"
    if ($JobsFile) {
        try { $null = Get-JobsFileLines "$daybookData\daybook.conf" $JobsFile; '[WhatIf]   -JobsFile is valid: the conf it would produce has no repeated key' }
        catch { "[WhatIf]   -JobsFile: the real run would REFUSE in step 1, before anything changes: $($_.Exception.Message)" }
        "[WhatIf]   set jobs_file = $JobsFile in $daybookData\daybook.conf (replaces an existing jobs_file line, else appends)" }
    "[WhatIf]   folder ${programDir}: SYSTEM and Administrators full, Users read and run"
    "[WhatIf]   stop $taskPath$daybookTask and $taskPath$constableTask if registered (disable, stop, end their processes), then copy and re-hash:"
    foreach ($f in $files) { "[WhatIf]     $f -> $programDir\$f" }
    "[WhatIf] [4/6] register $taskPath$daybookTask (daybook.exe run; SYSTEM, highest; at boot + every 1 min; restart 5 x 1 min; no time limit; on battery) and $taskPath$constableTask (constable.exe -state $constableData; same, at boot only); start both"
    "[WhatIf] [5/6] wait 8 s, then up to 3 minutes for fresh $daybookData\health.json and $constableData\constable.json (each must contain data written after the tasks start; older data never counts); on failure stop"
    "[WhatIf] [6/6] open $programDir\usualsuspects.exe through explorer.exe (unelevated, as the signed-in user); the window adds itself to the Start menu. If it has not started within 15 s, print how to open it once by hand"
    '[WhatIf] nothing was changed.'
    "To install for real, in an ELEVATED PowerShell 7 (Run as administrator), signed in as the owner:  $rerun"
}

if ($WhatIf) { Show-InstallPlan; return }

try {
    '[1/6] checks: elevation, owner account, source files'
    Assert-Elevated $rerun
    $o = Get-OwnerSid
    Assert-Owner $o $rerun   # before anything is stopped
    $chk = Test-Source
    if ($chk.Bad) { throw "Refusing, nothing was changed:`n  $($chk.Bad -join "`n  ")`nUse a complete Usual Suspects release folder, then rerun:  $rerun" }
    if ($JobsFile) { $null = Get-JobsFileLines "$daybookData\daybook.conf" $JobsFile }   # refused here, before anything is stopped

    '[2/6] window'
    $win = Get-WindowProcess
    if ($win) { throw "usualsuspects.exe is running (PID $($win.Id -join ', ')); no file is replaced while it runs. Close Usual Suspects and rerun:  $rerun" }

    '[3/6] install (can pause for a minute on a busy computer)'
    Set-DataRoot $rerun   # before any folder under it is made or checked
    Repair-DaybookOwnerAce $o.Sid $rerun   # an update run: the owner's own entry on the history folder is reset, not refused
    foreach ($f in Get-FolderPlan $o.Sid) { Set-DaybookFolder $f $rerun }
    Set-ConstableFolder $rerun
    if ($JobsFile) { Set-JobsFile "$daybookData\daybook.conf" $JobsFile }
    Set-ProgramDir $rerun
    Stop-Collectors $rerun
    Install-Files $chk.Want $rerun

    '[4/6] register and start the tasks'
    Register-Tasks

    '[5/6] check that both collectors produce data (up to 3 minutes on a busy computer)'
    Assert-CollectorsProduce $rerun $script:StartedAt
} catch {
    # Printed here, not rethrown: PowerShell 7's error view joins a multi-line message into one paragraph.
    Write-Host $_.Exception.Message -ForegroundColor Red
    if (-not $_.Exception.Message.Contains($rerun)) { Write-Host "Failed. After fixing the cause, rerun in an ELEVATED PowerShell 7 (Run as administrator):  $rerun" }
    exit 1
} finally {
    # Here and not in the catch, which Ctrl+C skips. After Register-Tasks the list is empty.
    foreach ($n in $script:DisabledByUs) { Enable-ScheduledTask -TaskPath $taskPath -TaskName $n -ErrorAction SilentlyContinue | Out-Null }
}

'[6/6] done; opening Usual Suspects as the signed-in user, which adds it to the Start menu'
# Explorer starts it unelevated as the desktop user (Assert-Owner checked that is the owner), so the window writes the
# per-user shortcut itself (startupIdentity); this elevated shell would write it with the wrong token.
$winExe = "$programDir\usualsuspects.exe"
try { Start-Process -FilePath "$env:SystemRoot\explorer.exe" -ArgumentList "`"$winExe`"" } catch { }
$until = (Get-Date).AddSeconds(15)
while (-not (Get-WindowProcess) -and (Get-Date) -lt $until) { Start-Sleep -Milliseconds 500 }
if (Get-WindowProcess) { 'Usual Suspects is open and in the Start menu (search "Usual Suspects").' }
else { "Usual Suspects did not open within 15 s. Open it once from $winExe (a normal double-click, not Run as administrator); it then adds itself to the Start menu." }
