# Shared by install.ps1 and uninstall.ps1, which dot-source it after their PowerShell 7 check. It holds the folder hardening:
# every folder SYSTEM writes to or runs from is opened (pinned), checked and locked before anything is put in it, so no
# user can swap it for a link or plant a file in it. Nothing here names a path of its own; the including script defines first
#   $dataRoot (the data folder), $daybookData and $daybookSock (the daybook folders under it), $rootLinkCheck (the printed first step
#   of every refusal) and $icacls (the full path of icacls.exe).

function Test-Elevated {
    ([Security.Principal.WindowsPrincipal][Security.Principal.WindowsIdentity]::GetCurrent()).IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)
}

function Assert-Elevated([string]$cmd) {
    if (-not (Test-Elevated)) { throw "Not elevated: open PowerShell 7 with ""Run as administrator"" (signed in as the owner) and run:  $cmd" }
}

# The account of the explorer.exe that runs in this shell's own Windows session, as a SID, or $null when it can't be told
# (none, several accounts, or the process list names no user: an unelevated shell can't read it). Used when Windows reports no
# console user, as in a Remote Desktop session, to tell the account at this desktop from another admin who elevated here.
function Get-SessionUserSid {
    try {
        $sess = (Get-Process -Id $PID).SessionId
        $names = @(Get-Process explorer -IncludeUserName -ErrorAction Stop | Where-Object { $_.SessionId -eq $sess } | ForEach-Object { $_.UserName } | Where-Object { $_ } | Sort-Object -Unique)
        if ($names.Count -ne 1) { return $null }
        ([Security.Principal.NTAccount]$names[0]).Translate([Security.Principal.SecurityIdentifier]).Value
    } catch { $null }
}

# Why the owner can't be decided, or $null. The owner must be a local or domain account (S-1-5-21-...) or an Entra ID account
# (S-1-12-1-...) and the very account this elevated shell runs as. With no console user the shell's own account is taken
# when the explorer.exe of this session runs as it ($sessionSid); if that can't be told, or names someone else, it refuses.
function Get-OwnerRefusal([string]$user, [string]$sid, [string]$me, [string]$sessionSid) {
    $acct = '^S-1-(5-21|12-1)-\d+-\d+-\d+-\d+$'
    if ($user) {
        if ($sid -notmatch $acct) { return "the console user $user has SID '$sid', not an account SID (S-1-5-21-... or S-1-12-1-...)" }
        if ($sid -ne $me) { return "the console user $user ($sid) is not the account this shell runs as ($me)" }
        return
    }
    if ($me -notmatch $acct) { return "nobody is signed in at the console and this shell's account has SID '$me', not an account SID (S-1-5-21-... or S-1-12-1-...)" }
    if (-not $sessionSid) { return "no console user is reported (a Remote Desktop session), and the account at this desktop could not be read to compare it with this shell's account ($me) (an unelevated shell can't read it)" }
    if ($sessionSid -ne $me) { return "no console user is reported (a Remote Desktop session), and this session's desktop runs as $sessionSid, not as the account this shell runs as ($me)" }
}

# The signed-in user, not whoever elevated: the socket folder's ACL is for the person at the desktop. At the console that
# is the console user; in a Remote Desktop session (no console user) it is this shell's account, when the session's desktop runs as it.
function Get-OwnerSid {
    $user = (Get-CimInstance Win32_ComputerSystem).UserName
    $me = [Security.Principal.WindowsIdentity]::GetCurrent().User.Value
    $sid = if ($user) { try { ([Security.Principal.NTAccount]$user).Translate([Security.Principal.SecurityIdentifier]).Value } catch { $null } } else { $me }
    $why = Get-OwnerRefusal $user $sid $me $(if ($user) { $null } else { Get-SessionUserSid })
    [pscustomobject]@{ User = $(if ($user) { $user } else { '(no console user; this shell''s own account)' }); Sid = $sid; Me = $me; Refuse = $why }
}

function Assert-Owner($o, [string]$cmd) {
    if ($o.Refuse) {
        throw "Refusing: $($o.Refuse). Run elevated as the owner, not another admin: sign in to Windows as the owner, open PowerShell 7 with ""Run as administrator"" and run:  $cmd"
    }
}

# icacls steps per folder. The owner's two entries go in separate calls: two /grant:r entries for one SID in a single
# call could replace each other.
function Get-FolderPlan([string]$owner) {
    $full = @('*S-1-5-18:(OI)(CI)F', '*S-1-5-32-544:(OI)(CI)F')
    $data = [Collections.Generic.List[object]]::new()
    $data.Add(@('/setowner', '*S-1-5-32-544'))
    $data.Add(@('/inheritance:r', '/grant:r') + $full)
    $sock = [Collections.Generic.List[object]]::new()
    $sock.Add(@('/setowner', '*S-1-5-32-544'))
    $sock.Add(@('/inheritance:r', '/grant:r') + $full + "*${owner}:(RX)")
    $sock.Add(@('/grant', "*${owner}:(OI)(IO)(R,W)"))
    [pscustomobject]@{ Path = $daybookData; Sids = @('S-1-5-18', 'S-1-5-32-544'); Steps = $data; Note = 'SYSTEM and Administrators full, nobody else' }
    [pscustomobject]@{ Path = $daybookSock; Sids = @('S-1-5-18', 'S-1-5-32-544', $owner); Steps = $sock
        Note = "SYSTEM and Administrators full; owner $owner may open the folder (RX) and read/write files in it (R,W), not delete or create them" }
}

# Opens the folder itself (never a link's target) with list access, sharing read/write but not delete. While the handle is
# open nobody can rename or replace the folder or any folder above it (checked on NTFS), so the checks and the
# icacls calls made under it all act on the same folder: C:\ProgramData\usualsuspects gives Authenticated Users Modify, so without
# the pin a user could swap a daybook folder for a junction between a check and icacls.
function Open-PinnedFolder([string]$p, [string]$rerun) {
    if (-not ('Daybook.Native' -as [type])) {
        Add-Type -Namespace Daybook -Name Native -MemberDefinition @'
[DllImport("kernel32.dll", SetLastError = true, CharSet = CharSet.Unicode)]
public static extern Microsoft.Win32.SafeHandles.SafeFileHandle CreateFileW(string name, uint access, uint share, IntPtr sa, uint disposition, uint flags, IntPtr template);
[DllImport("kernel32.dll", SetLastError = true, CharSet = CharSet.Unicode)]
public static extern uint GetFinalPathNameByHandleW(Microsoft.Win32.SafeHandles.SafeFileHandle h, System.Text.StringBuilder buf, uint len, uint flags);
[StructLayout(LayoutKind.Sequential)] public struct FILE_BASIC_INFO { public long CreationTime, LastAccessTime, LastWriteTime, ChangeTime; public uint FileAttributes; }
[DllImport("kernel32.dll", SetLastError = true)]
public static extern bool GetFileInformationByHandleEx(Microsoft.Win32.SafeHandles.SafeFileHandle h, int cls, out FILE_BASIC_INFO info, uint size);
'@
    }
    # FILE_LIST_DIRECTORY | FILE_READ_ATTRIBUTES | READ_CONTROL; FILE_SHARE_READ | FILE_SHARE_WRITE; OPEN_EXISTING;
    # FILE_FLAG_BACKUP_SEMANTICS | FILE_FLAG_OPEN_REPARSE_POINT
    $h = [Daybook.Native]::CreateFileW($p, 0x00020081, 3, [IntPtr]::Zero, 3, 0x02200000, [IntPtr]::Zero)
    if ($h.IsInvalid) {
        throw ("Refusing: $p could not be opened to check it (Win32 error $([Runtime.InteropServices.Marshal]::GetLastWin32Error())): another process may hold it open for delete.`n$rootLinkCheck`n" +
            "Close what uses it, or check it in an ELEVATED PowerShell 7 (Run as administrator):  Get-Item -LiteralPath '$p' -Force | Format-List FullName, LinkType, Target; Get-Acl -LiteralPath '$p' | Format-List" +
            "`nthen rerun:  $rerun")
    }
    $h
}

# Why a pinned folder can't be trusted, or $null. Only a real folder at exactly $p, owned by SYSTEM or Administrators, with a
# protected DACL naming nobody beyond $sids ($null: not checked), is used; no user can rename or fake such a folder, and none
# can have planted anything in it. An existing folder is never repaired.
function Get-FolderProblem($h, [string]$p, [string[]]$sids, [switch]$AllowInherit) {
    $bi = [Daybook.Native+FILE_BASIC_INFO]::new()
    if (-not [Daybook.Native]::GetFileInformationByHandleEx($h, 0, [ref]$bi, [Runtime.InteropServices.Marshal]::SizeOf($bi))) { return 'its attributes could not be read' }
    $dir = [bool]($bi.FileAttributes -band 0x10)
    if ($bi.FileAttributes -band 0x400) { return $(if ($dir) { 'link-dir' } else { 'link-file' }) }
    if (-not $dir) { return 'file' }
    $sb = [Text.StringBuilder]::new(1024)
    [void][Daybook.Native]::GetFinalPathNameByHandleW($h, $sb, 1024, 0)
    if ($sb.ToString() -ne "\\?\$p") { return "above: it resolves to $sb, so a folder above it is a link" }
    $acl = Get-Acl -LiteralPath $p
    $own = $acl.GetOwner([Security.Principal.SecurityIdentifier]).Value
    if ($own -notin 'S-1-5-18', 'S-1-5-32-544') { return "its owner is $own, not SYSTEM or Administrators" }
    if (-not $AllowInherit -and -not $acl.AreAccessRulesProtected) { return 'its access list inherits from C:\ProgramData\usualsuspects (not protected)' }
    if ($sids) {
        $other = @($acl.GetAccessRules($true, $true, [Security.Principal.SecurityIdentifier]) | ForEach-Object { $_.IdentityReference.Value } | Where-Object { $_ -notin $sids } | Sort-Object -Unique)
        if ($other) { return "it grants access to $($other -join ', ')" }
    }
    $null
}

# The printed commands act by path, so each starts by confirming that C:\ProgramData\usualsuspects is not a link. A link is only ever
# removed itself (files and file links with File.Delete, folder links non-recursively), never recursed into.
function Get-FolderRefusal([string]$p, [string]$why, [string]$rerun, [string]$lost = 'any daybook history in it is lost') {
    $elev = 'in an ELEVATED PowerShell 7 (Run as administrator)'
    $fix = switch -Wildcard ($why) {
        'link-dir' { $why = 'it is a folder link (reparse point), not a folder'; "Remove only the link (not what it points to) ${elev}:  [IO.Directory]::Delete('$p', `$false)" }
        'link-file' { $why = 'it is a file link (reparse point), not a folder'; "Remove only the link ${elev}:  [IO.File]::Delete('$p')" }
        'file' { $why = 'it is a file, not a folder'; "Look at it, then remove it ${elev}:  Get-Item -Force '$p' | Format-List *; [IO.File]::Delete('$p')" }
        'above:*' { $why = $why.Substring(7); "Find the link ${elev}:  Get-Item -LiteralPath '$dataRoot' -Force | Format-List FullName, LinkType, Target. Do not delete anything through it" }
        default {
            if ($p -eq $dataRoot) { "Check its owner and access list ${elev} (it holds every Usual Suspects collector's state, so don't delete it):  Get-Acl -LiteralPath '$p' | Format-List Owner, AccessToString" }
            else { "Delete that one folder ($lost) ${elev}:  [IO.Directory]::Delete('$p', `$true)" }
        }
    }
    "Refusing: $p exists but can't be trusted: $why. It is never repaired.`n$rootLinkCheck`n$fix`nthen rerun:  $rerun"
}

# Present at all, links included (GetAttributes reads a link itself, not its target).
function Test-Present([string]$p) {
    try { [void][IO.File]::GetAttributes($p); $true } catch [IO.FileNotFoundException], [IO.DirectoryNotFoundException] { $false }
}

# C:\ProgramData\usualsuspects inherited "Authenticated Users: Modify" from ProgramData, which let any user rename it and put a
# junction in its place, redirecting what the SYSTEM collectors write below it. Locked before any folder under it is made or
# checked: SYSTEM and Administrators full, Users read, nothing inherited. Folders inside with their own protected ACL
# (daybook, constable) keep their explicit entries.
function Set-DataRoot([string]$rerun) {
    if (-not (Test-Present $dataRoot)) {
        $sec = [Security.AccessControl.DirectorySecurity]::new()
        $sec.SetOwner([Security.Principal.SecurityIdentifier]::new('S-1-5-32-544'))
        $sec.SetAccessRuleProtection($true, $false)
        foreach ($r in @(@('S-1-5-18', 'FullControl'), @('S-1-5-32-544', 'FullControl'), @('S-1-5-32-545', 'ReadAndExecute'))) {
            $sec.AddAccessRule([Security.AccessControl.FileSystemAccessRule]::new([Security.Principal.SecurityIdentifier]::new($r[0]), $r[1], 'ContainerInherit, ObjectInherit', 'None', 'Allow'))
        }
        [IO.FileSystemAclExtensions]::Create([IO.DirectoryInfo]::new($dataRoot), $sec)
    }
    $h = Open-PinnedFolder $dataRoot $rerun
    try {
        $why = Get-FolderProblem $h $dataRoot $null -AllowInherit
        if ($why) { throw (Get-FolderRefusal $dataRoot $why $rerun) }
        & $icacls $dataRoot /inheritance:r /grant:r '*S-1-5-18:(OI)(CI)F' '*S-1-5-32-544:(OI)(CI)F' '*S-1-5-32-545:(OI)(CI)RX' | Out-Null
        if ($LASTEXITCODE) { throw "icacls on $dataRoot failed (exit $LASTEXITCODE). Nothing else was changed.`n$rootLinkCheck`nthen rerun:  $rerun" }
        $acl = Get-Acl -LiteralPath $dataRoot
        $got = @($acl.GetAccessRules($true, $true, [Security.Principal.SecurityIdentifier]) | ForEach-Object {
                '{0}|{1}|{2}|{3}|{4}|{5}' -f $_.IdentityReference.Value, $_.FileSystemRights, $_.InheritanceFlags, $_.PropagationFlags, $_.AccessControlType, $_.IsInherited } | Sort-Object)
        $want = @('S-1-5-18|FullControl|ContainerInherit, ObjectInherit|None|Allow|False',
            'S-1-5-32-544|FullControl|ContainerInherit, ObjectInherit|None|Allow|False',
            'S-1-5-32-545|ReadAndExecute, Synchronize|ContainerInherit, ObjectInherit|None|Allow|False')
        $ok = $acl.AreAccessRulesProtected -and $acl.GetOwner([Security.Principal.SecurityIdentifier]).Value -in 'S-1-5-18', 'S-1-5-32-544' -and
            -not (Compare-Object $got $want)
        $show = (& $icacls $dataRoot) -join "`n"
    } finally { $h.Dispose() }
    if (-not $ok) {
        throw "ACL check failed on $dataRoot (want: protected; SYSTEM and Administrators full, Users read; nobody else):`n$show`nNothing else was changed.`n$rootLinkCheck`nthen rerun:  $rerun"
    }
    "folder ${dataRoot}: SYSTEM and Administrators full, Users read, nothing inherited (Authenticated Users can no longer create, rename or delete here)"
    $show
}

function Set-DaybookFolder($f, [string]$rerun) {
    if (-not (Test-Present $f.Path)) {
        # Created locked in one call: a folder made by New-Item under ProgramData lets Users create entries in it until
        # icacls runs, long enough to plant one. If it appeared meanwhile, Create leaves it and the checks below decide.
        $sec = [Security.AccessControl.DirectorySecurity]::new()
        $sec.SetOwner([Security.Principal.SecurityIdentifier]::new('S-1-5-32-544'))
        $sec.SetAccessRuleProtection($true, $false)
        foreach ($s in 'S-1-5-18', 'S-1-5-32-544') {
            $sec.AddAccessRule([Security.AccessControl.FileSystemAccessRule]::new([Security.Principal.SecurityIdentifier]::new($s), 'FullControl', 'ContainerInherit, ObjectInherit', 'None', 'Allow'))
        }
        [IO.FileSystemAclExtensions]::Create([IO.DirectoryInfo]::new($f.Path), $sec)
    }
    $h = Open-PinnedFolder $f.Path $rerun
    try {
        $why = Get-FolderProblem $h $f.Path $f.Sids
        if ($why) { throw (Get-FolderRefusal $f.Path $why $rerun) }
        foreach ($a in $f.Steps) {
            & $icacls $f.Path @a | Out-Null
            if ($LASTEXITCODE) { throw "icacls $($a -join ' ') on $($f.Path) failed (exit $LASTEXITCODE). Nothing was registered; rerun in an ELEVATED PowerShell 7 (Run as administrator):  $rerun" }
        }
        $acl = Get-Acl -LiteralPath $f.Path
        $rules = @($acl.GetAccessRules($true, $true, [Security.Principal.SecurityIdentifier]))
        $got = @($rules | ForEach-Object { $_.IdentityReference.Value } | Sort-Object -Unique)
        $ok = $acl.AreAccessRulesProtected -and $acl.GetOwner([Security.Principal.SecurityIdentifier]).Value -eq 'S-1-5-32-544' -and
            -not ($rules | Where-Object { $_.IsInherited -or $_.AccessControlType -ne 'Allow' }) -and
            -not (Compare-Object $got @($f.Sids | Sort-Object -Unique))
        $show = (& $icacls $f.Path) -join "`n"
    } finally { $h.Dispose() }
    if (-not $ok) {
        throw "ACL check failed on $($f.Path) (want: $($f.Note)):`n$show`nNothing was registered. Rerun in an ELEVATED PowerShell 7 (Run as administrator):  $rerun"
    }
    "folder $($f.Path): $($f.Note)"
    $show
}

# Deletes one folder after the same pin and check, and only that folder: a link is never followed, and the check refuses
# anything that is not a real folder owned by SYSTEM or Administrators.
function Remove-CheckedFolder([string]$p, [string]$rerun, [switch]$AllowInherit, [string]$lost = 'any daybook history in it is lost') {
    if (-not (Test-Present $p)) { "  $p already absent"; return }
    $h = Open-PinnedFolder $p $rerun
    try { $why = Get-FolderProblem $h $p $null -AllowInherit:$AllowInherit } finally { $h.Dispose() }
    if ($why) { throw (Get-FolderRefusal $p $why $rerun $lost) }
    # Trusted means no user can rename or replace it, so it is still the same folder after the pin is released.
    [IO.Directory]::Delete($p, $true)
    "removed $p"
}
