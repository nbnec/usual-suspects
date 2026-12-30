//go:build !owner

// The media pipeline view without a private add-on (built with -tags=owner): Status and Upload queue
// only, and no download-client text.
package main

import (
	"os"
	"strings"
	"testing"
)

// mediaViewText draws u's Media pipeline view twice and returns every label drawn.
func mediaViewText(t *testing.T, u *ui) string {
	t.Helper()
	var seen []string
	textSink = func(s string) { seen = append(seen, s) }
	t.Cleanup(func() { textSink = nil })
	u.tab, u.settings.NetView = tabNetwork, "media"
	layoutOnce(u)
	layoutOnce(u)
	textSink = nil
	return strings.Join(seen, "\n")
}

// boxCards counts the strip's box bodies the card cache holds (as TestNetworkBoxesAreCards does).
func boxCards(u *ui) int {
	n := 0
	for k := range u.cards.cur {
		if k.col.R == u.tok.Surface1.R && k.col.G == u.tok.Surface1.G && k.size.Y > 220 && k.size.Y < 245 {
			n++
		}
	}
	return n
}

func TestPipelineNoAddonTwoBoxes(t *testing.T) {
	u := glassUI(t, "") // panels: the boxes are cards, so they can be counted
	u.settings.PipelineDir = t.TempDir()
	all := mediaViewText(t, u)
	if n := boxCards(u); n != 2 {
		t.Errorf("%d box cards, want 2 (Status, Upload queue)", n)
	}
	for _, want := range []string{"Status", "Upload queue"} {
		if !strings.Contains(all, want) {
			t.Errorf("no %q box", want)
		}
	}
}

// A user's settings file (a server block, the remote tab, a pipeline folder, the media view and a saved table of
// an add-on that is not built in) opens in a public build: the remote tab is restored and the media view has its two boxes. An unknown tab value
// opens on Network.
func TestOwnerSettingsOpenPublicBuild(t *testing.T) {
	dir := strings.ReplaceAll(t.TempDir(), `\`, `\\`)
	for _, c := range []struct{ tab, want string }{{tabRemote, tabRemote}, {"nosuchtab", tabNetwork}} {
		serverBlock(t, `{"remote":{"name":"box1","address":"192.0.2.10"},"tab":"`+c.tab+`","pipeline_dir":"`+dir+`","net_view":"media",`+
			`"tables":{"oldtable":{"widths":[320,50,80,50,55,90],"sort_by":2,"asc":true}}}`)
		if _, err := os.Stat(settingsPath()); err != nil {
			t.Fatal(err)
		}
		u := testUI(t, newServerClientWith(noLaunch, ""), newServerClientWith(noLaunch, ""))
		if u.tab != c.want {
			t.Errorf("tab %q: shows %q, want %q", c.tab, u.tab, c.want)
		}
		if u.settings.PipelineDir == "" || u.netView() != "media" {
			t.Fatalf("tab %q: pipeline_dir %q, view %q", c.tab, u.settings.PipelineDir, u.netView())
		}
		all := mediaViewText(t, u)
		if !strings.Contains(all, "Upload queue") || strings.Contains(all, "Downloads (") {
			t.Errorf("tab %q: the media view is not Status and Upload queue only:\n%s", c.tab, all)
		}
	}
}
