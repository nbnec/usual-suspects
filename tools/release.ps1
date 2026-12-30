<#
Builds the shippable Usual Suspects zip reproducibly. Run from any folder, in PowerShell 7:
    pwsh -NoProfile -File tools\release.ps1 [-Out <dir>] [-Overlay <overlay dir>]
    pwsh -NoProfile -File tools\release.ps1 -CheckPush        (git pre-push hook: reads the hook's stdin)
Writes only under -Out (default dist\usualsuspects-<short sha>, plus <that>.zip) and under temp folders; runs no installer.

Everything is built from `git archive HEAD` (the same source.zip that ships), twice, into two temp folders with separate Go
build caches; the release fails unless every file has the same SHA-256 in both. It then fails on any denylisted text in any
shipped file (exes as bytes, source.zip unpacked) and unless go vet and go test pass in the unpacked source. The denylist is
release-denylist.txt beside this script (the maintainer's, not published); without it the identifier scan is skipped, loudly.

-Overlay builds the maintainer's own variant into dist\usualsuspects-<short sha>-owner: the overlay's window\*.go files whose first line is
`//go:build owner` are added to the unpacked sources and the window is built with -tags=owner. It refuses, before building,
when any overlay file differs from its copy in this working tree. The shipped source.zip stays the public git archive.
-CheckPush scans what a push would publish (the tree of each pushed commit, the added lines of the pushed commits, their
messages and author/committer names and e-mails) against the denylist; it exits 1 on any hit, and also when the denylist is missing.
-Overlay and -CheckPush serve the maintainer's private add-on and pushes; a build from a public checkout needs neither.
Dot-source the file to get the functions only.
#>
param([string]$Out, [string]$Overlay, [switch]$CheckPush)

$ErrorActionPreference = 'Stop'
$releaseVersion = '0.4.0'   # stamped into daybook as <version>+<short sha>; README.md and docs/building.md repeat it

# release-denylist.txt: one case-insensitive pattern per line, '#' comments, then options separated by " | ":
# file=<path>[,<path>...] exempts those exact shipped paths; exe-strip=<text> removes <text> from *.exe bytes before looking for
# the pattern; public-only applies the pattern only when -Overlay is not given; allow=<text> (repeatable) lets that exact text pass
# (Remove-Allowed); allow-email=<address> lets a commit's author or committer e-mail pass when it is exactly that address.
# Returns the rules, or nothing when the file is absent.
function Read-Denylist([string]$Path) {
    if (-not [IO.File]::Exists($Path)) { return }
    foreach ($l in [IO.File]::ReadAllLines($Path)) {
        $l = $l.Trim()
        if (-not $l -or $l.StartsWith('#')) { continue }
        $pat, $opts = $l -split ' \| '
        if (@(@($pat) + $opts) -match '\|\s*(file=|exe-strip=|allow=|allow-email=|public-only)') { throw "bad denylist option: $l" }   # " | " mistyped
        $rule = [pscustomobject]@{ Pattern = $pat; Files = @(); Strip = $null; PublicOnly = $false; Allow = @(); AllowEmail = @() }
        foreach ($opt in $opts) {
            if ($opt -match '^file=(.+)$') { $rule.Files = $Matches[1] -split ',' }
            elseif ($opt -match '^exe-strip=(.+)$') { $rule.Strip = $Matches[1] }
            elseif ($opt -match '^allow=(.+)$') { $rule.Allow += $Matches[1] }
            elseif ($opt -match '^allow-email=(.+)$') { $rule.AllowEmail += $Matches[1] }
            elseif ($opt -eq 'public-only') { $rule.PublicOnly = $true }
            else { throw "bad denylist option: $l" }
        }
        $rule
    }
}

# What the allow list holds, one line per entry: both callers print it, so a new entry never goes unseen.
function Get-AllowLines($Rules) {
    $l = @(foreach ($r in $Rules) { $r.Allow | ForEach-Object { "  text: $_" }; $r.AllowEmail | ForEach-Object { "  commit e-mail only: $_" } })
    @("allow list: $($l.Count) entries") + $l
}

# $Text without the rule's allow= entries. An entry counts only as written (case too) and only at a boundary: no letter, digit, "_", "-"
# or "." right before or after it, except that ".git" may follow. So <repo>/releases and <repo>.git pass; <repo>-private and <repo>.evil do not.
function Remove-Allowed([string]$Text, $Rule) {
    foreach ($a in $Rule.Allow) { $Text = [regex]::Replace($Text, "(?<![\w.-])$([regex]::Escape($a))(?=\.git(?![\w.-])|(?![\w.-]))", "`u{1}") }
    $Text
}

# Does the rule hit this text, once its allowed text is out?
function Test-Rule([string]$Text, $Rule) { (Test-Text $Text $Rule.Pattern) -and (Test-Text (Remove-Allowed $Text $Rule) $Rule.Pattern) }

function Get-RelFiles([string]$Root) {
    $r = (Resolve-Path -LiteralPath $Root).Path.TrimEnd('\')
    Get-ChildItem -LiteralPath $r -Recurse -File -Force | ForEach-Object { [pscustomobject]@{ Rel = $_.FullName.Substring($r.Length + 1).Replace('\', '/'); Path = $_.FullName } }
}

# One file's hits ("rel: pattern" strings): its name and bytes against every rule. allow= never applies to a name.
function Get-FileHits([string]$Rel, [byte[]]$Bytes, $Rules) {
    $text = $Rel + "`n" + [Text.Encoding]::Latin1.GetString($Bytes)
    foreach ($r in $Rules) {
        if ($r.Files -ccontains $Rel) { continue }
        $t = if ($r.Strip -and $Rel.EndsWith('.exe')) { $text -replace "(?i)$([regex]::Escape($r.Strip))", '' } else { $text }
        if ((Test-Rule $t $r) -or ($r.Allow -and (Test-Text $Rel $r.Pattern))) { "${Rel}: $($r.Pattern)" }
    }
}

# Returns one "file: pattern" string per hit (empty array when clean). Scans file names and bytes.
function Test-Denylist([string]$Root, $Rules) {
    foreach ($f in Get-RelFiles $Root) { Get-FileHits $f.Rel ([IO.File]::ReadAllBytes($f.Path)) $Rules }
}

# Every blob of the full tree of $Commit (export-ignored files included, unlike git archive): ls-tree -z, then one cat-file --batch.
function Get-GitTreeHits([string]$Repo, [string]$Commit, $Rules) {
    function Start-Git([string[]]$A) {
        $psi = [Diagnostics.ProcessStartInfo]::new('git'); $psi.RedirectStandardInput = $true; $psi.RedirectStandardOutput = $true
        foreach ($x in @('-C', $Repo) + $A) { $psi.ArgumentList.Add($x) }
        [Diagnostics.Process]::Start($psi)
    }
    $p = Start-Git @('ls-tree', '-r', '-z', $Commit); $p.StandardInput.Close()
    $ms = [IO.MemoryStream]::new(); $p.StandardOutput.BaseStream.CopyTo($ms); $p.WaitForExit()
    if ($p.ExitCode -ne 0) { throw "git ls-tree $Commit failed" }
    $entries = [Text.Encoding]::UTF8.GetString($ms.ToArray()) -split "`0" | Where-Object { $_ }

    $cat = Start-Git @('cat-file', '--batch'); $in = $cat.StandardInput.BaseStream; $out = $cat.StandardOutput.BaseStream
    try {
        foreach ($e in $entries) {
            $meta, $rel = $e -split "`t", 2
            $mode, $type, $obj = $meta -split ' '
            if ($type -ne 'blob') { continue }   # a submodule commit has no content here
            $req = [Text.Encoding]::ASCII.GetBytes("$obj`n"); $in.Write($req, 0, $req.Length); $in.Flush()
            $hdr = [Text.StringBuilder]::new()
            while (($b = $out.ReadByte()) -ne 10) { if ($b -lt 0) { throw 'git cat-file ended early' }; [void]$hdr.Append([char]$b) }
            $size = [int]($hdr.ToString() -split ' ')[2]
            $buf = [byte[]]::new($size); $got = 0
            while ($got -lt $size) { $n = $out.Read($buf, $got, $size - $got); if ($n -le 0) { throw 'git cat-file ended early' }; $got += $n }
            [void]$out.ReadByte()   # the newline after the content
            Get-FileHits $rel $buf $Rules
        }
    } finally { $in.Close(); $cat.WaitForExit() }
}

function Invoke-Native([string]$What, [string]$Exe, [string[]]$Arguments) {
    & $Exe @Arguments
    if ($LASTEXITCODE -ne 0) { throw "$What failed (exit $LASTEXITCODE)" }
}

# Up to $Tries runs, $Pause seconds apart; the first one that passes counts.
function Invoke-NativeRetry([string]$What, [string]$Exe, [string[]]$Arguments, [int]$Tries = 3, [int]$Pause = 20) {
    for ($i = 1; ; $i++) {
        try { Invoke-Native $What $Exe $Arguments; return } catch { if ($i -ge $Tries) { throw }; "try $i of ${Tries}: $($_.Exception.Message)"; Start-Sleep $Pause }
    }
}

function Test-Text([string]$Text, [string]$Pattern) { $Text.IndexOf($Pattern, [StringComparison]::OrdinalIgnoreCase) -ge 0 }

# Scans what a push publishes. $StdinLines are git's pre-push lines "<local ref> <local sha> <remote ref> <remote sha>". Per line:
# every file of the pushed tree (file= exemptions), the added lines of the pushed commits (exempt by the diff's +++ b/ file), and
# those commits' messages, author names and author e-mails. Returns "<where>: <pattern>" strings (empty array when clean).
function Test-DenylistPush([string]$Repo, [string[]]$StdinLines, $Rules) {
    $hits = [Collections.Generic.List[string]]::new()
    foreach ($line in $StdinLines) {
        if (-not $line.Trim()) { continue }
        $f = -split $line
        if ($f.Count -ne 4) { throw "bad pre-push line: $line" }
        $local, $remote = $f[1], $f[3]
        if ($local -match '^0+$') { continue }   # branch delete: nothing is published
        $short = $local.Substring(0, 7)
        $range = if ($remote -match '^0+$') { $local } else { "$remote..$local" }

        foreach ($h in Get-GitTreeHits $Repo $local $Rules) { $hits.Add("tree $short $h") }

        $log = @(git -c core.quotepath=false -C $Repo log -p --no-color --format= $range)
        if ($LASTEXITCODE -ne 0) { throw "git log -p $range failed" }
        $file = $null; $header = $false
        $any = [regex]::new(($Rules | ForEach-Object { [regex]::Escape($_.Pattern) }) -join '|', 'IgnoreCase')   # skips lines no rule can match
        foreach ($l in $log) {
            if ($l.StartsWith('diff --git ')) { $header = $true; $file = $null; continue }
            if ($header) {
                $path = $null
                if ($l.StartsWith('+++ ')) { $file = $path = ($l.Substring(4) -replace '^b/', '').TrimEnd("`t") }
                elseif ($l.StartsWith('--- ')) { $path = ($l.Substring(4) -replace '^a/', '').TrimEnd("`t") }
                elseif ($l -match '^(?:rename|copy) (?:from|to) (.+)$') { $path = $Matches[1] }
                elseif ($l.StartsWith('@@')) { $header = $false }
                if ($path -and $path -ne '/dev/null') {   # a denylisted PATH is a hit even when the file is deleted again later
                    foreach ($r in $Rules) {
                        if (-not ($r.Files -ccontains $path) -and (Test-Text $path $r.Pattern)) { $hits.Add("path in diff ${path}: $($r.Pattern)") }
                    }
                }
                continue
            }
            if (-not $l.StartsWith('+') -or -not $any.IsMatch($l)) { continue }
            foreach ($r in $Rules) {
                if ($r.Files -ccontains $file) { continue }
                if (Test-Rule $l $r) { $hits.Add("added line in ${file}: $($r.Pattern)") }
            }
        }

        $meta = (git -C $Repo log '--format=%h%x1f%an%x1f%ae%x1f%cn%x1f%ce%x1f%B%x1e' $range) -join "`n"
        if ($LASTEXITCODE -ne 0) { throw "git log $range failed" }
        foreach ($c in $meta -split [char]0x1e) {
            if (-not $c.Trim()) { continue }
            $sha, $name, $mail, $cname, $cmail, $msg = $c.Trim() -split [char]0x1f, 6
            foreach ($r in $Rules) {
                foreach ($pair in @(@('author name', $name), @('author e-mail', $mail), @('committer name', $cname), @('committer e-mail', $cmail), @('message', $msg))) {
                    if ($pair[0] -like '* e-mail' -and $r.AllowEmail -ccontains $pair[1]) { continue }
                    if (Test-Rule $pair[1] $r) { $hits.Add("commit $sha $($pair[0]): $($r.Pattern)") }
                }
            }
        }
    }
    @($hits | Select-Object -Unique)
}

# The shipped files that are not built: from the unpacked source $Src to the release folder $Out.
$shippedFiles = 'window/usualsuspects.ico', 'install.ps1', 'uninstall.ps1', 'usualsuspects-common.ps1', 'README.md', 'LICENSE', 'CONTRIBUTING.md', 'THIRD_PARTY.md'
function Copy-ShippedFiles([string]$Src, [string]$Out) {
    foreach ($f in $shippedFiles + 'daybook/deploy', 'docs') {
        if (-not (Test-Path -LiteralPath (Join-Path $Src $f))) { throw "$f is missing from the exported source" }
    }
    foreach ($f in $shippedFiles) { Copy-Item -LiteralPath (Join-Path $Src $f) -Destination $Out }
    # both folders minus the export-ignored files: the archive already left those out.
    Copy-Item -LiteralPath (Join-Path $Src 'daybook/deploy') -Destination (Join-Path $Out 'deploy') -Recurse
    Copy-Item -LiteralPath (Join-Path $Src 'docs') -Destination (Join-Path $Out 'docs') -Recurse
}

# One full build into $Dir: <Dir>\src (unpacked git archive), <Dir>\out (the shipped files).
function Build-Release([string]$Repo, [string]$Dir, [string]$Sha, [string]$Overlay) {
    $src = Join-Path $Dir 'src'; $out = Join-Path $Dir 'out'
    New-Item -ItemType Directory -Force $src, $out | Out-Null
    $zip = Join-Path $out 'source.zip'
    # autocrlf off: git archive would otherwise write CRLF files on a machine with core.autocrlf=true and change every hash and test.
    $tz = $env:TZ; $env:TZ = 'UTC0'   # zip entries carry no time zone: UTC, not this machine's
    try { Invoke-Native 'git archive' git @('-c', 'core.autocrlf=false', '-C', $Repo, 'archive', '--format=zip', 'HEAD', '-o', $zip) }
    finally { $env:TZ = $tz }
    Expand-UtcZip $zip $src
    if ($Overlay) {   # owner-tagged window sources go into the unpacked tree only; the source.zip above stays public
        foreach ($g in Get-ChildItem -LiteralPath (Join-Path $Overlay 'window') -Filter '*.go' -File -ErrorAction SilentlyContinue) {
            if ((Get-Content -LiteralPath $g.FullName -TotalCount 1) -eq '//go:build owner') { Copy-Item -LiteralPath $g.FullName -Destination (Join-Path $src 'window') }
        }
    }

    $ld = "-s -w -buildid= -X main.version=$releaseVersion+$Sha"
    $tags = if ($Overlay) { @('-tags=owner') } else { @() }
    $builds = @(
        @{ Mod = 'window'; Exe = 'usualsuspects.exe'; Os = 'windows'; Ld = "$ld -H windowsgui"; Tags = $tags },
        @{ Mod = 'daybook'; Exe = 'daybook.exe'; Os = 'windows'; Ld = $ld; Pkg = '.' },
        @{ Mod = 'constable'; Exe = 'constable.exe'; Os = 'windows'; Ld = $ld },
        @{ Mod = 'daybook'; Exe = 'whodunit.exe'; Os = 'windows'; Ld = $ld; Pkg = './cmd/whodunit' },
        @{ Mod = 'daybook'; Exe = 'daybook'; Os = 'linux'; Ld = $ld; Pkg = '.' })
    foreach ($b in $builds) {
        $env:GOOS = $b.Os; $env:GOARCH = 'amd64'; $env:GOCACHE = Join-Path $Dir 'gocache' # own cache: compile output is compared too
        try {
            $pkg = if ($b.Pkg) { $b.Pkg } else { '.' }
            Invoke-Native "go build $($b.Exe)" go (@('-C', (Join-Path $src $b.Mod), 'build', '-trimpath', '-buildvcs=false') + @($b.Tags | Where-Object { $_ }) + @("-ldflags=$($b.Ld)", '-o', (Join-Path $out $b.Exe), $pkg))
        } finally { Remove-Item Env:GOOS, Env:GOARCH, Env:GOCACHE }
    }

    Copy-ShippedFiles $src $out

    $lines = Get-RelFiles $out | Sort-Object { $_.Rel } | ForEach-Object { '{0}  {1}' -f (Get-FileHash -LiteralPath $_.Path -Algorithm SHA256).Hash.ToLowerInvariant(), $_.Rel }
    [IO.File]::WriteAllText((Join-Path $out 'SHA256SUMS'), (($lines -join "`n") + "`n"), [Text.UTF8Encoding]::new($false))
}

# Extracts a zip whose entries are in UTC: .NET reads an entry's time as local, so each file gets the right write time back.
function Expand-UtcZip([string]$Zip, [string]$Dir) {
    Expand-Archive -LiteralPath $Zip -DestinationPath $Dir
    foreach ($f in Get-ChildItem -LiteralPath $Dir -Recurse -File -Force) { $f.LastWriteTimeUtc = [DateTime]::SpecifyKind($f.LastWriteTime, 'Utc') }
}

# Zips $Dir's files with their write times in UTC: .NET stores local time, and a zip entry names no zone. It changes the files'
# write times in $Dir, so give it a copy nobody keeps.
function Write-UtcZip([string]$Dir, [string]$Zip) {
    foreach ($f in Get-ChildItem -LiteralPath $Dir -Recurse -File -Force) { $f.LastWriteTime = [DateTime]::SpecifyKind($f.LastWriteTimeUtc, 'Local') }
    Add-Type -AssemblyName System.IO.Compression.FileSystem
    [IO.Compression.ZipFile]::CreateFromDirectory($Dir, $Zip, [IO.Compression.CompressionLevel]::Optimal, $false)
}

# The built program must run and name the version: go build says nothing when -X names a variable that is not there.
function Assert-Version([string]$Exe, [string]$Want) {
    $says = @(& $Exe --version) -join "`n"   # joined: no output at all is '' here, and -notlike on an empty list would be false
    if ($LASTEXITCODE -or $says -notlike "daybook $Want go*") { throw "daybook --version prints '$says' (exit $LASTEXITCODE), not version $Want" }
    "version: $says"
}

if ($MyInvocation.InvocationName -eq '.') { return }

$repo = (git -C (Split-Path -Parent $PSScriptRoot) rev-parse --show-toplevel).Replace('/', '\')
if ($LASTEXITCODE -ne 0) { throw 'git rev-parse --show-toplevel failed' }
$denylist = Join-Path $PSScriptRoot 'release-denylist.txt'

if ($CheckPush) {
    $rules = @(Read-Denylist $denylist)
    if (-not $rules.Count) {   # fail closed: a push scan with nothing to check must not pass silently
        [Console]::Error.WriteLine("push blocked: the denylist is missing or empty ($denylist); run sync-overlay.ps1 -Tree $repo from the owner's private folder")
        exit 1
    }
    Get-AllowLines $rules
    $hits = @(Test-DenylistPush $repo @($input) $rules)
    if ($hits.Count) { $hits | ForEach-Object { [Console]::Error.WriteLine($_) }; exit 1 }
    'denylist clean for this push'
    exit 0
}

if ($Overlay) {
    $Overlay = (Resolve-Path -LiteralPath $Overlay).Path.TrimEnd('\')
    foreach ($f in Get-RelFiles $Overlay) {
        $mine = Join-Path $repo $f.Rel
        if (-not (Test-Path -LiteralPath $mine -PathType Leaf) -or (Get-FileHash -LiteralPath $mine).Hash -ne (Get-FileHash -LiteralPath $f.Path).Hash) {
            $sync = Join-Path (Split-Path $Overlay -Parent) 'sync-overlay.ps1'
            throw ("overlay drift: $($f.Rel) differs from the working tree, or is missing there.`n" +
                "If you edited the tree copy ($mine), copy it into the overlay first ($($f.Path)), then rerun.`n" +
                "To discard the tree edit (or fill a missing file) from the overlay instead, run in PowerShell 7 (no admin):`n" +
                "  pwsh -NoProfile -File `"$sync`" -Tree `"$repo`" -Force")
        }
    }
}

$dirty = @(git -C $repo status --porcelain --untracked-files=no)
if ($LASTEXITCODE -ne 0) { throw 'git status failed' }
if ($dirty.Count) { throw "tracked files have uncommitted changes; commit or revert first:`n$($dirty -join "`n")" }
$sha = (git -C $repo rev-parse --short HEAD).Trim()
if ($LASTEXITCODE -ne 0 -or -not $sha) { throw 'git rev-parse --short HEAD failed' }
$custom = [bool]$Out
if (-not $Out) { $Out = Join-Path $repo ("dist\usualsuspects-$sha" + $(if ($Overlay) { '-owner' })) }
$Out = [IO.Path]::GetFullPath($Out)
if (Test-Path -LiteralPath $Out) {
    if ($custom -and (Get-ChildItem -LiteralPath $Out -Force | Select-Object -First 1)) { throw "$Out exists and is not empty" }
    [IO.Directory]::Delete($Out, $true)
}
$zipPath = "$Out.zip"
if (-not (Select-String -LiteralPath (Join-Path $repo '.gitignore') -Pattern '^dist/$' -Quiet)) { Write-Warning '.gitignore has no dist/ line' }

$env:GOTOOLCHAIN = 'local'; $env:GOPROXY = 'off'; $env:GOFLAGS = '-mod=readonly'; $env:CGO_ENABLED = '0'
$tmp = Join-Path ([IO.Path]::GetTempPath()) ("usualsuspects-release-" + [guid]::NewGuid().ToString('N'))
try {
    $a = Join-Path $tmp 'a'; $b = Join-Path $tmp 'b'
    "building twice (a, b) from HEAD $sha$(if ($Overlay) { ' with the owner overlay' }) ..."
    Build-Release $repo $a $sha $Overlay
    Build-Release $repo $b $sha $Overlay

    $ha = @{}; Get-RelFiles (Join-Path $a 'out') | ForEach-Object { $ha[$_.Rel] = (Get-FileHash -LiteralPath $_.Path -Algorithm SHA256).Hash }
    $hb = @{}; Get-RelFiles (Join-Path $b 'out') | ForEach-Object { $hb[$_.Rel] = (Get-FileHash -LiteralPath $_.Path -Algorithm SHA256).Hash }
    $diff = @($ha.Keys + $hb.Keys | Sort-Object -Unique | Where-Object { $ha[$_] -ne $hb[$_] })
    if ($diff.Count) { throw "the two builds differ (not reproducible): $($diff -join ', ')" }
    "reproducible: $($ha.Count) files identical in both builds"
    Assert-Version (Join-Path $a 'out\daybook.exe') "$releaseVersion+$sha"

    $rules = @(Read-Denylist $denylist | Where-Object { -not ($Overlay -and $_.PublicOnly) })
    if (-not $rules.Count) { 'identifier scan skipped: tools/release-denylist.txt not present' }
    else {
        $hits = @(Test-Denylist (Join-Path $a 'out') $rules) + @(Test-Denylist (Join-Path $a 'src') $rules)
        if ($hits.Count) { throw "denylist hit in the release:`n$($hits -join "`n")" }
        Get-AllowLines $rules
        "denylist clean ($($rules.Count) patterns; shipped files and unpacked source.zip)"
    }

    # daybook's two CPU-timing tests run first, from a compiled binary, so the machine has to stay quiet for about 3 minutes
    # rather than the 12 to the end of the suites. Beside its siblings the startup test measures 0.54 to 0.65 CPU-s, alone 0.4; its
    # limit is 0.5. The spinning-threads test needs 8 idle cores for its 8 CPU-s ± 10 %. Other work on the machine (a game, a call,
    # Defender scanning a fresh build) adds and nothing takes away: so they run alone, up to three times.
    $startup = '^(TestStartupCPUSeconds|TestSelfUsageCountsSpinningThreads)$'
    $dayTest = Join-Path $tmp 'daybook.test.exe'
    Invoke-Native 'go test -c (daybook)' go @('-C', (Join-Path $a 'src\daybook'), 'test', '-c', '-o', $dayTest, '.')
    # Defender scans the files the builds just wrote for up to a minute; the startup test failed 3 of 3 right after them.
    'waiting 60 s for the virus scan of the fresh builds ...'
    Start-Sleep 60
    Push-Location (Join-Path $a 'src\daybook')
    try { Invoke-NativeRetry 'daybook timing tests' $dayTest @('-test.count=1', '-test.v', '-test.run', $startup) }
    finally { Pop-Location }

    foreach ($m in 'window', 'ui', 'daybook', 'constable') {
        $d = Join-Path $a "src\$m"
        "go vet + go test in exported $m ..."
        # constable's ETW callback receives a raw event-record address as uintptr (main.go onEvent), which only the unsafeptr check flags.
        $vetFlags = if ($m -eq 'constable') { @('-unsafeptr=false') } else { @() }
        $tagFlags = if ($Overlay -and $m -eq 'window') { @('-tags=owner') } else { @() }   # check the owner files in the build that ships them
        Invoke-Native "go vet ($m)" go (@('-C', $d, 'vet') + $tagFlags + $vetFlags + './...')
        # One suite at a time; the timing tests already ran above.
        $orderFlags = if ($m -eq 'daybook') { @('-p', '1', '-skip', $startup) } else { @() }
        Invoke-Native "go test ($m)" go (@('-C', $d, 'test') + $tagFlags + $orderFlags + './...')
    }

    New-Item -ItemType Directory -Force (Split-Path -Parent $Out) | Out-Null
    Copy-Item -LiteralPath (Join-Path $a 'out') -Destination $Out -Recurse
    if (Test-Path -LiteralPath $zipPath) { Remove-Item -LiteralPath $zipPath }
    Write-UtcZip (Join-Path $a 'out') $zipPath
} finally {
    if (Test-Path -LiteralPath $tmp) { [IO.Directory]::Delete($tmp, $true) }
}

''
"folder: $Out"
"zip:    $zipPath ($([math]::Round((Get-Item -LiteralPath $zipPath).Length / 1MB, 2)) MB)"
Get-Content -LiteralPath (Join-Path $Out 'SHA256SUMS')
"SHA256SUMS itself: $((Get-FileHash -LiteralPath (Join-Path $Out 'SHA256SUMS') -Algorithm SHA256).Hash.ToLowerInvariant())"
