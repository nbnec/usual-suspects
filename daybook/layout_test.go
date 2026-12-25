package main

import (
	"maps"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// layoutConsts reads a layout file as text and returns each const's right-hand side by name.
func layoutConsts(t *testing.T, path string) map[string]string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	m := map[string]string{}
	for _, mm := range regexp.MustCompile(`(?m)^\t(\w+)\s*=\s*(.+?)\s*(?://.*)?$`).FindAllStringSubmatch(string(b), -1) {
		m[mm[1]] = mm[2]
	}
	return m
}

// The three modules cannot import each other, so each carries the same constants; this keeps them equal.
func TestLayoutSameInAllModules(t *testing.T) {
	files := []string{"layout_windows.go", "../window/layout_windows.go", "../constable/layout.go"}
	ref := layoutConsts(t, files[0])
	for _, f := range files[1:] {
		got := layoutConsts(t, f)
		if maps.Equal(got, ref) {
			continue
		}
		for n, v := range ref {
			if got[n] != v {
				t.Errorf("%s: %s = %q, daybook has %q", f, n, got[n], v)
			}
		}
		for n := range got {
			if _, ok := ref[n]; !ok {
				t.Errorf("%s: %s is not in daybook", f, n)
			}
		}
	}
}

// The layout values are pinned; a new constant must join this table.
func TestLayoutValues(t *testing.T) {
	want := map[string]string{
		"Product":           `usualsuspects`,
		"ProductName":       `Usual Suspects`,
		"HostCollector":     `daybook`,
		"NetCollector":      `constable`,
		"QueryClient":       `whodunit`,
		"ProgramDir":        `C:\Program Files\usualsuspects`,
		"DataRoot":          `C:\ProgramData\usualsuspects`,
		"DaybookDir":        `C:\ProgramData\usualsuspects\daybook`,
		"SocketPath":        `C:\ProgramData\usualsuspects\daybook-stream\stream.sock`,
		"ConstableDir":      `C:\ProgramData\usualsuspects\constable`,
		"TaskFolder":        `\usualsuspects\`,
		"DaybookTask":       `daybook`,
		"ConstableTask":     `constable`,
		"WindowExe":         `usualsuspects.exe`,
		"HostCollectorExe":  `daybook.exe`,
		"NetCollectorExe":   `constable.exe`,
		"QueryClientExe":    `whodunit.exe`,
		"WindowTitle":       `Usual Suspects`,
		"ToastAUMID":        `usualsuspects.window`,
		"InstanceMutexName": `Local\usualsuspects.window`,
		"LocalDir":          `usualsuspects`,
		"SettingsFile":      `settings.json`,
		"TraceSession":      `usualsuspects-kernel-network`,
		"AlertSource":       `usualsuspects`,
		"DefaultStreamUser": `daybook`,
		"DefaultStreamKey":  `daybook_stream`,
	}
	c := layoutConsts(t, "layout_windows.go")
	for n := range c {
		if _, ok := want[n]; !ok {
			t.Errorf("const %s is not pinned", n)
		}
		if strings.Contains(c[n], `"`) {
			t.Errorf("const %s: write its literals as raw (backtick) strings", n)
		}
	}
	for n, w := range want {
		if _, ok := c[n]; !ok {
			t.Errorf("const %s is missing", n)
			continue
		}
		if got := layoutValue(t, c, n); got != w {
			t.Errorf("%s = %q, want %q", n, got, w)
		}
	}
}

// layoutValue resolves a layout const's right-hand side (backtick or double-quoted literals joined by +, and other layout names).
func layoutValue(t *testing.T, c map[string]string, name string) string {
	t.Helper()
	var b strings.Builder
	for _, part := range strings.Split(c[name], " + ") {
		part = strings.TrimSpace(part)
		if _, ok := c[part]; ok {
			b.WriteString(layoutValue(t, c, part))
		} else {
			b.WriteString(strings.Trim(part, "`\""))
		}
	}
	return b.String()
}

// Packages that cannot import the root main package (whodunit, catchcap) and the cross-platform restartTask carry the
// layout as literals; this keeps them equal to the layout constants.
func TestLayoutLiteralsMatch(t *testing.T) {
	c := layoutConsts(t, "layout_windows.go")
	sock := layoutValue(t, c, "SocketPath")
	task := "-TaskPath '" + layoutValue(t, c, "TaskFolder") + "' -TaskName '" + layoutValue(t, c, "DaybookTask") + "'"
	for _, n := range []string{"SocketPath", "TaskFolder", "DaybookTask", "DefaultStreamKey"} {
		if layoutValue(t, c, n) == "" {
			t.Fatalf("layout const %s is missing or empty", n)
		}
	}
	// each literal is matched as the whole backtick-quoted Go string token, not as a substring
	for f, wants := range map[string][]string{
		"cmd/whodunit/main.go": {"`" + sock + "`", "`.ssh\\" + layoutValue(t, c, "DefaultStreamKey") + "`"},
		"cmd/catchcap/main.go": {"`" + sock + "`"},
		"config.go":            {"`Stop-ScheduledTask " + task + "; Start-ScheduledTask " + task + "`"},
	} {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range wants {
			if !strings.Contains(string(b), want) {
				t.Errorf("%s does not contain the layout value %q", f, want)
			}
		}
	}
}

// psAssign matches one script variable assigned a single-quoted literal at column 0, with an optional trailing comment.
var psAssign = regexp.MustCompile(`(?m)^\$(\w+)[ \t]*=[ \t]*'([^'\r\n]*)'[ \t]*(?:#[^\r\n]*)?\r?$`)

// psValues returns the literal of each wanted variable; a variable that does not match exactly once is an error.
func psValues(file, text string, vars []string) (map[string]string, []string) {
	found := map[string][]string{}
	for _, m := range psAssign.FindAllStringSubmatch(text, -1) {
		found[m[1]] = append(found[m[1]], m[2])
	}
	got := map[string]string{}
	var errs []string
	for _, v := range vars {
		if len(found[v]) != 1 {
			errs = append(errs, file+": $"+v+" must be assigned once, at column 0, as one single-quoted literal")
			continue
		}
		got[v] = found[v][0]
	}
	return got, errs
}

func TestPSValuesRejectsDoubleQuotes(t *testing.T) {
	_, errs := psValues("x.ps1", "$daybookTask = \"x\"\n", []string{"daybookTask"})
	if len(errs) != 1 || errs[0] != "x.ps1: $daybookTask must be assigned once, at column 0, as one single-quoted literal" {
		t.Errorf("got %q", errs)
	}
}

// The scripts keep their own copy of the layout; this ties each one to the block.
func TestScriptsMatchLayout(t *testing.T) {
	c := layoutConsts(t, "layout_windows.go")
	v := func(n string) string { return layoutValue(t, c, n) }
	sock := v("SocketPath")
	sockDir := sock[:strings.LastIndex(sock, `\`)]
	// The script variable names (daybookTask and the rest) are text in these tables, not identifiers.
	common := map[string]string{
		"programDir": v("ProgramDir"), "dataRoot": v("DataRoot"), "daybookData": v("DaybookDir"), "daybookSock": sockDir,
		"constableData": v("ConstableDir"), "taskPath": v("TaskFolder"), "daybookTask": v("DaybookTask"), "constableTask": v("ConstableTask"),
	}
	install := maps.Clone(common)
	install["daybookSockFile"] = sock
	uninstall := maps.Clone(common)
	uninstall["traceSession"] = v("TraceSession")
	for file, want := range map[string]map[string]string{
		newInstall:                           install,
		newUninstall:                         uninstall,
		"../window/tools/capture-window.ps1": {"title": v("WindowTitle")},
	} {
		got, errs := psValues(file, mustRead(t, file), slices.Collect(maps.Keys(want)))
		for _, e := range errs {
			t.Error(e)
		}
		for n, w := range want {
			if g, ok := got[n]; ok && g != w {
				t.Errorf("%s: $%s = %q, the block has %q", file, n, g, w)
			}
		}
	}

	exes := []string{v("WindowExe"), v("HostCollectorExe"), v("NetCollectorExe"), v("QueryClientExe")}
	slices.Sort(exes)
	ms := regexp.MustCompile(`(?m)^\$files\s*=\s*@\(([^)]*)\)`).FindAllStringSubmatch(mustRead(t, newInstall), -1)
	if len(ms) != 1 {
		t.Fatalf("%s: $files must be assigned once, at column 0, as one @(...) array; found %d", newInstall, len(ms))
	}
	m := ms[0]
	var inst, rel []string
	for _, it := range regexp.MustCompile(`'([^']+\.exe)'`).FindAllStringSubmatch(m[1], -1) {
		inst = append(inst, it[1])
	}
	for _, it := range regexp.MustCompile(`Exe = '([^']+\.exe)'`).FindAllStringSubmatch(mustRead(t, "../tools/release.ps1"), -1) {
		rel = append(rel, it[1])
	}
	slices.Sort(inst)
	slices.Sort(rel)
	if !slices.Equal(inst, exes) {
		t.Errorf("%s: $files has the executables %q, the block has %q", newInstall, inst, exes)
	}
	if !slices.Equal(rel, exes) {
		t.Errorf("tools/release.ps1: the builds produce %q, the block has %q", rel, exes)
	}
}
