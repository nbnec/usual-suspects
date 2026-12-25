//go:build windows

package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

// aclEntry is one child's access list as the test script reports it from Get-Acl.
type aclEntry struct {
	Path      string
	Owner     string
	Count     int      // all access rules
	Explicit  int      // rules not inherited
	Protected bool     // AreAccessRulesProtected
	Me        int      // rules naming the current user
	Sids      []string // every SID in a rule
	Full      bool     // SYSTEM and Administrators both have an inherited FullControl rule
	Read      string   // files: "ok" or the open error; folders: ""
}

// aclFixture builds the tree a VM test had, plus the damaged children /reset must repair: the folder protected with
// SYSTEM F, Administrators F and the current user's (OI)(CI)F; files with inherited entries only; a file with an explicit user
// entry; a protected file; a protected subfolder; a hidden file; with $withEmpty, a file with an empty access list. $standIn, when set, is an
// extra inheritable read entry on the folder (see TestResetOwnerAceRealTree).
const aclFixture = `
$me = [Security.Principal.WindowsIdentity]::GetCurrent().User.Value
function Ic { & $icacls @args | Out-Null; if ($LASTEXITCODE) { throw "fixture: icacls $($args -join ' ') failed ($LASTEXITCODE)" } }
New-Item -ItemType Directory "$root\sub", "$root\psub" | Out-Null
foreach ($f in @('a.txt', 'b.txt', 'p.txt', '.h.tmp', 'sub\c.txt', 'psub\d.txt') + @(if ($withEmpty) { 'e.txt' })) { Set-Content -LiteralPath "$root\$f" 'x' }
(Get-Item -LiteralPath "$root\.h.tmp" -Force).Attributes = 'Hidden'
$g = @('*S-1-5-18:(OI)(CI)F', '*S-1-5-32-544:(OI)(CI)F', "*${me}:(OI)(CI)F")
if ($standIn) { $g += "*${standIn}:(OI)(CI)RX" }
Ic $root /inheritance:r /grant:r @g
Ic "$root\b.txt" /grant "*${me}:(M)"
Ic "$root\p.txt" /inheritance:r /grant:r "*${me}:(F)"
if ($withEmpty) { Ic "$root\e.txt" /inheritance:r }
Ic "$root\psub" /inheritance:r /grant:r '*S-1-5-18:(OI)(CI)F' '*S-1-5-32-544:(OI)(CI)F' "*${me}:(OI)(CI)F"
`

// aclReport prints every child's access list (hidden ones included) as JSON.
const aclReport = `
$sid = [Security.Principal.SecurityIdentifier]
$list = foreach ($e in Get-ChildItem -LiteralPath $root -Recurse -Force) {
    $a = Get-Acl -LiteralPath $e.FullName
    $r = @($a.GetAccessRules($true, $true, $sid))
    $read = ''
    if ($e -is [IO.FileInfo]) { $read = try { [IO.File]::OpenRead($e.FullName).Dispose(); 'ok' } catch { $_.Exception.InnerException.Message + $_.Exception.Message } }
    $full = @($r | Where-Object { $_.IsInherited -and $_.FileSystemRights -eq 'FullControl' -and $_.AccessControlType -eq 'Allow' } | ForEach-Object { $_.IdentityReference.Value })
    [pscustomobject]@{
        Path = $e.FullName.Substring($root.Length + 1); Owner = $a.GetOwner($sid).Value; Count = $r.Count
        Explicit = @($r | Where-Object { -not $_.IsInherited }).Count; Protected = $a.AreAccessRulesProtected
        Me = @($r | Where-Object { $_.IdentityReference.Value -eq $me }).Count
        Sids = @($r | ForEach-Object { $_.IdentityReference.Value } | Sort-Object -Unique)
        Full = ('S-1-5-18' -in $full) -and ('S-1-5-32-544' -in $full); Read = $read
    }
}
'JSON:' + (ConvertTo-Json -InputObject @($list) -Depth 3 -Compress)
`

// unlockTree lets t.TempDir's cleanup delete a tree the test locked: the test process owns it (or is elevated), so it may
// rewrite its access list back to the inherited one.
func unlockTree(t *testing.T, dir string) {
	t.Cleanup(func() {
		_ = exec.Command(filepath.Join(os.Getenv("SystemRoot"), "System32", "icacls.exe"), dir, "/reset", "/T", "/L", "/C", "/Q").Run()
	})
}

func parseACLReport(t *testing.T, out string, want int) []aclEntry {
	t.Helper()
	i := strings.LastIndex(out, "JSON:")
	if i < 0 {
		t.Fatalf("no report in:\n%s", out)
	}
	var es []aclEntry
	if err := json.Unmarshal([]byte(strings.TrimSpace(out[i+5:])), &es); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if len(es) != want {
		t.Fatalf("want %d children, got %d:\n%s", want, len(es), out)
	}
	return es
}

// The access-list reset of the history folder, on a real tree. A VM test found that the old children
// step (/inheritance:r and (OI)(CI) grants with /T) left every file with an empty access list, so the history became unreadable.
// Every child must end up inheriting the folder's entries, with no entry of its own and none for the owner.
//
// Unelevated (the default for go test) the test process cannot set the owner to Administrators, and once the owner's entry is
// gone it could not list the folder, so this part adds a stand-in: Authenticated Users (S-1-5-11) read, inheritable, on the folder.
// It leaves the folder as Reset-OwnerAce does at the end, runs Reset-ChildAcl, and the read check passes through the stand-in. Elevated, the
// whole Reset-OwnerAce runs on a second tree without the stand-in and every child must carry exactly SYSTEM F and Administrators F.
func TestResetOwnerAceRealTree(t *testing.T) {
	s := mustRead(t, newInstall)
	common := mustRead(t, newCommon)
	pre := "$icacls = \"$env:SystemRoot\\System32\\icacls.exe\"\n" + psFunc(t, common, "Test-Present") + psFunc(t, s, "Get-TreeProblem") +
		psFunc(t, s, "Get-ChildAclProblem") + psFunc(t, s, "Get-HistoryRefusal") + psFunc(t, s, "Reset-ChildAcl") + psFunc(t, s, "Reset-OwnerAce")

	dir := t.TempDir()
	unlockTree(t, dir)
	root := filepath.Join(dir, "daybook")
	out, err := pwshScript(t, pre+"$root = '"+root+"'; $standIn = 'S-1-5-11'; $withEmpty = $true\nNew-Item -ItemType Directory $root | Out-Null\n"+aclFixture+
		"Ic $root /remove:g \"*$me\"   # leaves the folder as Reset-OwnerAce does at the end, without the /setowner an unelevated process can't\n"+
		"foreach ($f in 'a.txt', 'b.txt', 'p.txt', 'e.txt') { \"scan-before $f=\" + (Get-ChildAclProblem (Get-Acl -LiteralPath \"$root\\$f\")) }\n"+
		"Reset-ChildAcl $root 'RERUN'\n"+
		"foreach ($e in Get-ChildItem -LiteralPath $root -Recurse -Force) { \"scan-after $($e.Name)=\" + (Get-ChildAclProblem (Get-Acl -LiteralPath $e.FullName)) }\n"+
		aclReport)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	// The re-scan's check names each broken state the fixture plants, and passes every child after the reset.
	for _, w := range []string{"scan-before a.txt=\r\n", "scan-before b.txt=has entries of its own (not inherited)\r\n",
		"scan-before p.txt=does not inherit its access list\r\n", "scan-before e.txt=has an empty access list\r\n"} {
		if !strings.Contains(out, w) {
			t.Errorf("missing %q in:\n%s", strings.TrimSpace(w), out)
		}
	}
	if n := strings.Count(out, "scan-after "); n != 9 || regexp.MustCompile(`scan-after [^=\r\n]*=[^\r\n]`).MatchString(out) {
		t.Errorf("after the reset every child must pass the re-scan's check:\n%s", out)
	}
	for _, e := range parseACLReport(t, out, 9) {
		if e.Count == 0 || e.Explicit != 0 || e.Protected || e.Me != 0 || !e.Full {
			t.Errorf("%s: want inherited entries only, SYSTEM and Administrators full, none for the owner; got %+v", e.Path, e)
		}
		if bad := slices.DeleteFunc(slices.Clone(e.Sids), func(s string) bool { return s == "S-1-5-18" || s == "S-1-5-32-544" || s == "S-1-5-11" }); len(bad) > 0 {
			t.Errorf("%s: unexpected entries for %v", e.Path, bad)
		}
		if strings.HasSuffix(e.Path, ".txt") || strings.HasSuffix(e.Path, ".tmp") {
			if e.Read != "ok" {
				t.Errorf("%s: cannot be opened for read: %s", e.Path, e.Read)
			}
		}
	}

	t.Run("elevated", func(t *testing.T) { resetOwnerAceElevated(t, pre) })
}

func resetOwnerAceElevated(t *testing.T, pre string) {
	el, _ := pwshScript(t, "([Security.Principal.WindowsPrincipal][Security.Principal.WindowsIdentity]::GetCurrent()).IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)\n")
	if strings.TrimSpace(el) != "True" {
		t.Skip("not elevated: the whole Reset-OwnerAce (with /setowner) on a tree without the stand-in was not run")
	}
	dir2 := t.TempDir()
	unlockTree(t, dir2)
	root2 := filepath.Join(dir2, "daybook")
	// No empty-DACL file here: the pre-scan's hard-link count opens each file for its attributes, which an empty access list
	// denies even elevated, so Reset-OwnerAce would refuse (as it should) before the step under test. The children are owned by
	// Administrators explicitly, so the "default owner for objects created by administrators" policy can't make the pre-scan refuse.
	out, err := pwshScript(t, pre+"$root = '"+root2+"'; $standIn = ''; $withEmpty = $false\nNew-Item -ItemType Directory $root | Out-Null\n"+aclFixture+
		"Ic \"$root\\*\" /setowner '*S-1-5-32-544' /T /L\n"+
		"Reset-OwnerAce $root $me 'RERUN'\n"+aclReport)
	if err != nil {
		t.Fatalf("elevated Reset-OwnerAce: %v\n%s", err, out)
	}
	for _, e := range parseACLReport(t, out, 8) {
		if e.Owner != "S-1-5-32-544" || e.Count != 2 || e.Explicit != 0 || e.Protected || !e.Full || !slices.Equal(e.Sids, []string{"S-1-5-18", "S-1-5-32-544"}) {
			t.Errorf("%s: want owner Administrators and exactly the inherited SYSTEM F and Administrators F; got %+v", e.Path, e)
		}
		if (strings.HasSuffix(e.Path, ".txt") || strings.HasSuffix(e.Path, ".tmp")) && e.Read != "ok" {
			t.Errorf("%s: cannot be opened for read: %s", e.Path, e.Read)
		}
	}
}

// A reset of the history folder's access list that stops at any point is noticed by the next run, which finishes it, or refuses when
// something was planted meanwhile. Run for real on temp trees, unelevated: /setowner is skipped, this account counts as a trusted
// owner, and the stand-in entry of TestResetOwnerAceRealTree keeps the folder readable.
func TestStoppedResetIsFinishedByRerun(t *testing.T) {
	if windows.GetCurrentProcessToken().IsElevated() {
		t.Skip("elevated: the check that the owner can no longer write needs an account without administrator rights")
	}
	s := mustRead(t, newInstall)
	common := mustRead(t, newCommon)
	dir, err := filepath.EvalSymlinks(t.TempDir()) // the long form: Get-FolderProblem refuses a short name
	if err != nil {
		t.Fatal(err)
	}
	unlockTree(t, dir)
	folder := strings.NewReplacer("$own -notin 'S-1-5-18', 'S-1-5-32-544'", "$own -notin 'S-1-5-18', 'S-1-5-32-544', $me", "$_ -notin $sids", "$_ -notin ($sids + $standIn)").Replace(psFunc(t, common, "Get-FolderProblem"))
	tree := strings.NewReplacer("$own -notin $ok", "$own -notin ($ok + $me)", "$_ -notin $ok", "$_ -notin ($ok + $standIn)").Replace(psFunc(t, s, "Get-TreeProblem"))
	out, err := pwshScript(t, "$dir = '"+dir+"'; $standIn = 'S-1-5-11'; $withEmpty = $false; $icacls = 'Icacls'; $me = [Security.Principal.WindowsIdentity]::GetCurrent().User.Value\n"+
		psFunc(t, common, "Test-Present")+psFunc(t, common, "Open-PinnedFolder")+folder+tree+psFunc(t, s, "Get-ChildAclProblem")+
		psFunc(t, s, "Get-HistoryRefusal")+psFunc(t, s, "Test-HistoryFolder")+psFunc(t, s, "Reset-ChildAcl")+psFunc(t, s, "Reset-OwnerAce")+psFunc(t, s, "Repair-DaybookOwnerAce")+`
function Icacls {
    $script:calls++
    if ($script:calls -eq $script:failAt) { $global:LASTEXITCODE = 5; return }
    if ('/setowner' -in $args -or ($script:lie -and '/reset' -in $args)) { $global:LASTEXITCODE = 0; return }
    & "$env:SystemRoot\System32\icacls.exe" @args
}
function Stop-Collectors { $script:stops++; if ($script:plant) { New-Item -ItemType Junction "$root\sub\j" -Target $dir | Out-Null } }
function Repair { try { Repair-DaybookOwnerAce $me 'RERUN' | Out-Null; 'ok' } catch { 'threw:' + ($_.Exception.Message -split '\W')[0] } }
function Check { $c = Test-HistoryFolder $me 'RERUN'; "reset=$($c.Reset) why=$($c.Why)" }
function Run([string]$name, [int]$failAt, [switch]$lie, [switch]$plant) {
    $root = $script:daybookData = "$dir\$name"
    $script:failAt = 0; New-Item -ItemType Directory $root | Out-Null
`+aclFixture+`
    $script:calls = 0; $script:failAt = $failAt; $script:lie = $lie; $script:plant = $plant
    $first = Repair
    $n = $script:calls
    $write = try { [IO.File]::WriteAllText("$root\new.txt", 'x'); 'allowed' } catch { 'denied' }
    $script:failAt = 0; $script:lie = $script:plant = $false
    "$name first=$first calls=$n write=$write $(Check)"
    if ($plant) { "$name rerun=$(Repair)"; Icacls "$root\sub\j" /grant "*${me}:(F)" /L | Out-Null; [IO.Directory]::Delete("$root\sub\j") }
    $second = Repair
    $script:stops = 0
    "$name then=$second $(Check) again=$(Repair) stops=$($script:stops) children=$(Get-TreeProblem $root -Acl)"
}
foreach ($i in 1..6) { Run "call$i" $i }
Run 'rescan' 0 -lie
Run 'link' 0 -plant
# A finished folder stays accepted when an administrator puts in a settings file with entries of its own: no reset, no refusal.
$daybookData = "$dir\own"; New-Item -ItemType Directory $daybookData | Out-Null
Set-Content "$daybookData\daybook.conf" 'x'; Icacls "$daybookData\daybook.conf" /grant "*${me}:(F)" | Out-Null
Icacls $daybookData /inheritance:r /grant:r '*S-1-5-18:(OI)(CI)F' '*S-1-5-32-544:(OI)(CI)F' "*${standIn}:(OI)(CI)RX" | Out-Null
"own scan=$([bool](Get-TreeProblem $daybookData -Acl)) $(Check)"
`)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	// Calls 1 and 2 are the folder's own: until the second is done its old entry still lets the owner write.
	want := []string{
		"call1 first=threw:icacls calls=1 write=allowed reset=True why=",
		"call2 first=threw:icacls calls=2 write=allowed reset=True why=",
		"call3 first=threw:icacls calls=3 write=denied reset=True why=",
		"call4 first=threw:icacls calls=4 write=denied reset=True why=",
		"call5 first=threw:icacls calls=5 write=denied reset=True why=",
		"call6 first=ok calls=5 write=denied reset=False why=",
		"rescan first=threw:After calls=4 write=denied reset=True why=",
		"link rerun=threw:Refusing",
		"own scan=True reset=False why=",
	}
	for _, n := range []string{"call1", "call2", "call3", "call4", "call5", "call6", "rescan", "link"} {
		want = append(want, n+" then=ok reset=False why= again=ok stops=0 children=")
	}
	for _, w := range want {
		if !regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(w) + `\r?$`).MatchString(out) {
			t.Errorf("missing line %q in:\n%s", w, out)
		}
	}
	if !regexp.MustCompile(`(?m)^link first=threw:Refusing calls=2 write=denied reset=False why=.*\\sub\\j is a link`).MatchString(out) {
		t.Errorf("a link planted before the reset must be refused by the next run too:\n%s", out)
	}
}

// A failure's message keeps its line breaks: PowerShell 7's error view prints a thrown multi-line message as one paragraph,
// so both scripts print it themselves and exit 1. Each script runs from a temp copy
// with a usualsuspects-common.ps1 that loads the real one and stubs only what step 1 checks, so it fails in step 1 and changes nothing:
// install.ps1 on its real refusal of a folder without SHA256SUMS, uninstall.ps1 on a stubbed multi-line elevation refusal.
func TestFailureKeepsLineBreaks(t *testing.T) {
	pwsh, err := exec.LookPath("pwsh")
	if err != nil {
		t.Skip("no pwsh here")
	}
	common, _ := filepath.Abs(newCommon)
	for _, c := range []struct {
		script, stub string
		lines        []string
	}{
		{newInstall, "function Assert-Elevated([string]$cmd) { }\nfunction Get-OwnerSid { [pscustomobject]@{ Sid = 'S-1-5-21-1-2-3-1001'; User = 'test' } }\nfunction Assert-Owner($o, [string]$cmd) { }\n",
			[]string{`Refusing, nothing was changed:`, `  there is no SHA256SUMS in {dir}`, `Use a complete Usual Suspects release folder, then rerun:  & '{dir}\install.ps1'`}},
		{newUninstall, "function Assert-Elevated([string]$cmd) { throw \"first line`n  second line`nthird line:  $cmd\" }\n",
			[]string{`first line`, `  second line`, `third line:  & '{dir}\uninstall.ps1'`}},
	} {
		dir, err := filepath.EvalSymlinks(t.TempDir()) // the long form, as the scripts print it
		if err != nil {
			t.Fatal(err)
		}
		name := filepath.Base(c.script)
		if err := os.WriteFile(filepath.Join(dir, name), []byte(mustRead(t, c.script)), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "usualsuspects-common.ps1"), []byte(". '"+common+"'\n"+c.stub), 0o644); err != nil {
			t.Fatal(err)
		}
		out, err := exec.Command(pwsh, "-NoProfile", "-NonInteractive", "-File", filepath.Join(dir, name)).CombinedOutput()
		if ee, ok := err.(*exec.ExitError); !ok || ee.ExitCode() != 1 {
			t.Errorf("%s: want exit 1, got %v\n%s", name, err, out)
		}
		text := regexp.MustCompile("\x1b\\[[0-9;]*m").ReplaceAllString(string(out), "")
		for _, l := range c.lines {
			l = strings.ReplaceAll(l, "{dir}", dir)
			if !regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(l) + `\r?$`).MatchString(text) {
				t.Errorf("%s: line %q is not printed on its own line:\n%s", name, l, text)
			}
		}
		if n := strings.Count(text, "rerun"); name == "install.ps1" && n != 1 {
			t.Errorf("%s: the rerun line must be printed once, got %d:\n%s", name, n, text)
		}
	}
}

// Remove-CheckedFolder deletes only a folder that passes the check: with a problem reported, it throws and deletes nothing.
func TestRemoveCheckedFolderKeepsUntrusted(t *testing.T) {
	common := mustRead(t, newCommon)
	folder := filepath.Join(t.TempDir(), "untrusted")
	file := filepath.Join(folder, "a.txt")
	if err := os.Mkdir(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := pwshScript(t, psFunc(t, common, "Test-Present")+psFunc(t, common, "Get-FolderRefusal")+psFunc(t, common, "Remove-CheckedFolder")+
		"function Open-PinnedFolder { [IO.MemoryStream]::new() }\nfunction Get-FolderProblem { 'its owner is X' }\n"+
		"try { Remove-CheckedFolder '"+folder+"' 'RERUN' } catch { \"threw: $_\" }\n")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if !strings.Contains(out, "threw: Refusing") || !strings.Contains(out, "its owner is X") {
		t.Errorf("an untrusted folder must be refused with the reason:\n%s", out)
	}
	if _, err := os.Stat(file); err != nil {
		t.Errorf("the refused folder was touched: %v\n%s", err, out)
	}
}

// The dry run describes the children step the real run takes.
func TestDryRunDescribesReset(t *testing.T) {
	f := psFunc(t, mustRead(t, newInstall), "Show-InstallPlan")
	if strings.Contains(f, "/remove:g owner /T") || strings.Contains(f, "/inheritance:r /grant:r SYSTEM and Administrators /T") || strings.Contains(f, "with /T /L) after") {
		t.Errorf("Show-InstallPlan still describes the removed children step:\n%s", f)
	}
	if !before(f, `icacls <folder>\* /reset /T /L`, "re-scans, and only then takes that last entry off the folder (/remove:g owner)") {
		t.Errorf("Show-InstallPlan must describe the children step as icacls <folder>\\* /reset /T /L, and the folder's last entry after it:\n%s", f)
	}
}
