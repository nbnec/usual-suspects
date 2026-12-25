# Removes Usual Suspects from this PC: the two SYSTEM tasks, their processes, C:\Program Files\usualsuspects and (after asking)
# C:\ProgramData\usualsuspects with the history in it. Nothing outside those paths is touched. It then prints one command that
# removes the per-user items (they belong to your account, so an elevated script must not reach into them).
# Run in an ELEVATED PowerShell 7 ("Run as administrator"):
#   & '<folder>\uninstall.ps1'              remove everything above (asks before deleting the data folder)
#   & '<folder>\uninstall.ps1' -KeepData    keep C:\ProgramData\usualsuspects and %LOCALAPPDATA%\usualsuspects
#   & '<folder>\uninstall.ps1' -WhatIf      list every step without changing anything (no elevation needed)
param([switch]$WhatIf, [switch]$KeepData)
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
$constableData = 'C:\ProgramData\usualsuspects\constable'
$taskPath   = '\usualsuspects\'
$daybookTask = 'daybook'
$constableTask = 'constable'
$icacls     = "$env:SystemRoot\System32\icacls.exe"
$logman     = "$env:SystemRoot\System32\logman.exe"
$traceSession = 'usualsuspects-kernel-network'   # constable's ETW session; the same name as `session` in constable/main.go
$rootLinkCheck = "First confirm $dataRoot is not a link (LinkType must be empty), in an ELEVATED PowerShell 7 (Run as administrator):  Get-Item -Force '$dataRoot' | Select-Object FullName, Attributes, LinkType"
$keepArg = if ($KeepData) { ' -KeepData' } else { '' }
$rerun = "& '$PSCommandPath'$keepArg"

$common = Join-Path (Split-Path -Parent $PSCommandPath) 'usualsuspects-common.ps1'
if (-not [IO.File]::Exists($common)) { throw "No $common next to uninstall.ps1 (the folder hardening both scripts share); nothing was changed." }
. $common

function Get-WindowProcess { @(Get-Process usualsuspects -ErrorAction SilentlyContinue) }

function Get-UsualSuspectsProcess { @(Get-Process daybook, constable -ErrorAction SilentlyContinue | Where-Object { $_.Path -like "$programDir\*" }) }

# The one command for the user's own account: the Start-menu shortcut, the toast registration and notification-setting keys and (unless -KeepData) the
# window's own folder. Written to be pasted into a normal PowerShell 7 window.
function Get-UserCleanupCommand {
    $c = "[IO.File]::Delete((Join-Path ([Environment]::GetFolderPath('Programs')) 'Usual Suspects.lnk')); " +
        "foreach (`$k in 'Software\Classes\AppUserModelId\usualsuspects.window', 'Software\Microsoft\Windows\CurrentVersion\Notifications\Settings\usualsuspects.window') { [Microsoft.Win32.Registry]::CurrentUser.DeleteSubKeyTree(`$k, `$false) }"
    if (-not $KeepData) { $c += "; `$d = Join-Path `$env:LOCALAPPDATA 'usualsuspects'; if ([IO.Directory]::Exists(`$d)) { [IO.Directory]::Delete(`$d, `$true) }" }
    $c
}

function Show-UninstallPlan {
    '[WhatIf] Usual Suspects uninstall: nothing is changed, and this listing needs no elevation.'
    $win = Get-WindowProcess
    '[WhatIf] window: ' + $(if ($win) { "usualsuspects.exe is running (PID $($win.Id -join ', ')); the real run would REFUSE: close Usual Suspects and rerun" } else { 'no usualsuspects.exe runs' })
    foreach ($n in $daybookTask, $constableTask) {
        $t = Get-ScheduledTask -TaskPath $taskPath -TaskName $n -ErrorAction SilentlyContinue
        "[WhatIf] unregister task $taskPath$n ($(if ($t) { $t.State } else { 'not registered, or not visible from this shell' }))"
    }
    "[WhatIf] end any daybook or constable process that runs from $programDir"
    "[WhatIf] stop the kernel trace session $traceSession (it outlives constable; not-found is ignored): & '$logman' stop $traceSession -ets"
    "[WhatIf] remove the then empty Task Scheduler folder $taskPath (left in place, with a notice, if anything else is in it)"
    "[WhatIf] delete folder $programDir (pinned and checked first: a real folder, not a link, owned by SYSTEM or Administrators)"
    if ($KeepData) { "[WhatIf] keep folder $dataRoot (-KeepData)" }
    else { "[WhatIf] delete folder $dataRoot (the history and state in it are lost; asks first, pinned and checked like the other)" }
    '[WhatIf] then the real run prints this command, for you to run unelevated (a normal PowerShell 7 window, not "Run as administrator"). It removes'
    "[WhatIf]   the Start-menu shortcut Usual Suspects.lnk, the registry keys HKCU\Software\Classes\AppUserModelId\usualsuspects.window and HKCU\Software\Microsoft\Windows\CurrentVersion\Notifications\Settings\usualsuspects.window" + $(if ($KeepData) { '' } else { ', and the folder %LOCALAPPDATA%\usualsuspects (the window''s settings and history)' })
    '[WhatIf]   ' + (Get-UserCleanupCommand)
    '[WhatIf] nothing was changed.'
    "To uninstall for real, in an ELEVATED PowerShell 7 (Run as administrator):  $rerun"
}

if ($WhatIf) { Show-UninstallPlan; return }

# A trap covers the whole script wherever it is written (the missing-common throw above and the -WhatIf listing too): any failure
# is printed with its line breaks, then exit 1, because PowerShell 7's error view joins a multi-line message into one paragraph.
trap { Write-Host $_.Exception.Message -ForegroundColor Red; exit 1 }

'[1/5] checks'
Assert-Elevated $rerun

'[2/5] window'
$win = Get-WindowProcess
if ($win) { throw "usualsuspects.exe is running (PID $($win.Id -join ', ')). Close Usual Suspects and rerun:  $rerun" }

'[3/5] tasks and processes'
foreach ($n in $daybookTask, $constableTask) {
    if (Get-ScheduledTask -TaskPath $taskPath -TaskName $n -ErrorAction SilentlyContinue) {
        Stop-ScheduledTask -TaskPath $taskPath -TaskName $n -ErrorAction SilentlyContinue
        Unregister-ScheduledTask -TaskPath $taskPath -TaskName $n -Confirm:$false
        "unregistered $taskPath$n"
    } else { "$taskPath$n is not registered" }
}
foreach ($p in Get-UsualSuspectsProcess) { Stop-Process -Id $p.Id -Force -ErrorAction SilentlyContinue; "stopped $($p.Name) PID $($p.Id)" }
$end = [DateTime]::UtcNow.AddSeconds(15)
while ((Get-UsualSuspectsProcess) -and [DateTime]::UtcNow -lt $end) { Start-Sleep -Milliseconds 250 }
$left = Get-UsualSuspectsProcess
if ($left) { throw "$($left[0].Name) PID $($left.Id -join ', ') under $programDir did not exit within 15 s; nothing was deleted. Rerun in an ELEVATED PowerShell 7 (Run as administrator):  $rerun" }

# constable's real-time ETW session outlives the process (constable/main.go), so it is stopped by name; one that is not there is fine.
$null = & $logman stop $traceSession -ets 2>&1
"trace session ${traceSession}: " + $(if ($LASTEXITCODE) { "not running (logman exit $LASTEXITCODE), nothing to stop" } else { 'stopped' })

# The tasks are gone; their folder in Task Scheduler is removed too unless something else was put in it.
$ts = New-Object -ComObject Schedule.Service
$ts.Connect()
try {
    $ts.GetFolder('\').DeleteFolder($taskPath.Trim('\'), 0)
    "removed Task Scheduler folder $taskPath"
} catch {
    switch (($_.Exception.HResult -band 0xFFFF)) {
        2 { "Task Scheduler folder $taskPath is already absent" }
        145 { "Task Scheduler folder $taskPath is not empty (something else is registered in it), left in place" }   # 145 = ERROR_DIR_NOT_EMPTY
        default { throw }
    }
}

'[4/5] program folder'
Remove-CheckedFolder $programDir $rerun -AllowInherit -lost 'only the installed programs, which install.ps1 copies again'

'[5/5] data folder'
if ($KeepData) { "kept $dataRoot (-KeepData)" }
else {
    $answer = try { Read-Host "Delete $dataRoot with all daybook history and constable state? This cannot be undone. Type yes to delete, anything else keeps it" } catch { '' }
    if ($answer -eq 'yes') { Remove-CheckedFolder $dataRoot $rerun -lost 'all daybook history and constable state in it is lost' }
    else { "kept $dataRoot; delete it later by running again without -KeepData, or yourself in an ELEVATED PowerShell 7 (Run as administrator, after the link check below):  [IO.Directory]::Delete('$dataRoot', `$true)`n$rootLinkCheck" }
}

'Done. Now remove the per-user items. Run this in a normal (unelevated) PowerShell 7 window, not "Run as administrator":'
Get-UserCleanupCommand
