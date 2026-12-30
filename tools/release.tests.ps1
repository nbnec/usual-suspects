<#
Asserts for the denylist, file-copy and version parts of release.ps1. Run in PowerShell 7: pwsh -NoProfile -File tools\release.tests.ps1
Prints "all passed" and exits 0, or lists the failed asserts and exits 1. Builds throwaway files only under %TEMP%.
#>
$ErrorActionPreference = 'Stop'
. (Join-Path $PSScriptRoot 'release.ps1')

$script:failed = @()
function Assert([bool]$Cond, [string]$What) { if (-not $Cond) { $script:failed += $What; "FAIL: $What" } }
function Remove-Tree([string]$P) {
    foreach ($f in Get-ChildItem -LiteralPath $P -Recurse -File -Force) { $f.IsReadOnly = $false }  # git objects are read-only
    [IO.Directory]::Delete($P, $true)
}
function Invoke-Git([string[]]$A) { $o = git -C $script:r @A; if ($LASTEXITCODE -ne 0) { throw "git $A failed" }; $o }
function Commit([string]$Msg, [string]$Email = 'me@example.com', [string]$CommitterEmail = $Email, [string]$Name = 'Tester') {
    $env:GIT_AUTHOR_NAME = $env:GIT_COMMITTER_NAME = $Name; $env:GIT_AUTHOR_EMAIL = $Email; $env:GIT_COMMITTER_EMAIL = $CommitterEmail
    Invoke-Git @('add', '--', '.'); Invoke-Git @('commit', '-q', '-m', $Msg)
}
function Rules([string[]]$Lines) { $p = Join-Path $tmp 'rules.txt'; [IO.File]::WriteAllLines($p, $Lines); @(Read-Denylist $p) }

$tmp = Join-Path ([IO.Path]::GetTempPath()) ("usualsuspects-release-tests-" + [guid]::NewGuid().ToString('N'))
New-Item -ItemType Directory $tmp | Out-Null
try {
    # --- Read-Denylist
    $r1 = Rules @('# comment', 'gamma | public-only', 'alpha | exe-strip=Malphaanes', 'Beta-Purpose | file=LICENSE',
        'multi | file=a.txt,b/c.txt', 'both | file=a.txt | exe-strip=x | public-only')
    Assert ($r1.Count -eq 5) 'comment line is skipped'
    Assert ($r1[0].PublicOnly -eq $true -and $r1[0].Files.Count -eq 0) 'public-only parsed'
    Assert ($r1[1].Strip -eq 'Malphaanes' -and -not $r1[1].PublicOnly) 'exe-strip parsed'
    Assert ($r1[2].Files.Count -eq 1 -and $r1[2].Files[0] -eq 'LICENSE') 'single file parsed'
    Assert ($r1[3].Files.Count -eq 2 -and $r1[3].Files[1] -eq 'b/c.txt') 'several files parsed'
    Assert ($r1[4].Files[0] -eq 'a.txt' -and $r1[4].Strip -eq 'x' -and $r1[4].PublicOnly) 'combined options parsed'
    $threw = $false; try { Rules @('x | bogus') | Out-Null } catch { $threw = $true }
    Assert $threw 'unknown option throws'

    # --- Test-Denylist file exemptions
    $d = Join-Path $tmp 'tree'; New-Item -ItemType Directory (Join-Path $d 'sub') | Out-Null
    foreach ($n in 'a.txt', 'sub/b.txt', 'c.txt') { [IO.File]::WriteAllText((Join-Path $d $n), 'secret') }
    Assert (@(Test-Denylist $d (Rules @('secret'))).Count -eq 3) 'no exemption: 3 hits'
    Assert (@(Test-Denylist $d (Rules @('secret | file=a.txt,sub/b.txt'))).Count -eq 1) 'two exempt files: 1 hit left'
    Assert (@(Test-Denylist $d (Rules @('secret | public-only | file=a.txt,sub/b.txt,c.txt'))).Count -eq 0) 'combined options exempt all'

    # --- allow=: exact text at a boundary, never in a file name, never the e-mail entry in content
    $allow = 'zorp | allow=Zorp Blatt | allow=host.example/zorp/tool | allow-email=1+zorp@mail.example'
    $ra = Rules @($allow)
    Assert ($ra[0].Allow.Count -eq 2 -and $ra[0].AllowEmail.Count -eq 1) 'allow= and allow-email= parsed'
    Assert ((Get-AllowLines $ra) -join '|' -ceq 'allow list: 3 entries|  text: Zorp Blatt|  text: host.example/zorp/tool|  commit e-mail only: 1+zorp@mail.example') "active entries are listed (got: $((Get-AllowLines $ra) -join '|'))"
    Assert ((Get-AllowLines (Rules @('zorp'))) -ceq 'allow list: 0 entries') 'no entries: the list says 0'
    function Hits([string]$Text, [string]$Rel = 'a.txt') { @(Get-FileHits $Rel ([Text.Encoding]::UTF8.GetBytes($Text)) $ra).Count }
    foreach ($ok in 'Zorp Blatt', '(Zorp Blatt), 2026', 'https://host.example/zorp/tool', 'host.example/zorp/tool/releases', 'git clone https://host.example/zorp/tool.git', '<https://host.example/zorp/tool>') {
        Assert ((Hits $ok) -eq 0) "allowed: $ok"
    }
    foreach ($bad in 'zorp blatt', 'ZORP BLATT', 'Zorp Blatter', 'Zorp Blatt-x', 'Zorp Blatt_x', 'Zorp Blatt.example', 'my-Zorp Blatt', 'host.example/zorp/tool-private', 'host.example/zorp/tool.evil',
        'host.example/zorp/tool.gitx', 'host.example/zorp/tool.git.evil', 'evil.host.example/zorp/tool', 'host.example/zorp', 'zorp.example', 'by 1+zorp@mail.example', 'Zorp Blatt of zorp.example', "Zorp Blatt`nzorp") {
        Assert ((Hits $bad) -eq 1) "still a hit: $bad"
    }
    Assert ((Hits 'fine' 'Zorp Blatt') -eq 1) 'an entry as a file name is a hit'
    Assert ((Hits 'Zorp Blatt' 'docs/Zorp Blatt/x.txt') -eq 1) 'an entry inside a path is a hit'
    Assert ((Hits "`0Zorp Blatt`0" 'a.exe') -eq 0) 'an entry between NULs inside an .exe passes'
    Assert ((Hits "xZorp Blatt`0" 'a.exe') -eq 1) 'an entry glued to a letter inside an .exe is a hit'
    $rs = Rules @('zorp | exe-strip=Azorpan | allow=Zorp Blatt')
    function StripHits([string]$Text, [string]$Rel) { @(Get-FileHits $Rel ([Text.Encoding]::UTF8.GetBytes($Text)) $rs).Count }
    Assert ((StripHits "Azorpan`0Zorp Blatt`0" 'a.exe') -eq 0) 'exe-strip and an entry: both pass in an .exe'
    Assert ((StripHits "Azorpan`0Zorp Blatt`0zorp" 'a.exe') -eq 1) 'exe-strip and an entry: another occurrence is a hit'
    Assert ((StripHits 'Azorpan, Zorp Blatt' 'a.txt') -eq 1) 'exe-strip does not apply outside .exe'
    foreach ($l in 'zorp|allow=x', 'zorp |allow=x', 'zorp| allow=x', 'zorp | allow=x|allow=y', 'zorp|public-only', 'zorp|file=a') {
        $threw = $false; try { Rules @($l) | Out-Null } catch { $threw = $true }
        Assert $threw "an option without its spaces throws: $l"
    }
    Assert ((Rules @('zorp|blatt')).Pattern -ceq 'zorp|blatt') 'a "|" that starts no option stays in the pattern'

    # --- the shipped files besides the programs
    $src = Join-Path $tmp 'src'; $out = Join-Path $tmp 'out'
    foreach ($n in @($shippedFiles) + 'daybook/deploy/d.txt', 'docs/one.md', 'docs/sub/two.md') {
        New-Item -ItemType Directory -Force (Split-Path (Join-Path $src $n)) | Out-Null; [IO.File]::WriteAllText((Join-Path $src $n), $n)
    }
    New-Item -ItemType Directory $out | Out-Null
    Copy-ShippedFiles $src $out
    $got = @(Get-RelFiles $out | ForEach-Object Rel)
    foreach ($n in 'README.md', 'usualsuspects.ico', 'deploy/d.txt', 'docs/one.md', 'docs/sub/two.md') { Assert ($got -ccontains $n) "$n is shipped (got: $($got -join ', '))" }
    Remove-Tree (Join-Path $src 'docs'); Remove-Tree $out; New-Item -ItemType Directory $out | Out-Null
    $threw = ''; try { Copy-ShippedFiles $src $out } catch { $threw = "$_" }
    Assert ($threw -eq 'docs is missing from the exported source') "a missing docs folder stops the release (got: $threw)"

    # --- the version and the pages that repeat it
    $root = Split-Path -Parent $PSScriptRoot
    $v = [regex]::Escape($releaseVersion)
    foreach ($p in @(@('README.md', "(?m)^Version $v,"), @('README.md', "This is version $v;"), @('docs/building.md', "main\.version=$v\+<id>"))) {
        Assert ([regex]::IsMatch([IO.File]::ReadAllText((Join-Path $root $p[0])), $p[1])) "$($p[0]) states version $releaseVersion ($($p[1]))"
    }
    foreach ($m in [regex]::Matches([IO.File]::ReadAllText((Join-Path $root 'README.md')), '\]\(((?:docs/)?[A-Za-z_]+(?:-[a-z]+)*(?:\.(?:md|png))?)\)')) {
        Assert (Test-Path -LiteralPath (Join-Path $root $m.Groups[1].Value)) "the README's link $($m.Groups[1].Value) exists"
    }
    foreach ($c in @(@('@echo daybook 1.2.3+abc go1.27.1', $true), @('@echo daybook dev go1.27.1', $false), @('@exit /b 0', $false), @("@echo daybook 1.2.3+abc go1.27.1`r`n@exit /b 1", $false))) {
        $f = Join-Path $tmp 'fake.cmd'; [IO.File]::WriteAllText($f, $c[0] + "`r`n")
        $ok = try { $null = Assert-Version $f '1.2.3+abc'; $true } catch { $false }
        Assert ($ok -eq $c[1]) "version check: $($c[0])"
    }

    # --- Test-Denylist-Push over a throwaway repository
    $r = Join-Path $tmp 'repo'; New-Item -ItemType Directory $r | Out-Null
    git -C $r init -q; if ($LASTEXITCODE) { throw 'git init failed' }
    Invoke-Git @('config', 'core.autocrlf', 'false')
    Set-Content -LiteralPath (Join-Path $r 'a.txt') 'clean' -NoNewline; Commit 'clean'
    $clean = (Invoke-Git @('rev-parse', 'HEAD')).Trim()
    Set-Content -LiteralPath (Join-Path $r 'a.txt') "clean`ntoken-xyz" ; Commit 'add'
    Set-Content -LiteralPath (Join-Path $r 'a.txt') 'clean' -NoNewline; Commit 'remove'
    $head = (Invoke-Git @('rev-parse', 'HEAD')).Trim()
    $push = @("refs/heads/main $head refs/heads/main $clean")

    $h = @(Test-DenylistPush $r $push (Rules @('token-xyz')))
    Assert ($h.Count -eq 1 -and $h[0] -like '*a.txt*token-xyz') "added-then-removed line: 1 hit naming a.txt (got: $($h -join ' / '))"
    Assert (@(Test-DenylistPush $r $push (Rules @('token-xyz | file=a.txt'))).Count -eq 0) 'file= exempts the added line'
    Assert (@(Test-DenylistPush $r $push (Rules @('token-xyz | file=b.txt,a.txt'))).Count -eq 0) 'file= list exempts the added line'
    Assert (@(Test-DenylistPush $r @("refs/heads/main $head refs/heads/main " + ('0' * 40)) (Rules @('token-xyz'))).Count -eq 1) 'all-zero remote scans every commit'
    Assert (@(Test-DenylistPush $r @("(delete) " + ('0' * 40) + " refs/heads/main $clean") (Rules @('token-xyz'))).Count -eq 0) 'branch delete: nothing to scan'
    Assert (@(Test-DenylistPush $r $push (Rules @('clean'))).Count -ge 1) 'the tree at the pushed commit is scanned'

    Set-Content -LiteralPath (Join-Path $r 'b.txt') 'fine' -NoNewline; Commit 'mail' 'me@private.example' 'me@example.com'
    $head2 = (Invoke-Git @('rev-parse', 'HEAD')).Trim()
    $h = @(Test-DenylistPush $r @("refs/heads/main $head2 refs/heads/main $head") (Rules @('private.example')))
    Assert ($h.Count -eq 1) "author e-mail: 1 hit (got: $($h -join ' / '))"
    Set-Content -LiteralPath (Join-Path $r 'b.txt') 'fine2' -NoNewline; Commit 'mentions msg-marker-q'
    $head3 = (Invoke-Git @('rev-parse', 'HEAD')).Trim()
    Assert (@(Test-DenylistPush $r @("refs/heads/main $head3 refs/heads/main $head2") (Rules @('msg-marker-q'))).Count -eq 1) 'commit message: 1 hit'

    # export-ignored files are still pushed: a git archive of the tree would skip them
    [IO.File]::WriteAllText((Join-Path $r '.gitattributes'), "hidden.txt export-ignore`n")
    [IO.File]::WriteAllText((Join-Path $r 'hidden.txt'), 'export-secret-q')
    Invoke-Git @('add', '--', '.'); Commit 'hidden'
    $head4 = (Invoke-Git @('rev-parse', 'HEAD')).Trim()
    $h = @(Test-DenylistPush $r @("refs/heads/main $head4 refs/heads/main $head3") (Rules @('export-secret-q')))
    Assert (@($h | Where-Object { $_ -like 'tree * hidden.txt: export-secret-q' }).Count -eq 1) "export-ignored file in the pushed tree is scanned (got: $($h -join ' / '))"
    Assert (@(Test-DenylistPush $r @("refs/heads/main $head4 refs/heads/main $head3") (Rules @('export-secret-q | file=hidden.txt'))).Count -eq 0) 'export-ignored file: file= exempts tree and added line'

    # a denylisted PATH added and deleted again is still in the pushed history
    [IO.File]::WriteAllText((Join-Path $r 'path-secret-q.txt'), 'fine'); Commit 'p1'
    Invoke-Git @('rm', '-q', '--', 'path-secret-q.txt'); Commit 'p2'
    $head6 = (Invoke-Git @('rev-parse', 'HEAD')).Trim()
    $h = @(Test-DenylistPush $r @("refs/heads/main $head6 refs/heads/main $head4") (Rules @('path-secret-q')))
    Assert (@($h | Where-Object { $_ -like 'path in diff path-secret-q.txt: *' }).Count -eq 1) "added-then-deleted path: 1 hit (got: $($h -join ' / '))"
    Assert (@(Test-DenylistPush $r @("refs/heads/main $head6 refs/heads/main $head4") (Rules @('path-secret-q | file=path-secret-q.txt'))).Count -eq 0) 'added-then-deleted path: file= exempts'

    # committer identity is scanned too
    [IO.File]::WriteAllText((Join-Path $r 'b.txt'), 'fine3'); Commit 'c1' 'me@example.com' 'x@cmt.example'
    $head7 = (Invoke-Git @('rev-parse', 'HEAD')).Trim()
    Assert (@(Test-DenylistPush $r @("refs/heads/main $head7 refs/heads/main $head6") (Rules @('cmt.example'))).Count -eq 1) 'committer e-mail: 1 hit'

    # allow= in a push: content, added lines, names and messages; the e-mail entry only as the whole of an e-mail field
    function PushHits([string]$From) { $to = (Invoke-Git @('rev-parse', 'HEAD')).Trim(); @(Test-DenylistPush $r @("refs/heads/main $to refs/heads/main $From") $ra) }
    $mail = '1+zorp@mail.example'
    [IO.File]::WriteAllText((Join-Path $r 'b.txt'), "see https://host.example/zorp/tool/releases`n"); Commit 'by Zorp Blatt' $mail $mail 'Zorp Blatt'
    $head8 = (Invoke-Git @('rev-parse', 'HEAD')).Trim()
    $h = @(PushHits $head7)
    Assert ($h.Count -eq 0) "allowed text, name, message and e-mail pass (got: $($h -join ' / '))"
    [IO.File]::WriteAllText((Join-Path $r 'b.txt'), "Zorp Blatt, $mail`n"); Commit $mail "x$mail" $mail 'Zorp Blattx'
    $h = @(PushHits $head8 | Sort-Object)
    foreach ($w in 'tree * b.txt: zorp', 'added line in b.txt: zorp', 'commit * author name: zorp', 'commit * author e-mail: zorp', 'commit * committer name: zorp', 'commit * message: zorp') {
        Assert (@($h | Where-Object { $_ -like $w }).Count -eq 1) "near misses in a push: $w (got: $($h -join ' / '))"
    }
    Assert ($h.Count -eq 6) "near misses in a push: 6 hits, none for the committer e-mail (got: $($h -join ' / '))"
    $head9 = (Invoke-Git @('rev-parse', 'HEAD')).Trim()
    [IO.File]::WriteAllText((Join-Path $r 'b.txt'), 'fine'); [IO.File]::WriteAllText((Join-Path $r 'Zorp Blatt'), 'fine'); Commit 'name' '1+ZORP@mail.example'
    $h = @(PushHits $head9)
    Assert (@($h | Where-Object { $_ -ceq 'path in diff Zorp Blatt: zorp' }).Count -eq 1) "an entry as a file name is a hit in a push (got: $($h -join ' / '))"
    Assert (@($h | Where-Object { $_ -like 'commit * e-mail: zorp' }).Count -eq 2) "the e-mail entry in another case is a hit (got: $($h -join ' / '))"

    # zip times are UTC, whatever this machine's zone is
    $z = Join-Path $tmp 'ziptime'; New-Item -ItemType Directory (Join-Path $z 'sub') | Out-Null
    $f = Join-Path $z 'sub\a.txt'; [IO.File]::WriteAllText($f, 'a'); [IO.File]::SetLastWriteTimeUtc($f, [DateTime]::new(2026, 5, 6, 7, 8, 10, [DateTimeKind]::Utc))
    Write-UtcZip $z "$z.zip"
    $a = [IO.Compression.ZipFile]::OpenRead("$z.zip"); $at = $a.Entries[0].LastWriteTime.DateTime.ToString('s'); $a.Dispose()
    Assert ($at -eq '2026-05-06T07:08:10') "a zip entry names the UTC write time (got: $at)"
    Expand-UtcZip "$z.zip" "$z-back"; $at = [IO.File]::GetLastWriteTimeUtc((Join-Path "$z-back" 'sub\a.txt')).ToString('s')
    Assert ($at -eq '2026-05-06T07:08:10') "a file extracted from a UTC zip keeps its write time (got: $at)"

    # a step with retries: each run adds a line to the file and passes from line $n on
    $count = Join-Path $tmp 'runs.txt'; $env:RUNS = $count
    function Retry([int]$n) { [IO.File]::WriteAllText($count, ''); Invoke-NativeRetry 'step' pwsh @('-NoProfile', '-Command', "Add-Content `$env:RUNS x; exit [int](@(Get-Content `$env:RUNS).Count -lt $n)") -Pause 0 }
    foreach ($n in 1, 3) { $o = @(Retry $n); Assert (@(Get-Content $count).Count -eq $n -and $o.Count -eq $n - 1) "a step that passes on run $n stops there (got: $($o -join ' / '))" }
    $e = try { Retry 4 | Out-Null; '' } catch { $_.Exception.Message }
    Assert ($e -eq 'step failed (exit 1)' -and @(Get-Content $count).Count -eq 3) "a step that never passes fails after three runs (got: $e)"
} finally {
    Remove-Item Env:RUNS -ErrorAction SilentlyContinue
    Remove-Item Env:GIT_AUTHOR_NAME, Env:GIT_COMMITTER_NAME, Env:GIT_AUTHOR_EMAIL, Env:GIT_COMMITTER_EMAIL -ErrorAction SilentlyContinue
    if (Test-Path -LiteralPath $tmp) { Remove-Tree $tmp }
}
if ($script:failed.Count) { "$($script:failed.Count) failed"; exit 1 }
'all passed'
